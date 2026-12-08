package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/objectstore"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/version"
)

// WithAdmission sets the inputs of the §13.4 stored-row admission check: the
// signer whose key verifies each stored signature, the object store that holds
// the bundled-resource bodies ingest moved out of the manifest record, and the
// deadline on each object read (PODIUM_MIGRATION_OBJECT_READ_TIMEOUT, §13.12).
// A nil signer admits on the content hash alone. A nil object store refuses a
// row with an object-held body as unavailable, because admission cannot read
// the bytes it would serve. A non-positive timeout takes
// objectstore.DefaultReadTimeout. A registry that never calls WithAdmission
// admits with no signer and no object store.
func (r *Registry) WithAdmission(signer sign.Provider, objects objectstore.Provider, readTimeout time.Duration) *Registry {
	r.admitSigner = signer
	r.admitObjects = objects
	r.admitReadTimeout = readTimeout
	return r
}

// admit checks the requested stored row before the registry serves content
// built from it and returns the row with its derived fields taken from the
// admitted bytes. The checks run in the §13.4 order: the bundled-resource
// paths are distinct, each body is assembled and bound to its ref's content
// hash and size, the §4.7.6 content hash is recomputed and compared, and,
// under a signer, the stored signature is verified over the message its key
// covers. Each
// refusal is logged with the row's coordinates and the underlying error, and
// the returned error is built from the refusal's sentinel and the artifact ID
// alone, so no stored detail reaches a caller. Manifests do not inherit
// (§4.6), so the served content comes from this one row.
//
// Spec: §13.4 — stored-row admission, checks (1) and (2).
func (r *Registry) admit(ctx context.Context, rec store.ManifestRecord) (store.ManifestRecord, admittedDigests, error) {
	a, digests, err := r.admitBytes(ctx, rec)
	if err == nil {
		err = r.admitSignature(ctx, rec, digests.content)
	}
	if err != nil {
		// Spec: §6.10 (Internal failures) — the error is quoted so a newline in
		// it cannot forge a line, and the trace ID matches the response's.
		log.Printf("admission: refused %s/%s@%s (trace_id=%s): %q", rec.TenantID, rec.ArtifactID, rec.Version, audit.TraceIDFromContext(ctx), err.Error())
		return store.ManifestRecord{}, admittedDigests{}, fmt.Errorf("%w: %s", sentinelOf(err), rec.ArtifactID)
	}
	return withAdmittedFields(rec, a), digests, nil
}

// admittedDigests are the SHA-384 values a version 3 §4.7.10 delivery record
// frames for an admitted row: the content digest of its §4.7.6 serialization
// and each bundled resource's content digest, keyed by path. Admission
// computes them from the bytes it read and compared, so composing a version 3
// record reads nothing from object storage beyond the admission check, and the
// registry stores neither value.
//
// It also carries the bodies of the object-held resources at or below
// objectstore.InlineCutoff, which the server delivers inline: serving the
// bytes admission bound, rather than reading the object again, keeps a body
// that changed in object storage after the check out of a response whose
// record frames the admitted digests.
//
// Spec: §4.7.10, §13.4
type admittedDigests struct {
	content   string
	resources map[string]string
	inline    map[string][]byte
}

// admitBytes runs the content check, (1), and returns the parsed manifest the
// derived fields come from and the digests of the admitted bytes. A skill row
// yields the artifact §4.3.4 resolves from its admitted manifest and SKILL.md,
// which for a plain-skill row is the value the filesystem loader builds for a
// skill with no ARTIFACT.md. The artifact is nil for any other row whose
// manifest is empty or does not parse.
func (r *Registry) admitBytes(ctx context.Context, rec store.ManifestRecord) (*manifest.Artifact, admittedDigests, error) {
	if err := distinctResourcePaths(rec.Resources); err != nil {
		return nil, admittedDigests{}, err
	}
	bodies, err := r.admittedBodies(ctx, rec.Resources)
	if err != nil {
		return nil, admittedDigests{}, err
	}
	if rec.ContentHash == "" {
		return nil, admittedDigests{}, fmt.Errorf("%w: the stored content hash is empty", ErrContentHashMismatch)
	}
	// Spec: §4.7.10 — one pass over the serialization yields the compared
	// content hash and the content digest a version 3 record frames.
	got, contentDigest := version.CanonicalDigests(rec.Frontmatter, rec.SkillRaw, bodies)
	if got != rec.ContentHash {
		return nil, admittedDigests{}, fmt.Errorf("%w: the stored bytes hash to %s, the row stores %s", ErrContentHashMismatch, got, rec.ContentHash)
	}
	resourceDigests, err := bindResourceRefs(rec.Resources, bodies)
	if err != nil {
		return nil, admittedDigests{}, err
	}
	return admittedArtifact(rec), admittedDigests{content: contentDigest, resources: resourceDigests, inline: inlineObjectBodies(rec.Resources, bodies)}, nil
}

// inlineObjectBodies returns the admitted bodies of the object-held refs the
// server delivers inline, those at or below objectstore.InlineCutoff, keyed
// by path, and nil when the row has none.
//
// Spec: §7.2 (data plane), §13.4
func inlineObjectBodies(refs []store.ResourceRef, bodies map[string][]byte) map[string][]byte {
	var out map[string][]byte
	for _, ref := range refs {
		if ref.Inline != nil || ref.Size > objectstore.InlineCutoff {
			continue
		}
		if out == nil {
			out = map[string][]byte{}
		}
		out[ref.Path] = bodies[ref.Path]
	}
	return out
}

// admittedArtifact resolves the row's admitted manifest and SKILL.md with the
// §4.7.6 resolution. A skill row resolves its §4.3.4 fields from the admitted
// SKILL.md metadata, with an ARTIFACT.md key taking precedence when the
// manifest states it, so a load serves the values ingest resolved rather than
// dropping the metadata ones. A plain-skill row has no manifest, so its
// artifact is built from its admitted SKILL.md rather than left nil, which
// would serve the row's unhashed columns. A row whose bytes do not resolve
// yields nil and is served with its stored values. That includes a both-files
// row whose SKILL.md does not parse: admission does not fall back to the
// manifest alone for it, as manifest.ResolveArtifact does for a consumer, so
// every field admission serves from the bytes is a value the row's package
// digest frames.
//
// Spec: §4.3.4, §4.7.6, §13.4 — a row whose manifest is empty and whose
// SKILL.md parses is a skill with no ARTIFACT.md, and a skill row's
// sensitivity, deprecation flag, and replacement are the values §4.3.4
// resolves.
func admittedArtifact(rec store.ManifestRecord) *manifest.Artifact {
	res := manifest.ResolvePackage(manifest.StoredDocuments(rec.Frontmatter, rec.SkillRaw))
	if !res.Resolved {
		return nil
	}
	return res.Artifact
}

// distinctResourcePaths refuses a row with two refs under one path. The hash
// and the assembly key bodies by path, so a second ref would drop out of the
// recomputed hash while the serve paths still served it.
func distinctResourcePaths(refs []store.ResourceRef) error {
	seen := make(map[string]bool, len(refs))
	for _, ref := range refs {
		if seen[ref.Path] {
			return fmt.Errorf("%w: two resources under %s", ErrContentHashMismatch, ref.Path)
		}
		seen[ref.Path] = true
	}
	return nil
}

// admittedBodies assembles every bundled-resource body as the first-start
// rewrite does, from Inline when it is set and otherwise from the object stored
// under the ref's content hash. It binds no ref here: bindResourceRefs runs
// after the content-hash recompute, so every read is attempted before any ref
// is compared and a read failure is answered as unavailable whatever the order
// of the refs.
func (r *Registry) admittedBodies(ctx context.Context, refs []store.ResourceRef) (map[string][]byte, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	bodies := make(map[string][]byte, len(refs))
	for _, ref := range refs {
		body := ref.Inline
		if body == nil {
			var err error
			if body, err = r.readObjectBody(ctx, ref); err != nil {
				return nil, err
			}
		}
		bodies[ref.Path] = body
	}
	return bodies, nil
}

// bindResourceRefs binds each ref's stored content hash and size to its
// assembled body, and returns each body's §4.7.10 resource content digest
// keyed by path. The serve paths state both columns to a consumer, and the
// §4.7.6 digest covers neither, so this check is what binds them. The SHA-384
// digest is computed beside the SHA-256 one from the same in-memory body, so
// a version 3 record frames the bytes admission bound.
//
// Spec: §13.4 — stored-row admission, check (1); §4.7.10.
func bindResourceRefs(refs []store.ResourceRef, bodies map[string][]byte) (map[string]string, error) {
	digests := make(map[string]string, len(refs))
	for _, ref := range refs {
		body := bodies[ref.Path]
		sum := sha256.Sum256(body)
		if "sha256:"+hex.EncodeToString(sum[:]) != ref.ContentHash || int64(len(body)) != ref.Size {
			return nil, fmt.Errorf("%w: resource %s does not match its stored content hash or size", ErrContentHashMismatch, ref.Path)
		}
		digests[ref.Path] = version.ResourceContentDigest(body)
	}
	return digests, nil
}

// readObjectBody reads one object-held body within the admission deadline. A
// body the store reports absent is a hash refusal; any other failure, and a
// registry with no object store, is an availability refusal.
func (r *Registry) readObjectBody(ctx context.Context, ref store.ResourceRef) ([]byte, error) {
	key := strings.TrimPrefix(ref.ContentHash, "sha256:")
	if r.admitObjects == nil {
		return nil, fmt.Errorf("%w: resource %s (%s) is held in object storage and no object store is configured", ErrUnavailable, ref.Path, key)
	}
	timeout := r.admitReadTimeout
	if timeout <= 0 {
		timeout = objectstore.DefaultReadTimeout
	}
	body, err := objectstore.GetWithDeadline(ctx, r.admitObjects, key, timeout)
	switch {
	case err == nil:
		return body, nil
	case errors.Is(err, objectstore.ErrNotFound):
		return nil, fmt.Errorf("%w: resource %s (%s) is absent from object storage", ErrContentHashMismatch, ref.Path, key)
	default:
		return nil, fmt.Errorf("%w: read resource %s (%s): %v", ErrUnavailable, ref.Path, key, err)
	}
}

// storedRowVerifier is the §4.7.9 registry-managed verifier's stored-row
// check, whose message follows the key: the content hash under an Ed25519 key
// and the content digest under an ML-DSA-87 key. The §9.1 SignatureProvider
// takes one attested value and stays unchanged, so the interface lives here
// at its consumer; sign.RegistryManagedKey satisfies it.
type storedRowVerifier interface {
	VerifiedStoredKeyID(ctx context.Context, contentHash, contentDigest, signature string) (string, error)
}

// admitSignature is check (2): under a configured signer, the stored signature
// must be present and verify under a trusted key over the message that key
// covers. contentDigest is the content digest of the bytes check (1) read and
// compared, so an ML-DSA-87 signature is checked against admitted bytes. A
// signer without the stored-row check verifies over the stored content hash.
//
// Spec: §13.4 — stored-row admission, check (2); §4.7.9.
func (r *Registry) admitSignature(ctx context.Context, rec store.ManifestRecord, contentDigest string) error {
	if r.admitSigner == nil {
		return nil
	}
	if rec.Signature == "" {
		return fmt.Errorf("%w: the row carries no signature", ErrStoredSignatureMissing)
	}
	var err error
	if v, ok := r.admitSigner.(storedRowVerifier); ok {
		_, err = v.VerifiedStoredKeyID(ctx, rec.ContentHash, contentDigest, rec.Signature)
	} else {
		err = r.admitSigner.Verify(ctx, rec.ContentHash, rec.Signature)
	}
	if err != nil {
		return fmt.Errorf("%w: %v", ErrStoredSignatureInvalid, err)
	}
	return nil
}

// withAdmittedFields returns rec with every derived field taken from the
// admitted bytes. A plain-skill row also takes its description and tags from
// them, because parsedArtifact reads both columns for a row with no manifest,
// so an edited column never reaches the served result or the revalidation key
// set. Its tags are the ones its admitted SKILL.md metadata resolves to, and
// none when the metadata states no tags. A both-files row keeps its stored
// tags column, which ingest filled with the resolved value. Any other row whose manifest is empty or does not parse keeps its stored
// values, because its bytes state none.
//
// Spec: §4.3.4, §13.4
func withAdmittedFields(rec store.ManifestRecord, a *manifest.Artifact) store.ManifestRecord {
	if a == nil {
		return rec
	}
	rec.Body = []byte(admittedBody(a, rec.SkillRaw))
	setManifestFields(&rec, a)
	if plainSkillRow(rec) {
		rec.Description = a.Description
		rec.Tags = append([]string(nil), a.Tags...)
	}
	return rec
}

// admittedBody is the prose body ingest stores for a row: the SKILL.md body
// for a skill whose SKILL.md parses, the ARTIFACT.md body otherwise.
func admittedBody(a *manifest.Artifact, skillRaw []byte) string {
	if a.Type == manifest.TypeSkill {
		if s, err := manifest.ParseSkill(skillRaw); err == nil {
			return s.Body
		}
	}
	return a.Body
}

// setManifestFields writes the served fields a parsed manifest states onto a
// record.
func setManifestFields(rec *store.ManifestRecord, a *manifest.Artifact) {
	rec.Type = string(a.Type)
	rec.Sensitivity = string(a.Sensitivity)
	rec.Deprecated = a.Deprecated
	rec.ReplacedBy = a.ReplacedBy
	rec.AuditRedact = append([]string(nil), a.AuditRedact...)
}

// admissionSentinels are the errors admit reports to a caller, in the order
// sentinelOf tests them.
var admissionSentinels = []error{
	ErrContentHashMismatch,
	ErrStoredSignatureMissing,
	ErrStoredSignatureInvalid,
	ErrUnavailable,
}

// sentinelOf returns the sentinel err wraps. Admission builds every error from
// one of them, so the unavailable fallback is defensive: it keeps an
// unforeseen error on the retryable registry.unavailable code.
func sentinelOf(err error) error {
	for _, s := range admissionSentinels {
		if errors.Is(err, s) {
			return s
		}
	}
	return ErrUnavailable
}

// revalidationRedactKeys returns the §8.2 audit_redact key set a full load of
// rec would record, for the read event of a revalidation answered without
// admission. It is the row's own directive: no key for a plain-skill row, as
// its admitted SKILL.md states none, and the stored column for a row whose
// manifest is empty or does not parse, the fallback admission applies. It
// reads no store and no object.
//
// Spec: §8.2, §13.4.
func (r *Registry) revalidationRedactKeys(rec store.ManifestRecord) []string {
	if plainSkillRow(rec) {
		return nil
	}
	return append([]string(nil), parsedArtifact(rec).AuditRedact...)
}
