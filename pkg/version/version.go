// Package version implements semver pinning and content-hash derivation
// for spec §4.7.6 (Version Resolution and Consistency) and §4.7
// (immutability invariant), and the §4.7.10 delivery-hash derivation.
package version

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lennylabs/podium/pkg/manifest"
)

// Errors returned by version functions.
var (
	// ErrInvalidPin signals an unparsable pinning string. Maps to
	// registry.invalid_argument when surfaced to clients.
	ErrInvalidPin = errors.New("version: invalid pin")
)

// PinKind enumerates the §4.7.6 pinning forms.
type PinKind int

// PinKind values.
const (
	PinExact PinKind = iota
	PinMinor
	PinMajor
	PinContentHash
	PinLatest
	// PinContentDigest is a sha384: pin, which selects by the §4.7.10
	// content digest.
	PinContentDigest
)

// Pin is a parsed reference. Major / Minor / Patch are populated when
// applicable; Hash is the hex digits of a content pin as written: 64 for a
// PinContentHash and 96 for a PinContentDigest. Auto
// marks the registry-assigned 0.0.0-auto.<N> form of a PinExact, and AutoN
// carries its N.
type Pin struct {
	Kind  PinKind
	Major int
	Minor int
	Patch int
	Hash  string
	Auto  bool
	AutoN int
}

// ParsePin parses one of the §4.7.6 forms:
//
//	""              -> PinLatest
//	"1.2.3"         -> PinExact
//	"1.2.x"         -> PinMinor
//	"1.x"           -> PinMajor
//	"sha256:<hex>"  -> PinContentHash
//	"sha384:<hex>"  -> PinContentDigest
//	"0.0.0-auto.N"  -> PinExact (registry-assigned)
//
// The registry-assigned form is the only suffix accepted. Every other
// prerelease or build suffix, and an -auto. suffix on any core other than
// 0.0.0, returns ErrInvalidPin.
//
// Spec: §4.7.6
func ParsePin(s string) (Pin, error) {
	if s == "" {
		return Pin{Kind: PinLatest}, nil
	}
	if n, ok := manifest.IsAutoVersion(s); ok {
		return Pin{Kind: PinExact, Auto: true, AutoN: n}, nil
	}
	if hash, ok := strings.CutPrefix(s, "sha256:"); ok {
		return contentPin(PinContentHash, "sha256", hash, 64)
	}
	if hash, ok := strings.CutPrefix(s, "sha384:"); ok {
		return contentPin(PinContentDigest, "sha384", hash, 96)
	}
	parts := strings.Split(s, ".")
	switch len(parts) {
	case 2:
		// "1.x" form.
		if parts[1] != "x" {
			return Pin{}, fmt.Errorf("%w: %q", ErrInvalidPin, s)
		}
		major, err := strconv.Atoi(parts[0])
		if err != nil {
			return Pin{}, fmt.Errorf("%w: %v", ErrInvalidPin, err)
		}
		return Pin{Kind: PinMajor, Major: major}, nil
	case 3:
		major, err := strconv.Atoi(parts[0])
		if err != nil {
			return Pin{}, fmt.Errorf("%w: %v", ErrInvalidPin, err)
		}
		minor, err := strconv.Atoi(parts[1])
		if err != nil {
			return Pin{}, fmt.Errorf("%w: %v", ErrInvalidPin, err)
		}
		if parts[2] == "x" {
			return Pin{Kind: PinMinor, Major: major, Minor: minor}, nil
		}
		patch, err := strconv.Atoi(parts[2])
		if err != nil {
			return Pin{}, fmt.Errorf("%w: %v", ErrInvalidPin, err)
		}
		return Pin{Kind: PinExact, Major: major, Minor: minor, Patch: patch}, nil
	}
	return Pin{}, fmt.Errorf("%w: %q", ErrInvalidPin, s)
}

// contentPin parses the digits of a content pin of kind, which carry n
// hexadecimal digits in either case.
//
// Spec: §4.2, §4.7.6
func contentPin(kind PinKind, tag, hash string, n int) (Pin, error) {
	if len(hash) != n {
		return Pin{}, fmt.Errorf("%w: %s must be %d hex chars", ErrInvalidPin, tag, n)
	}
	for i := 0; i < len(hash); i++ {
		c := hash[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return Pin{}, fmt.Errorf("%w: %s must be hex; non-hex %q at offset %d",
				ErrInvalidPin, tag, c, i)
		}
	}
	return Pin{Kind: kind, Hash: hash}, nil
}

// ContentDigest returns the §4.7.10 content digest a sha384: pin selects:
// "sha384:" followed by the pin's digits in lowercase.
//
// Spec: §4.7.6
func (p Pin) ContentDigest() string {
	return "sha384:" + strings.ToLower(p.Hash)
}

// ContentHash returns the stored content_hash form a content pin selects:
// "sha256:" followed by the pin's digits in lowercase. ParsePin keeps the
// digits as written, so a pin in uppercase compares with a stored hash only
// through this form.
//
// Spec: §4.7.6
func (p Pin) ContentHash() string {
	return "sha256:" + strings.ToLower(p.Hash)
}

// CanonicalPin returns s with the digits of a content pin in lowercase and
// every other pin unchanged, so two spellings of one content pin key the same
// cached resolution. A string ParsePin refuses is returned unchanged.
//
// Spec: §4.7.6
func CanonicalPin(s string) string {
	p, err := ParsePin(s)
	switch {
	case err != nil:
		return s
	case p.Kind == PinContentHash:
		return p.ContentHash()
	case p.Kind == PinContentDigest:
		return p.ContentDigest()
	}
	return s
}

// StripPin returns the canonical ID portion of a §4.7.6 reference by
// dropping a trailing @<semver>, @<semver>.x, @sha256:<hash>, or
// @sha384:<hash> pin. It cuts
// at the first "@" because canonical-ID segments cannot contain "@"
// (filesystem.ValidateCanonicalID), so the pin always begins there.
//
// Spec: §4.7.6
func StripPin(ref string) string {
	if i := strings.Index(ref, "@"); i >= 0 {
		return ref[:i]
	}
	return ref
}

// Resolve picks the highest version from candidates that satisfies pin.
// Candidates is a list of exact version strings, "major.minor.patch" or the
// registry-assigned "0.0.0-auto.N"; the matching candidate string is returned
// unchanged, so the result always equals a stored version, or ErrInvalidPin
// when no match exists.
//
// Spec: §4.7.6
func Resolve(pin Pin, candidates []string) (string, error) {
	type parsed struct {
		pin Pin
		src string
	}
	versions := make([]parsed, 0, len(candidates))
	for _, c := range candidates {
		v, err := ParsePin(c)
		if err != nil || v.Kind != PinExact {
			continue
		}
		versions = append(versions, parsed{pin: v, src: c})
	}
	sort.Slice(versions, func(i, j int) bool {
		return less(versions[j].pin, versions[i].pin) // descending
	})
	for _, v := range versions {
		if matches(pin, v.pin) {
			return v.src, nil
		}
	}
	return "", fmt.Errorf("%w: no candidate matches", ErrInvalidPin)
}

// Candidate is one ingested version with the timestamp the registry
// recorded at ingest. ResolveLatest orders by IngestedAt so `latest`
// follows §4.7.6 ("the most recently ingested non-deprecated version")
// rather than the highest semver.
type Candidate struct {
	Version    string
	IngestedAt time.Time
}

// ResolveLatest implements the §4.7.6 `latest` rule: it returns the
// version with the greatest IngestedAt among candidates, breaking ties
// by the higher semver. Callers pass only the versions that are
// visible and non-deprecated; this function does not filter. It exists
// as a distinct path from Resolve because range, exact, and hash pins
// order by semver while `latest` orders by ingest time. A backported
// fix published after a newer major line is therefore selected by
// `latest` even though its semver is lower.
func ResolveLatest(candidates []Candidate) (string, error) {
	best := ""
	var bestAt time.Time
	var bestPin Pin
	for _, c := range candidates {
		p, err := ParsePin(c.Version)
		if err != nil || p.Kind != PinExact {
			continue
		}
		if best == "" || c.IngestedAt.After(bestAt) ||
			(c.IngestedAt.Equal(bestAt) && less(bestPin, p)) {
			best = c.Version
			bestAt = c.IngestedAt
			bestPin = p
		}
	}
	if best == "" {
		return "", fmt.Errorf("%w: no candidate matches", ErrInvalidPin)
	}
	return best, nil
}

// parseCore parses the major.minor.patch core of an exact semver string,
// discarding any prerelease or build suffix (so a "-dev" or "-rc.1" binary
// version compares by its release core). It returns ErrInvalidPin when the
// core is not an exact major.minor.patch triple.
func parseCore(s string) (Pin, error) {
	core := s
	if i := strings.IndexAny(core, "-+"); i >= 0 {
		core = core[:i]
	}
	p, err := ParsePin(core)
	if err != nil {
		return Pin{}, err
	}
	if p.Kind != PinExact {
		return Pin{}, fmt.Errorf("%w: %q is not an exact version", ErrInvalidPin, s)
	}
	return p, nil
}

// Compare orders two exact semver strings by their major.minor.patch core,
// ignoring any prerelease or build suffix. It returns -1, 0, or 1 when a is
// below, equal to, or above b, and ErrInvalidPin when either string is not
// an exact version.
func Compare(a, b string) (int, error) {
	pa, err := parseCore(a)
	if err != nil {
		return 0, err
	}
	pb, err := parseCore(b)
	if err != nil {
		return 0, err
	}
	switch {
	case less(pa, pb):
		return -1, nil
	case less(pb, pa):
		return 1, nil
	default:
		return 0, nil
	}
}

// IsExact reports whether s is an exact version the registry stores: a
// major.minor.patch triple or a registry-assigned 0.0.0-auto.N.
func IsExact(s string) bool {
	p, err := ParsePin(s)
	return err == nil && p.Kind == PinExact
}

// CompareExact orders two exact versions by semver precedence as the registry
// stores them: the major.minor.patch core, then a registry-assigned version
// below a release of the same core, then assigned versions by N. It returns
// -1, 0, or 1, and false when either string is not an exact version. Unlike
// Compare, it keeps the assigned suffix, so two assigned versions compare by N.
//
// Spec: §4.7.6
func CompareExact(a, b string) (int, bool) {
	pa, err := ParsePin(a)
	if err != nil || pa.Kind != PinExact {
		return 0, false
	}
	pb, err := ParsePin(b)
	if err != nil || pb.Kind != PinExact {
		return 0, false
	}
	switch {
	case less(pa, pb):
		return -1, true
	case less(pb, pa):
		return 1, true
	}
	return 0, true
}

// AtLeast reports whether version is greater than or equal to minimum,
// comparing the major.minor.patch core and ignoring any prerelease or
// build suffix. It returns ErrInvalidPin when either string is not an
// exact version. Used by the §6.7 adapter-versioning pin to decide whether
// a binary satisfies a declared minimum MCP server version.
func AtLeast(version, minimum string) (bool, error) {
	c, err := Compare(version, minimum)
	if err != nil {
		return false, err
	}
	return c >= 0, nil
}

// matches reports whether candidate satisfies pin. A range pin never selects
// a registry-assigned version, so 0.0.x and 0.x skip 0.0.0-auto.<N>, and an
// exact pin selects one only when it names the same N.
//
// Spec: §4.7.6
func matches(pin, candidate Pin) bool {
	switch pin.Kind {
	case PinLatest:
		return true
	case PinExact:
		return pin.Major == candidate.Major &&
			pin.Minor == candidate.Minor &&
			pin.Patch == candidate.Patch &&
			pin.Auto == candidate.Auto &&
			pin.AutoN == candidate.AutoN
	case PinMinor:
		return !candidate.Auto && pin.Major == candidate.Major && pin.Minor == candidate.Minor
	case PinMajor:
		return !candidate.Auto && pin.Major == candidate.Major
	}
	return false
}

// less orders two exact versions by their major.minor.patch core, then ranks
// a registry-assigned version below a non-auto one with the same core, as a
// semver prerelease ranks below its release, then orders assigned versions by
// N. Compare stays core-only because parseCore strips the suffix before it
// reaches here.
//
// Spec: §4.7.6
func less(a, b Pin) bool {
	if a.Major != b.Major {
		return a.Major < b.Major
	}
	if a.Minor != b.Minor {
		return a.Minor < b.Minor
	}
	if a.Patch != b.Patch {
		return a.Patch < b.Patch
	}
	if a.Auto != b.Auto {
		return a.Auto
	}
	return a.AutoN < b.AutoN
}

// CanonicalContentHash returns the §4.7.6 content hash of one artifact: the
// SHA-256 digest over the framed manifest bytes, the framed SKILL.md bytes, and
// each bundled resource's framed path and framed body in ascending path order.
// A framed value is its length as an unsigned 64-bit big-endian integer
// followed by its bytes. The digest carries no "sha256:" prefix; a caller that
// stores or serves the value adds one.
//
// The framing is what makes the serialization injective. Without it the digest
// is a function of the concatenation of the parts, so a byte moved across a
// part boundary leaves it unchanged and a resource named "ab" with body "c"
// hashes the same as one named "a" with body "bc". Every place the digest
// stands in for the artifact under an independent attestation then stops
// binding the bytes: the §4.7.9 signature envelope is produced over the hash at
// ingest and verified over the served hash, so a re-partitioned delivery would
// carry a valid signature from the legitimate signer; an @sha256: pin resolves
// against the stored value; and the §7.5.3 lock records it. The §6.6 step-2
// gate is where a consumer recomputes this value from the served bytes.
//
// It also exists so the registry and the filesystem consumer cannot compute the
// hash differently. They did: the filesystem path hashed SKILL.md instead of
// the manifest for a skill, so a frontmatter-only edit left the lock's
// content_hash unmoved while the materialized output changed.
//
// An absent SKILL.md frames a zero-length value, so an absent and an empty
// SKILL.md hash alike. That is deliberate: ingest passes a nil SKILL.md slot
// while the consumer passes the wire's omitempty skill_raw as a non-nil empty
// slice for the same artifact, and manifest parsing refuses input with no
// frontmatter, so no stored artifact carries a zero-byte SKILL.md.
func CanonicalContentHash(artifactBytes, skillBytes []byte, resources map[string][]byte) string {
	h := sha256.New()
	writeCanonicalSerialization(h, artifactBytes, skillBytes, resources)
	return hex.EncodeToString(h.Sum(nil))
}

// CanonicalDigests returns the §4.7.6 content hash and the §4.7.10 content
// digest of one artifact from a single pass over its canonical serialization:
// "sha256:" followed by the SHA-256 digest and "sha384:" followed by the
// SHA-384 digest, both in lowercase hexadecimal. The registry's stored-row
// admission compares the first with the stored content hash and serves the
// second in a version 3 delivery record, so both come from the bytes it read
// once.
// Spec: §4.7.6, §4.7.10
func CanonicalDigests(artifactBytes, skillBytes []byte, resources map[string][]byte) (contentHash, contentDigest string) {
	h256, h384 := sha256.New(), sha512.New384()
	writeCanonicalSerialization(io.MultiWriter(h256, h384), artifactBytes, skillBytes, resources)
	return "sha256:" + hex.EncodeToString(h256.Sum(nil)), "sha384:" + hex.EncodeToString(h384.Sum(nil))
}

// writeCanonicalSerialization writes the §4.7.6 canonical serialization of one
// artifact to w: the framed manifest bytes, the framed SKILL.md bytes, and
// each bundled resource's framed path and framed body in ascending byte-wise
// path order.
// Spec: §4.7.6
func writeCanonicalSerialization(w io.Writer, artifactBytes, skillBytes []byte, resources map[string][]byte) {
	WriteFramed(w, artifactBytes)
	WriteFramed(w, skillBytes)
	keys := make([]string, 0, len(resources))
	for k := range resources {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		WriteFramed(w, []byte(k))
		WriteFramed(w, resources[k])
	}
}

// WriteFramed writes v's length as an unsigned 64-bit big-endian integer
// followed by v itself, the §4.7.6 length framing. Every digest the registry
// frames uses it, so a domain-tagged digest outside this package frames its
// values the same way. A hash never fails a write.
// Spec: §4.7.6
func WriteFramed(w io.Writer, v []byte) {
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(len(v)))
	_, _ = w.Write(n[:])
	_, _ = w.Write(v)
}

// The §4.7.10 delivery record versions. A record of version 3 frames the
// serving layer and the SHA-384 digests and is hashed with SHA-384, and a
// record of version 2 frames neither and is hashed with SHA-256. Version 4
// holds the fields of version 3 and differs only in its tag and in the
// envelope of its delivery signature, an ML-DSA-87 signature where version 3
// carries an Ed25519 one. A client names the highest version it implements,
// and the registry's signing key decides between 3 and 4 (§7.2 Delivery
// record version).
const (
	DeliveryRecordV2 = 2
	DeliveryRecordV3 = 3
	DeliveryRecordV4 = 4
)

// deliveryRecordTagV2, deliveryRecordTagV3, and deliveryRecordTagV4 are the
// framed leading values of the §4.7.10 delivery streams of each record
// version.
const (
	deliveryRecordTagV2 = "podium/delivery-record/2"
	deliveryRecordTagV3 = "podium/delivery-record/3"
	deliveryRecordTagV4 = "podium/delivery-record/4"
)

// FramesLayer reports whether a record of recordVersion frames the serving
// layer, the content digest, and the resource content digests: version 3 and
// version 4 do, and version 2 does not. Every rule that §4.7.10 states for a
// version 3 record applies to version 4, so code that branches on the record
// version tests this rather than equality with version 3.
//
// Spec: §4.7.10
func FramesLayer(recordVersion int) bool {
	return recordVersion == DeliveryRecordV3 || recordVersion == DeliveryRecordV4
}

// DeliveryRecord is the §4.7.10 delivery record: the values one load response
// serves, as the registry composes them and as the consumer receives them.
// Every field is the served value, so for a skill with no ARTIFACT.md the
// Frontmatter is the §4.3.4 synthesized document rather than the stored
// zero-length ARTIFACT.md.
type DeliveryRecord struct {
	// RecordVersion is the record version the response carries:
	// DeliveryRecordV3 and DeliveryRecordV4 frame Layer, ContentDigest, and
	// ResourceDigests, and every other value, the zero value included, is a
	// version 2 record, which frames none of them.
	RecordVersion int
	// ID is the canonical artifact ID the response carries.
	ID string
	// Layer is the ID of the serving layer, framed by a version 3 record only.
	// A row that an earlier release stored with no layer frames a zero-length
	// value.
	Layer string
	// Version is the resolved semver the response carries.
	Version string
	// Type is the served artifact type.
	Type string
	// ContentHash is the §4.7.6 content hash of the stored artifact the
	// response was composed from, as served.
	ContentHash string
	// ContentDigest is the content digest a version 3 record frames after
	// ContentHash: "sha384:" followed by the lowercase hexadecimal SHA-384
	// digest of the same §4.7.6 canonical serialization, as served.
	ContentDigest string
	// Sensitivity is the served sensitivity value.
	Sensitivity string
	// ArtifactRevision is the §4.7.10 ingest time of the served version in
	// the FormatArtifactRevision encoding, served as artifact_revision.
	ArtifactRevision string
	// Frontmatter is the served ARTIFACT.md document.
	Frontmatter string
	// ManifestBody is the served manifest body.
	ManifestBody string
	// SkillRaw is the served SKILL.md, empty when the artifact has none.
	SkillRaw string
	// Resources maps each bundled resource's path to its content hash, the
	// "sha256:" value of its body.
	Resources map[string]string
	// ResourceDigests maps each bundled resource's path to its resource
	// content digest, the "sha384:" value of its body, which a version 3
	// record frames after the path's content hash. A path absent from it
	// frames a zero-length value.
	ResourceDigests map[string]string
}

// DeliveryHash returns the §4.7.10 delivery hash of rec. A version 2 record
// is "sha256:<hex>", the SHA-256 digest over the framed tag
// "podium/delivery-record/2", the framed ID, version, type, content hash,
// sensitivity, and ingest time, the framed ARTIFACT.md document, manifest
// body, and SKILL.md, and then each bundled resource's framed path and framed
// content hash in ascending byte-wise path order. A version 3 record is
// "sha384:<hex>", the SHA-384 digest over the framed tag
// "podium/delivery-record/3", the framed ID, layer, version, type, content
// hash, content digest, sensitivity, and ingest time, the same three
// documents, and then each bundled resource's framed path, framed content
// hash, and framed resource content digest in the same order. An absent
// SKILL.md frames a zero-length value.
//
// The delivery digest and the §4.7.6 content hash use the same framing and the
// same hex encoding, and both are signed under the same registry-managed key,
// so a stream that framed to the bytes of a stored package would give one
// signature two meanings. Two arguments keep them apart.
//
// A version 3 delivery hash is a SHA-384 digest, and the §4.7.9 envelope signs
// the decoded digest, so its signed message is 48 bytes against the 32 bytes
// of a content-hash signature, and a signature over one never verifies for the
// other.
//
// A version 2 stream is hashed with SHA-256, as the content hash is. Equal
// framed streams frame the same number of values, and a §4.7.6 stream frames
// an even count. The tagged version 2 stream frames an even count too, and it
// reproduces only the content hash of a package whose ARTIFACT.md bytes equal
// the tag. Ingest refuses that package, because the tag carries no frontmatter
// and manifest.ParseArtifact returns manifest.ErrNoFrontmatter, so no stored
// version has that content hash. The same tag argument also separates a
// version 3 stream from a §4.7.6 stream on its own, which matters once a
// SHA-384 value is signed for stored content as well. The two record versions
// start with different tags and use different digests, so a record of one
// version never reproduces the digest of a record of the other.
//
// Resources contribute their content hash, and in version 3 their resource
// content digest, rather than their body. The consumer checks every resource
// body it fetches or decodes against the values the verified record carries,
// which binds the body to the attestation.
//
// The lifecycle fields are absent from the record: the digest must not depend
// on when the record is read, so the single-load path, the batch path, and
// every consumer agree on it. The serving layer is framed by version 3 only,
// and the overrides member, which depends on the caller's view, by neither.
//
// Spec: §4.7.10
func DeliveryHash(rec DeliveryRecord) string {
	if FramesLayer(rec.RecordVersion) {
		return deliveryHashV3(rec)
	}
	h := sha256.New()
	for _, v := range []string{
		deliveryRecordTagV2, rec.ID,
		rec.Version, rec.Type, rec.ContentHash, rec.Sensitivity,
		rec.ArtifactRevision,
		rec.Frontmatter, rec.ManifestBody, rec.SkillRaw,
	} {
		WriteFramed(h, []byte(v))
	}
	for _, p := range sortedPaths(rec.Resources, nil) {
		WriteFramed(h, []byte(p))
		WriteFramed(h, []byte(rec.Resources[p]))
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// deliveryHashV3 is DeliveryHash for a version 3 or version 4 record, which
// share one serialization under different tags. A path that only one of the
// two resource maps names frames a zero-length value for the other, so a
// consumer that dropped a digest cannot reproduce the registry's hash.
func deliveryHashV3(rec DeliveryRecord) string {
	tag := deliveryRecordTagV3
	if rec.RecordVersion == DeliveryRecordV4 {
		tag = deliveryRecordTagV4
	}
	h := sha512.New384()
	for _, v := range []string{
		tag, rec.ID, rec.Layer,
		rec.Version, rec.Type, rec.ContentHash, rec.ContentDigest, rec.Sensitivity,
		rec.ArtifactRevision,
		rec.Frontmatter, rec.ManifestBody, rec.SkillRaw,
	} {
		WriteFramed(h, []byte(v))
	}
	for _, p := range sortedPaths(rec.Resources, rec.ResourceDigests) {
		WriteFramed(h, []byte(p))
		WriteFramed(h, []byte(rec.Resources[p]))
		WriteFramed(h, []byte(rec.ResourceDigests[p]))
	}
	return "sha384:" + hex.EncodeToString(h.Sum(nil))
}

// sortedPaths returns the union of the keys of a and b in ascending byte-wise
// order, which sort.Strings gives for Go strings.
func sortedPaths(a, b map[string]string) []string {
	paths := make([]string, 0, len(a))
	for p := range a {
		paths = append(paths, p)
	}
	for p := range b {
		if _, ok := a[p]; !ok {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	return paths
}

// artifactRevisionLayout is the §7.2.1 control-plane timestamp layout: RFC 3339
// in UTC with exactly six fractional digits and a literal Z.
const artifactRevisionLayout = "2006-01-02T15:04:05.000000Z"

// FormatArtifactRevision encodes an ingest time as the §4.7.10 artifact
// revision. A zero time, which a record written straight to the store carries,
// and a time before the Unix epoch both encode as the epoch, so every stored
// version serves a canonical value that a consumer can parse to unsigned
// microseconds.
// Spec: §4.7.10, §7.2.1
func FormatArtifactRevision(t time.Time) string {
	if t.IsZero() || t.UnixMicro() < 0 {
		t = time.Unix(0, 0)
	}
	return t.UTC().Truncate(time.Microsecond).Format(artifactRevisionLayout)
}
