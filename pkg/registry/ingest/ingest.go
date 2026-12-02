// Package ingest implements the ingest pipeline described in spec
// §7.3.1: fetch a layer's snapshot, walk the diff, run lint as defense
// in depth, validate immutability, content-hash, store manifest and
// bundled resources, and emit an event.
//
// Ingest is the single entry point both the filesystem-source path
// and the (future) Git webhook path call into. Callers supply a layer
// source's fs.FS; ingest does the rest.
package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/audit"
	domainpkg "github.com/lennylabs/podium/pkg/domain"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/layer/source"
	"github.com/lennylabs/podium/pkg/lint"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/objectstore"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
	"github.com/lennylabs/podium/pkg/registry/projection"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/version"
)

// Errors mapping to §6.10 namespaces.
var (
	// ErrLintFailed maps to ingest.lint_failed (§7.3.1).
	ErrLintFailed = errors.New("ingest.lint_failed")
	// ErrFrozen maps to ingest.frozen — a freeze window blocks ingest.
	ErrFrozen = errors.New("ingest.frozen")
	// ErrPublicModeSensitive maps to
	// ingest.public_mode_rejects_sensitive (§13.10).
	ErrPublicModeSensitive = errors.New("ingest.public_mode_rejects_sensitive")
	// ErrSandboxProfileUnenforceable maps to
	// ingest.sandbox_profile_unenforceable (§13.10): the registry is
	// configured with PODIUM_ENFORCE_SANDBOX_PROFILE=true and the artifact's
	// sandbox_profile cannot be honored by the local host.
	ErrSandboxProfileUnenforceable = errors.New("ingest.sandbox_profile_unenforceable")
	// ErrInvalidArtifact wraps structural package errors, such as a
	// root-level manifest with no canonical ID, that fail the layer's ingest
	// and surface as ingest.lint_failed. A manifest that does not parse is a
	// per-artifact rejection in Result.Rejected instead (§4.1).
	ErrInvalidArtifact = errors.New(layer.InvalidArtifactCode)
	// ErrQuotaExceeded maps to quota.storage_exceeded (§4.7.8).
	ErrQuotaExceeded = errors.New("quota.storage_exceeded")
	// ErrAuditVolumeExceeded maps to quota.audit_volume_exceeded (§4.7.8): the
	// tenant has spent its daily audit-volume budget, so a new auditable write
	// is refused until the budget rolls over at the UTC day boundary.
	ErrAuditVolumeExceeded = errors.New("quota.audit_volume_exceeded")
)

// FreezeWindow is one §4.7.2 freeze window: ingest is blocked when
// the current time falls within [Start, End) and the window's blocks
// list includes "ingest".
type FreezeWindow struct {
	Name   string
	Start  time.Time
	End    time.Time
	Blocks []string // typically ["ingest"], may include "layer-config"
	// BreakGlass marks this window as carrying an active
	// break-glass override. The override only applies when the
	// supporting fields (Approvers, Justification, GrantedAt)
	// satisfy the §4.7.2 rule — see ValidateBreakGlass.
	BreakGlass    bool
	Approvers     []string  // ≥ 2 unique IDs required for §4.7.2 dual-signoff
	Justification string    // non-empty string explaining the override
	GrantedAt     time.Time // approval timestamp; auto-expires after 24h
}

// breakGlassMaxAge is the §4.7.2 auto-expiry window for a
// break-glass grant. Grants older than this are refused.
const breakGlassMaxAge = 24 * time.Hour

// ValidateBreakGlass returns nil when the BreakGlass override
// satisfies the §4.7.2 rule (two distinct approvers, non-empty
// justification, ≤24h since GrantedAt). Returns a descriptive
// error otherwise. Callers fold the result into ErrFrozen so the
// freeze stays in effect when the grant is malformed.
func (w FreezeWindow) ValidateBreakGlass(now time.Time) error {
	if !w.BreakGlass {
		return nil
	}
	if w.Justification == "" {
		return fmt.Errorf("break-glass missing justification")
	}
	unique := map[string]bool{}
	for _, a := range w.Approvers {
		unique[a] = true
	}
	if len(unique) < 2 {
		return fmt.Errorf("break-glass requires two distinct approvers (got %d)", len(unique))
	}
	if !w.GrantedAt.IsZero() && now.Sub(w.GrantedAt) > breakGlassMaxAge {
		return fmt.Errorf("break-glass grant expired (>24h since approval)")
	}
	return nil
}

// Active reports whether the window blocks the named operation
// at the given time. A BreakGlass override that fails
// ValidateBreakGlass is treated as if the override were absent
// (the freeze stays in effect).
func (w FreezeWindow) Active(now time.Time, op string) bool {
	if w.BreakGlass && w.ValidateBreakGlass(now) == nil {
		return false
	}
	if now.Before(w.Start) || !now.Before(w.End) {
		return false
	}
	for _, b := range w.Blocks {
		if b == op {
			return true
		}
	}
	return false
}

// uniqueStrings returns its input with duplicates removed. Order
// preserved (first occurrence wins).
func uniqueStrings(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// wouldBlockWithoutBreakGlass returns true when the window's
// time range and Blocks list would block op at now even though
// BreakGlass is set. Used to fire the §8.1 freeze.break_glass
// audit event only on actual overrides (not on out-of-range
// windows that wouldn't have blocked anyway).
func wouldBlockWithoutBreakGlass(w FreezeWindow, now time.Time, op string) bool {
	if now.Before(w.Start) || !now.Before(w.End) {
		return false
	}
	for _, b := range w.Blocks {
		if b == op {
			return true
		}
	}
	return false
}

// Request is a single layer ingest invocation.
type Request struct {
	// TenantID identifies the org owning the layer. Required.
	TenantID string
	// LayerID identifies the layer being ingested.
	LayerID string
	// Sensitivity floor: artifacts with sensitivity below the floor are
	// rejected at ingest. Used by §13.10 public mode to refuse medium
	// and high sensitivity. Empty means no floor.
	RejectAtOrAbove manifest.Sensitivity
	// EnforceSandboxProfile turns the §13.10 sandbox-profile ingest gate on.
	// When true, an artifact whose sandbox_profile is neither unrestricted
	// nor listed in EnforceableSandboxProfiles is rejected with
	// ingest.sandbox_profile_unenforceable. The standalone default leaves
	// this false so sandbox_profile stays informational (§13.10);
	// PODIUM_ENFORCE_SANDBOX_PROFILE=true sets it for multi-user setups.
	EnforceSandboxProfile bool
	// EnforceableSandboxProfiles lists the sandbox profiles the local host
	// can honor (PODIUM_HOST_SANDBOXES, default unrestricted). unrestricted
	// and the empty profile are always enforceable. Consulted only when
	// EnforceSandboxProfile is true.
	EnforceableSandboxProfiles []string
	// FreezeWindows blocks ingest when any window is currently active
	// (§4.7.2). An ingest with BreakGlass=true bypasses the windows.
	FreezeWindows []FreezeWindow
	// StorageQuotaBytes is the per-tenant storage budget. Zero disables.
	// Ingest sums frontmatter + body + bundled-resource bytes against
	// the quota and returns ErrQuotaExceeded when exceeded (§4.7.8).
	StorageQuotaBytes int64
	// CurrentStorageBytes is the bytes already stored against the
	// quota. Caller queries the store for this; ingest cannot
	// (it would have to walk every manifest).
	CurrentStorageBytes int64
	// ArtifactCountQuota is the per-tenant maximum number of
	// distinct artifact IDs (§4.7.8). Zero disables.
	ArtifactCountQuota int
	// CurrentArtifactCount is the current number of distinct
	// artifact IDs already stored against the quota. The caller
	// queries the store for this.
	CurrentArtifactCount int
	// Files is the source's snapshot exposed as fs.FS. The Local
	// LayerSourceProvider produces this from source.ConfinedFS; the Git
	// provider exposes the checked-out tree the same way.
	Files fs.FS
	// Linter applies §4.3 lint rules. Lint errors are reported in
	// Result.LintFailures and abort the per-artifact ingest.
	Linter *lint.Linter
	// Clock provides ingest timestamps; defaults to clock.Real.
	Clock clock.Clock
	// Embedder generates the §4.7 vector embedding for each newly
	// accepted artifact. Optional: when nil, ingest writes manifests
	// without embeddings and search degrades to BM25-only for those
	// artifacts. An EmbeddingFailure entry records artifacts whose
	// embedding call failed transiently; `podium admin reembed`
	// retries.
	Embedder EmbedderFunc
	// VectorPut persists the embedding atomically per row. Required
	// when Embedder is set; nil otherwise. Atomic-per-row upsert
	// means search continues to return the prior vector until the
	// new one lands.
	VectorPut VectorPutFunc
	// VectorDelete removes the vector of one (tenant, layer, id, version)
	// from the search index. The §4.6 takeover calls it for each version it
	// deleted, with the layer the version belonged to.
	// Nil deletes no vector, which a registry with no vector backend passes.
	VectorDelete VectorDeleteFunc
	// DomainVectorPut persists a DOMAIN.md projection embedding (§4.7
	// "Domain embeddings") into the domain index that search_domains
	// queries. Set alongside Embedder to embed domains at ingest; nil
	// leaves search_domains BM25-only. The wiring closure supplies the
	// reserved domain version, so ingest stays unaware of it.
	DomainVectorPut DomainVectorPutFunc
	// DomainVectorDelete deletes one layer's DOMAIN.md embedding for a path.
	// A cycle that embeds no DOMAIN.md (no Embedder or no DomainVectorPut, as
	// on the managed backends) calls it for each DOMAIN.md record it stores
	// that the layer did not serve or whose source changed, so no earlier
	// text, such as an earlier registration's record it revives, ranks the
	// path. Nil deletes nothing.
	DomainVectorDelete DomainVectorDeleteFunc
	// PublishEvent fires §7.6 change events as artifacts ingest.
	// Optional: when nil, ingest stays silent. Per-artifact:
	//   - artifact.published with {id, version, content_hash, layer, tenant}
	//   - artifact.deprecated when an ingested manifest sets deprecated:true
	// Each event carries a core.EventScope naming its tenant, layer,
	// and artifact ID or domain path. The orchestrator wraps
	// Server.PublishEvent for the production path; tests use a fake.
	PublishEvent EventEmitter
	// Signer signs every newly accepted manifest's content hash and
	// stores the resulting envelope on the ManifestRecord. Optional:
	// when nil, ingest stores no signature and downstream
	// materialize-time verification (PODIUM_VERIFY_SIGNATURES) sees
	// an empty envelope. The registry wires the registry-managed key
	// (sign.RegistryManagedKey) when its signing mode is on; no registry
	// signing mode produces a keyless envelope (§4.7.9).
	Signer SignerFunc
	// AuditEmit, when non-nil, receives §8.1 audit events the
	// ingest pipeline produces. Distinct from PublishEvent: the
	// latter is the §7.6 SSE / outbound webhook stream for
	// downstream tooling; AuditEmit feeds the operator-side §8
	// audit log.
	AuditEmit AuditEmitterFunc
	// ResourcePut uploads each bundled resource to the §7.2 data-plane
	// object store keyed by its content hash (§4.4 deduplicates identical
	// bytes across versions). Optional: when nil, ingest keeps every
	// resource's bytes inline on the manifest record (the no-object-store
	// deployment, where resources stay inline regardless of size). When
	// set, resources above the §4.2 inline cutoff upload to the store and
	// drop their inline copy so the control plane never carries large
	// bytes.
	ResourcePut ResourcePutFunc
	// CallerID identifies the operator triggering ingest. Embedded
	// into the audit event's Caller field. Optional.
	CallerID string
	// UseVectorOutbox routes embedding through the §4.7.2 transactional outbox
	// instead of the synchronous inline path. The orchestrator sets it for an
	// external (managed) vector backend so ingest commits the manifest and a
	// vector_pending row in one transaction and never blocks on the external
	// service; a background drain worker reconciles the backend. It has effect
	// only when the store implements store.VectorOutbox; collocated backends
	// leave it false and keep the inline fast path.
	UseVectorOutbox bool
	// SemanticOverlap, when non-nil, computes and stores the §7.3.1 overlap
	// records of the artifacts this cycle stores as a new version, after the
	// cycle's writes, and its diagnostics join Result.Advisories. The registry
	// sets it when PODIUM_LINT_SEMANTIC_OVERLAP is on and the vector backend
	// is collocated; nil computes nothing.
	SemanticOverlap SemanticOverlapFunc
	// IngestClaim is the claim the cycle took on its layer before its
	// snapshot (store.ClaimLayerIngest). When set, the cycle stores nothing
	// unless the layer still holds the claim when the writes start, and it
	// removes artifacts only while the layer holds it. Empty skips both
	// checks, for a caller with no stored layer row. Such a caller runs one
	// cycle of the layer at a time: two unclaimed cycles that both find a
	// version absent and both put the same bytes each report it accepted,
	// because the store's second put of identical bytes is a no-op that
	// returns no error.
	IngestClaim string
	// OnFirstWrite, when non-nil, is called once, after the checks that
	// precede the cycle's writes and before its first store write. A caller
	// that holds a claim uses it to tell a cycle that failed before writing,
	// whose claim it may hand back, from one that failed after, whose claim
	// it keeps (§7.3.1).
	OnFirstWrite func()
	// Attestation runs the §4.7.11 attestation steps of a layer whose
	// resolved trust mode is warn or require (AttestationConfig.Cycle). Nil
	// runs none and writes no attestation record, which is the mode none.
	Attestation *AttestationCycle
}

// SemanticOverlapFunc computes the §7.3.1 overlap records of the (artifact,
// version) pairs an ingest cycle of layerID in tenantID stored as new
// versions and returns lint.semantic_overlap advisories for them. It never
// fails the cycle.
//
// Spec: §7.3.1
type SemanticOverlapFunc func(ctx context.Context, tenantID, layerID string, stored []IngestedArtifact) []lint.Diagnostic

// AuditEmitterFunc is the audit-emission seam ingest uses to
// surface ingest events into the §8 audit log.
type AuditEmitterFunc func(eventType, target string, ctxFields map[string]string)

// SignerFunc signs the content hash of a freshly-ingested manifest
// and returns an opaque envelope. Wraps sign.Provider.Sign, whose
// context-first signature it mirrors (spec: §9.3).
type SignerFunc func(ctx context.Context, contentHash string) (string, error)

// tenantHasArtifact reports whether the tenant already has a
// manifest for artifactID — we don't double-count distinct
// artifacts when ingesting a new version of an existing one.
func (r *Request) tenantHasArtifact(ctx context.Context, st store.Store, artifactID string) bool {
	all, err := st.ListManifests(ctx, r.TenantID)
	if err != nil {
		return false
	}
	for _, m := range all {
		if m.ArtifactID == artifactID {
			return true
		}
	}
	return false
}

// tenantHasNonDeprecatedVersion reports whether the tenant already
// stores a non-deprecated manifest for artifactID. A new deprecated
// version of an artifact that previously had a non-deprecated version
// is the §7.3.2 "flipped deprecated: true" transition; a version born
// deprecated has no such prior state. Called after the new version is
// committed, the just-stored deprecated record is excluded by the
// !Deprecated filter, so the result reflects the prior state.
func (r *Request) tenantHasNonDeprecatedVersion(ctx context.Context, st store.Store, artifactID string) bool {
	all, err := st.ListManifests(ctx, r.TenantID)
	if err != nil {
		return false
	}
	for _, m := range all {
		if m.ArtifactID == artifactID && !m.Deprecated {
			return true
		}
	}
	return false
}

// EventEmitter is the §7.6 publish surface. The signature matches
// Server.PublishEvent so the orchestrator passes the server's method
// directly. The ctx carries the §7.3.2 trace id and actor (via the
// request's audit metadata) through to the outbound webhook body.
// scope names the tenant, layers, and path the event concerns; the
// stream evaluates subscriber visibility against it rather than
// against payload keys, which differ by event type. A scope with no
// tenant or no layer reaches no stream subscriber.
//
// Spec: §7.6
type EventEmitter func(ctx context.Context, scope core.EventScope, eventType string, data map[string]any)

// EmbedderFunc converts the embedding text projection of a manifest
// into a vector. Implementations wrap pkg/embedding.Provider.Embed
// for a single text.
type EmbedderFunc func(ctx context.Context, text string) ([]float32, error)

// VectorPutFunc persists the embedding for one (tenant, id,
// version) tuple and records the layer that contributed it, which the
// §4.7 vector query filters on. Atomic per row.
type VectorPutFunc func(ctx context.Context, tenantID, layerID, artifactID, version string, vec []float32) error

// VectorDeleteFunc removes the vector of one (tenant, layer, id, version)
// from the search index. The layer is the one the vector was written for,
// which a backend that keys its vectors by layer (Pinecone) needs.
type VectorDeleteFunc func(ctx context.Context, tenantID, layerID, artifactID, version string) error

// DomainVectorDeleteFunc deletes the embedding of one layer's DOMAIN.md at a
// path from the domain index.
type DomainVectorDeleteFunc func(ctx context.Context, tenantID, layerID, domainPath string) error

// DomainVectorPutFunc persists the embedding for one layer's DOMAIN.md
// projection, keyed by (tenant, layer, domain path). The §4.7 domain index
// reuses the same vector backend as artifacts under a reserved version that
// names the layer; the wiring closure builds that version so ingest need not
// know it. The layer is part of the key, so a DOMAIN.md in one layer never
// replaces the embedding of another layer's DOMAIN.md at the same path. A nil
// vec deletes the layer's row for the path; ingest passes one when the
// DOMAIN.md has nothing to embed or its embedding fails (§4.7).
type DomainVectorPutFunc func(ctx context.Context, tenantID, layerID, domainPath string, vec []float32) error

// ResourcePutFunc uploads one bundled resource's bytes to the §7.2
// data-plane object store, keyed by its content hash. Wraps
// objectstore.Provider.Put; the wiring closure supplies the configured
// store so ingest stays unaware of the backend.
type ResourcePutFunc func(ctx context.Context, key string, body []byte, contentType string) error

// Result reports what happened.
type Result struct {
	// Accepted is the number of (artifact_id, version) pairs newly stored.
	Accepted int
	// Idempotent is the number of pairs that matched an existing
	// (id, version, content_hash) triple and were no-ops.
	Idempotent int
	// Ingested lists the (artifact_id, version) pairs present in the layer
	// after this snapshot: both newly accepted pairs and idempotent no-ops.
	// It backs the per-artifact confirmation the `podium layer reingest` CLI
	// prints (§0 quickstart) and the reingest endpoint's `artifacts` field.
	Ingested []IngestedArtifact
	// LintFailures collects diagnostics for artifacts rejected by lint.
	LintFailures []lint.Diagnostic
	// Conflicts reports (id, version) pairs that already exist with a
	// different content hash. Each entry is a distinct §4.7 immutability
	// violation.
	Conflicts []ConflictReport
	// Rejected reports artifacts rejected for other reasons (sensitivity
	// floor, parse failure, missing SKILL.md for type: skill, etc.).
	Rejected []RejectedArtifact
	// EmbeddingFailures records artifacts that ingested successfully
	// but whose embedding call failed (provider unreachable, vector
	// store down). The manifest is searchable via BM25 only until
	// `podium admin reembed` retries.
	EmbeddingFailures []EmbeddingFailure
	// Advisories collects the §7.3.1 catalog advisories that ingest runs
	// over the ingested layer's records: lint.thin_description,
	// lint.colliding_descriptions, and lint.near_duplicate_content. It
	// also carries the §12 DOMAIN.md advisories raised while persisting
	// domain records. They are warnings that never block ingest; they
	// surface to domain owners so authored descriptions and content can
	// be improved.
	//
	// Spec: §7.3.1
	Advisories []lint.Diagnostic
	// Removed lists, sorted, the artifacts the cycle soft-deleted because the
	// snapshot no longer contains their package. A completed cycle sets it,
	// to an empty slice when it removed nothing.
	//
	// Spec: §7.3.1 (Removed artifacts)
	Removed []string
	// Superseded reports that a later cycle of the layer claimed it before
	// this cycle's check before its writes or its removal check, so the cycle
	// stopped there, removed nothing, and its caller records neither its
	// reference nor its time on the layer.
	//
	// Spec: §7.3.1 (Removed artifacts)
	Superseded bool
	// Attestation is the result of the cycle's attestation steps under warn
	// or require, nil under none.
	//
	// Spec: §4.7.11
	Attestation *AttestationReport
}

// IngestedArtifact names an (artifact_id, version) pair present in a layer
// after a snapshot. It is the unit the reingest endpoint and CLI report.
type IngestedArtifact struct {
	ArtifactID string
	Version    string
	// Accepted is true when this snapshot newly stored the pair and false
	// when the pair matched the stored content and was a no-op. The two
	// outcomes are counted separately in Accepted and Idempotent, so a
	// reader that wants the artifacts behind either count needs the
	// distinction carried per pair.
	Accepted bool
}

// EmbeddingFailure names an artifact whose post-ingest embedding
// step failed. Search degrades to BM25 for that artifact.
type EmbeddingFailure struct {
	ArtifactID string
	Version    string
	// Reason is the dependency's error, for the registry's own log.
	Reason string
	// PublicReason is the fixed text a response carries in place of Reason,
	// which holds the embedding provider's, the vector backend's, or the
	// metadata store's error.
	//
	// Spec: §6.10 (Internal failures)
	PublicReason string
}

// The fixed reasons a response carries for a failure inside the registry,
// one per kind of failure. The dependency's own error stays in Reason.
//
// Spec: §6.10 (Internal failures)
const (
	ReasonSignFailed         = "the registry could not sign the artifact"
	ReasonResourcesNotStored = "the registry could not store the artifact's bundled resources"
	ReasonEmbedFailed        = "the registry could not embed the artifact"
	ReasonDomainEmbedFailed  = "the registry could not embed the DOMAIN.md"
	ReasonDomainVectorsKept  = "the registry could not delete a stale DOMAIN.md embedding"
)

// ConflictReport names a (id, version) that already has different bytes, or
// that a soft-deleted row holds.
type ConflictReport struct {
	ArtifactID string
	Version    string
	// OldHash is the content hash of the row holding the version. It is empty
	// only when the commit refused the version and no holding row could be
	// read afterwards.
	OldHash string
	NewHash string
	// Removed reports that the holding row is a version §7.3.1 removed: a
	// soft-deleted row this cycle cannot restore, which holds the version
	// whatever the new content hash is.
	Removed bool
	// Concurrent reports a conflict that another layer's concurrent ingest
	// caused: a registry-assigned version it took, or a user-defined layer's
	// row that outlasted an admin-defined layer's takeover rounds. The
	// layer's next ingest stores the artifact, so the report carries no hash
	// and does not direct the author to change the version.
	//
	// Spec: §7.3.1 (A version another layer holds)
	Concurrent bool
}

// RejectedArtifact names an artifact rejected at ingest with a reason.
type RejectedArtifact struct {
	ArtifactID string
	Reason     string
	// PublicReason is the fixed text a response carries in place of Reason
	// when Reason holds a dependency's error, the signing provider's or the
	// object store's. It is empty when Reason describes the artifact's own
	// content, which a response carries as it is.
	//
	// Spec: §6.10 (Internal failures)
	PublicReason string
	Code         string // §6.10 namespaced code
	// Details carries the structured detail the rejecting rule defines: the
	// constraint of the §4.1 unparseable-manifest rule
	// (manifest_unparseable), of the §4.6 no-inheritance rule
	// (extends_removed), of the §4.1 removed-type rule (type_removed), and of
	// the §7.3.1 registry-assigned-version rule
	// (auto_version_duplicate_content). It is nil for every rule that defines
	// none.
	//
	// Spec: §4.1, §4.6, §7.3.1
	Details map[string]any
}

// Ingest runs the pipeline against st and returns a Result.
//
// Ingest is idempotent: running it twice with the same inputs has the
// same effect as running it once.
func Ingest(ctx context.Context, st store.Store, req Request) (*Result, error) {
	if req.TenantID == "" {
		return nil, errors.New("ingest: TenantID is required")
	}
	if req.Files == nil {
		return nil, fmt.Errorf("ingest: Files is required (no snapshot)")
	}
	if req.Clock == nil {
		req.Clock = clock.Real{}
	}
	if req.Linter == nil {
		req.Linter = &lint.Linter{}
	}

	// §4.7.2 freeze-window enforcement: refuse ingest when any active
	// window blocks it. Break-glass windows that would otherwise
	// block emit a §8.1 freeze.break_glass audit event so the
	// override is recorded.
	for _, w := range req.FreezeWindows {
		if w.Active(req.Clock.Now(), "ingest") {
			return nil, fmt.Errorf("%w: window %q active", ErrFrozen, w.Name)
		}
		if w.BreakGlass && wouldBlockWithoutBreakGlass(w, req.Clock.Now(), "ingest") {
			// Only fire when the §4.7.2 grant is valid; an
			// invalid grant left the window Active above and
			// already returned ErrFrozen.
			if w.ValidateBreakGlass(req.Clock.Now()) != nil {
				continue
			}
			if req.AuditEmit != nil {
				req.AuditEmit("freeze.break_glass", req.LayerID, map[string]string{
					"window":        w.Name,
					"caller":        req.CallerID,
					"approvers":     strings.Join(uniqueStrings(w.Approvers), ","),
					"justification": w.Justification,
				})
			}
		}
	}

	now := req.Clock.Now().UTC()

	// Spec: §4.7.11 (Ingest verification) — a cycle of a layer whose policy
	// is invalid is refused after its claim and before it reads its snapshot.
	att := req.Attestation
	if att != nil {
		att.bind(req.Clock, req.AuditEmit, req.PublishEvent)
		if superseded, err := att.CheckPolicy(ctx, st, req.OnFirstWrite); superseded || err != nil {
			return supersededResult(superseded, err)
		}
	}
	// Spec: §4.7.11 (Snapshot reads) — the cycle reads each file of its
	// snapshot once, so the bytes the layer step digests are the bytes the
	// cycle parses, stores, and serves.
	req.Files = readOnce(req.Files)
	// Spec: §4.7.11 (Ingest verification) — the domain walk and package
	// discovery run before the cycle's first store write, so the attestation
	// steps can refuse a cycle that has written nothing.
	domainRecs, err := walkDomains(req.Files, req.TenantID, req.LayerID)
	if err != nil {
		return nil, err
	}
	// Walk the layer's filesystem to find every package: a directory holding
	// ARTIFACT.md, or one holding SKILL.md below no other package (§4.2).
	all, err := walkLayer(req.Files, req.LayerID)
	if err != nil {
		return nil, err
	}
	// Spec: §7.3.1 (Removed artifacts) — every package the snapshot holds
	// counts as present, whatever the cycle then does with it.
	inSnapshot := make(map[string]bool, len(all))
	for _, rec := range all {
		inSnapshot[rec.ID] = true
	}

	// The §4.1 unparseable-manifest rule, the §4.6 no-inheritance rule, and
	// the §4.1 removed-type rule run before lint and before every other
	// per-artifact rule, and the refused records leave the set lint, the
	// description advisories, and the server_identifier index read, so a
	// refused mcp-server never resolves an mcpServers edge and an unparseable
	// record, which carries no parsed fields, reaches no later rule.
	records, refused := refuseInvalidArtifacts(all)

	// Spec: §4.7.11 (Ingest verification) — the layer step, then the artifact
	// step for the artifacts the pre-lint rules keep, then the attestation
	// record write, which is the cycle's first store write and checks its
	// claim. A cycle without attestation steps checks its claim alone.
	var verdict *attestationVerdict
	if att.verifies() {
		var superseded bool
		verdict, superseded, err = att.run(ctx, st, req.Files, all, records, req.OnFirstWrite)
		if superseded || err != nil {
			return supersededResult(superseded, err)
		}
	} else if superseded, err := checkClaim(ctx, st, req, now); superseded || err != nil {
		return supersededResult(superseded, err)
	}

	// §4.5.1 — persist every DOMAIN.md so load_domain can read domain
	// composition (description, keywords, unlisted, include/exclude,
	// per-domain discovery overrides) and merge candidates across
	// layers (§4.5.4). DOMAIN.md is not an artifact and is not subject
	// to artifact lint; a malformed one is skipped (manifest-parse
	// lint rules cover it) so it never blocks artifact ingest.
	// §8.1: a DOMAIN.md that is newly added or whose source changed since
	// the previous ingest emits domain.published. Compare against the
	// stored record so an unchanged re-ingest stays quiet.
	domainAdvisories, removedDomains, err := persistDomains(ctx, st, req, domainRecs)
	if errors.Is(err, store.ErrIngestSuperseded) {
		return supersededResult(true, nil)
	}
	if err != nil {
		return nil, err
	}

	// Run lint over the collected set; diagnostics with severity Error
	// abort their artifact's ingest.
	diags := req.Linter.Lint(ctx, nil, records)

	res := &Result{Rejected: refused, Attestation: verdict.report(att)}
	errsByID := groupLintErrors(diags)

	// The §7.3.1 catalog advisories run over the ingested layer's records,
	// so the pairwise checks compare artifacts within this layer only. They
	// do not gate ingest. req.Linter supplies the thresholds, so an
	// operator's PODIUM_LINT_* values apply here as in `podium lint`.
	//
	// Spec: §7.3.1
	res.Advisories = (&lint.Linter{Rules: req.Linter.AdvisoryRules()}).Lint(ctx, nil, records)
	// §12: carry the newly-set unlisted: true advisories
	// collected while persisting DOMAIN.md records. DOMAIN.md is not an
	// artifact, so the check runs in the domain loop above rather than as
	// an artifact lint rule.
	res.Advisories = append(res.Advisories, domainAdvisories...)
	// Spec: §4.5.1 (A DOMAIN.md that does not parse) — the registry reads such
	// a file as unlisted: true, and a key the section does not define sets
	// nothing, so the cycle warns its author of either.
	for _, dr := range domainRecs {
		if diag, bad := lint.DomainUnparseable(dr.Path, dr.Raw); bad {
			res.Advisories = append(res.Advisories, diag)
		}
		if diag, bad := lint.DomainUnknownFields(dr.Path, dr.Raw); bad {
			res.Advisories = append(res.Advisories, diag)
		}
	}

	// §4.7 "Domain embeddings": embed each DOMAIN.md projection
	// (description + keywords + truncated body) into the domain index so
	// search_domains has a semantic ranker. A failed embed does not block
	// ingest; the domain stays BM25-searchable and `podium admin reembed`
	// can retry. Runs after res is initialized so failures are reported.
	if req.Embedder != nil && req.DomainVectorPut != nil {
		for _, dr := range domainRecs {
			if err := embedDomain(ctx, req, dr); err != nil {
				res.EmbeddingFailures = append(res.EmbeddingFailures, EmbeddingFailure{
					ArtifactID:   dr.Path,
					Reason:       err.Error(),
					PublicReason: ReasonDomainEmbedFailed,
				})
			}
		}
	} else if marksDomainEmbeddings(req) {
		res.EmbeddingFailures = append(res.EmbeddingFailures, deleteStaleDomainVectors(ctx, st, req)...)
	}

	// spec: §4.6 — two layers contributing the same canonical ID is a
	// forbidden silent shadow. The server-store path keys records by
	// (tenant, id, version) with the layer excluded, so without this check a
	// same-ID record from another layer is stored and silently shadows at
	// read time. Index the manifests already contributed by other layers so
	// the per-record check can spot it.
	//
	// Spec: §7.3.1, §4.7.6 — the same listing, soft-deleted rows included,
	// is the input from which a skill that declares no version receives its
	// registry-assigned version. One read serves both, and a failed read
	// aborts the call, because neither check can be evaluated without it.
	rowsByID, err := listManifestRows(ctx, st, req.TenantID)
	if err != nil {
		return nil, err
	}
	// Spec: §4.6 (Collisions) — the collision check and the takeover depend
	// on the classes of the layers that hold each ID.
	userDefined, stored, err := layerClasses(ctx, st, req.TenantID)
	if err != nil {
		return nil, err
	}
	exempt := collisionExempt(req.LayerID, userDefined)
	crossLayerByID := crossLayerRows(rowsByID, req.LayerID, exempt)

	// Spec: §4.7.11 (Verified links, Unverified links) — the cycle links the
	// versions it stores or classifies as unchanged, in one write after its
	// artifacts and before its removals.
	plan, err := newLinkPlan(ctx, st, att, now)
	if err != nil {
		return nil, err
	}
	if verdict != nil {
		plan.evaluated = verdict.bundles
	}
	plan.readUnverified(ctx, req.Files)

	// spec: §4.7.3 — mcpServers edges resolve to the mcp-server
	// artifact that declares the matching server_identifier. Index the
	// server_identifier of every mcp-server in this ingest set once so
	// edgesFor can resolve consumer references against siblings.
	serverIDs := serverIdentifierIndex(records)

	for _, rec := range records {
		// Spec: §4.7.11 (Artifact step) — an artifact the artifact step drops
		// is reported with its attestation code and never counted as a lint
		// failure, so its own lint diagnostics are discarded. It stays in the
		// set lint read and in the server_identifier index.
		if rej, dropped := verdict.drop(rec.ID); dropped {
			res.Rejected = append(res.Rejected, rej)
			// Spec: §4.7.11 (Attestation outcome) — the cycle evaluated the
			// bytes of a stored version the dropped artifact is unchanged
			// from, so that version takes the failed outcome.
			if row, ok := unchangedRow(rec, req, rowsByID, now); ok {
				plan.outcome(row, att.versionOutcome(verdict, rec.ID, false, now))
			}
			continue
		}
		// Lint blocks ingest at error severity.
		if errs, ok := errsByID[rec.ID]; ok {
			res.LintFailures = append(res.LintFailures, errs...)
			continue
		}

		// Sensitivity floor (public mode) per §13.10, on the §4.3.4 resolved value.
		if rej, over := sensitivityRejection(rec.ID, req.RejectAtOrAbove, rec.Artifact.Sensitivity); over {
			res.Rejected = append(res.Rejected, rej)
			continue
		}

		// Sandbox-profile ingest gate per §13.10: with
		// PODIUM_ENFORCE_SANDBOX_PROFILE=true the registry refuses to ingest
		// an artifact whose declared sandbox_profile cannot be honored by the
		// local host. Off by default so standalone treats sandbox_profile as
		// informational.
		if req.EnforceSandboxProfile &&
			sandboxProfileUnenforceable(string(rec.Artifact.SandboxProfile), req.EnforceableSandboxProfiles) {
			res.Rejected = append(res.Rejected, RejectedArtifact{
				ArtifactID: rec.ID,
				Reason: fmt.Sprintf("sandbox_profile %q cannot be enforced locally (host honors %s)",
					rec.Artifact.SandboxProfile, sandboxProfileList(req.EnforceableSandboxProfiles)),
				Code: "ingest.sandbox_profile_unenforceable",
			})
			continue
		}

		mr, err := manifestRecordFor(rec, req.TenantID, req.LayerID, now)
		if err != nil {
			res.Rejected = append(res.Rejected, RejectedArtifact{
				ArtifactID: rec.ID,
				Reason:     err.Error(),
				Code:       layer.InvalidArtifactCode,
			})
			continue
		}

		// spec: §4.6 — reject every cross-layer same-ID collision. Anything
		// else is a silent shadow, which the spec forbids. A soft-deleted or
		// retired row is not in crossLayerByID (crossLayerRows), and neither
		// is a user-defined layer's row in an admin-defined layer's cycle,
		// which takes the ID in the transaction that stores the version.
		//
		// Spec: §7.3.1 (A version another layer holds) — an authored version
		// that another layer's row holds, served, soft-deleted, or retired,
		// is the same collision. Both are decided here, before the quota
		// checks, the signing, and the upload, so the answer and its side
		// effects do not depend on the holding row's state.
		if holder, held := otherLayerHold(crossLayerByID[mr.ArtifactID], rowsByID[mr.ArtifactID], rec.VersionAssigned, mr.Version, req.LayerID, exempt); held {
			res.Rejected = append(res.Rejected, collisionRejection(req.TenantID, req.LayerID, mr.ArtifactID, holder))
			continue
		}

		// §4.7.8 quota enforcement: refuse the artifact if accepting
		// it would push current storage past the configured budget.
		if req.StorageQuotaBytes > 0 {
			projected := req.CurrentStorageBytes + recordBytes(mr)
			if projected > req.StorageQuotaBytes {
				res.Rejected = append(res.Rejected, RejectedArtifact{
					ArtifactID: rec.ID,
					Reason: fmt.Sprintf("would push storage to %d bytes; quota is %d",
						projected, req.StorageQuotaBytes),
					Code: "quota.storage_exceeded",
				})
				continue
			}
			req.CurrentStorageBytes = projected
		}

		// §4.7.8 artifact-count quota: refuse the artifact when it
		// would be the (Quota+1)-th distinct artifact id. Versions
		// of an existing id don't count against the cap.
		if req.ArtifactCountQuota > 0 && !req.tenantHasArtifact(ctx, st, mr.ArtifactID) {
			projected := req.CurrentArtifactCount + 1
			if projected > req.ArtifactCountQuota {
				res.Rejected = append(res.Rejected, RejectedArtifact{
					ArtifactID: rec.ID,
					Reason: fmt.Sprintf(
						"artifact count %d would exceed quota %d",
						projected, req.ArtifactCountQuota),
					Code: "quota.artifact_count_exceeded",
				})
				continue
			}
			req.CurrentArtifactCount = projected
		}

		// Distinguish accepted vs idempotent vs immutable-violation, and
		// assign the version of a skill that declares none. An admin-defined
		// layer's cycle takes the ID from the user-defined layers in the
		// transaction that stores the version (§4.6).
		placer := &manifestPlacer{st: st, req: req, rec: rec, mr: &mr, exempt: exempt,
			take: exempt != nil && (len(exempt) > 0 || stored[req.LayerID])}
		placed, err := placer.place(ctx, rowsByID)
		if errors.Is(err, store.ErrIngestSuperseded) {
			// Spec: §7.3.1 (Removed artifacts) — a later claim or an
			// unregister superseded the cycle at this version's write: it
			// stores and removes nothing more.
			res.Removed, res.Superseded = []string{}, true
			return res, nil
		}
		if err != nil {
			return nil, err
		}
		if placed.idempotent {
			err := placer.takeUnchanged(ctx, rowsByID)
			if errors.Is(err, store.ErrIngestSuperseded) {
				// Spec: §4.6, §7.3.1 (Removed artifacts) — the takeover
				// applies only under the cycle's claim.
				res.Removed, res.Superseded = []string{}, true
				return res, nil
			}
			if err != nil {
				return nil, err
			}
		}
		recordTakeover(ctx, req, mr.ArtifactID, placer.taken)
		switch {
		case placed.rejected != nil:
			res.Rejected = append(res.Rejected, *placed.rejected)
			continue
		case placed.conflict != nil:
			res.Conflicts = append(res.Conflicts, *placed.conflict)
			continue
		case placed.idempotent:
			res.Idempotent++
			res.Ingested = append(res.Ingested, IngestedArtifact{ArtifactID: mr.ArtifactID, Version: mr.Version})
			plan.version(&rec, mr.ArtifactID, mr.Version, att.versionOutcome(verdict, rec.ID, true, now), storedRow(rowsByID, mr.ArtifactID, mr.Version))
			// Spec: §4.6 (Collisions) — the takeover keeps the layer's own
			// edges for the ID, so an unchanged version records none again.
			continue
		}
		// Spec: §4.7.11 (Attestation outcome) — a version the cycle stores
		// holds not_evaluated until the cycle's link write gives it the
		// outcome the cycle evaluated, under the policy it claimed under.
		plan.version(&rec, mr.ArtifactID, mr.Version, att.versionOutcome(verdict, rec.ID, false, now), nil)
		res.Accepted++
		res.Ingested = append(res.Ingested, IngestedArtifact{ArtifactID: mr.ArtifactID, Version: mr.Version, Accepted: true})

		// §7.3.2 — artifact.deprecated fires only when a manifest update
		// "flipped deprecated: true", i.e. a prior non-deprecated version
		// of the same artifact_id existed before this ingest. A version
		// born deprecated on first publish is not a flip and emits only
		// artifact.published. The just-committed deprecated version is
		// excluded by the !Deprecated filter, so this reads the prior
		// state correctly.
		deprecatedFlip := mr.Deprecated && req.tenantHasNonDeprecatedVersion(ctx, st, mr.ArtifactID)

		// §7.6 change events. Fire after the manifest commits so
		// subscribers never see a published event for an ingest that
		// rolled back. artifact.published carries the canonical
		// metadata consumers need to look the artifact up.
		if req.PublishEvent != nil {
			scope := core.EventScope{TenantID: mr.TenantID, Layers: []string{mr.Layer}, Path: mr.ArtifactID}
			req.PublishEvent(ctx, scope, "artifact.published", map[string]any{
				"id":           mr.ArtifactID,
				"version":      mr.Version,
				"content_hash": mr.ContentHash,
				"layer":        mr.Layer,
				"tenant":       mr.TenantID,
			})
			if deprecatedFlip {
				req.PublishEvent(ctx, scope, "artifact.deprecated", map[string]any{
					"id":      mr.ArtifactID,
					"version": mr.Version,
					"layer":   mr.Layer,
				})
			}
		}

		// §8.1 audit log: same events fan into the operator-side
		// audit sink so SIEM pipelines see the publish. §8.2
		// manifest-declared redaction: when the manifest names
		// fields in audit_redact, the registry replaces those
		// values with [redacted] before emitting.
		if req.AuditEmit != nil {
			// §8.2 manifest-declared redaction: merge the author-named
			// sensitive frontmatter fields into each event's context so the
			// audit_redact directive has a concrete target, then redact.
			// Structural keys win on collision. The redacted map is what
			// AuditEmit receives, so a raw value never leaves this closure.
			redacted := ArtifactEventRedactor(mr)
			req.AuditEmit("artifact.published", mr.ArtifactID, redacted(map[string]string{
				"version":      mr.Version,
				"content_hash": mr.ContentHash,
				"layer":        mr.Layer,
			}))
			if deprecatedFlip {
				req.AuditEmit("artifact.deprecated", mr.ArtifactID, redacted(map[string]string{
					"version": mr.Version,
					"layer":   mr.Layer,
				}))
			}
			if mr.Signature != "" {
				req.AuditEmit("artifact.signed", mr.ArtifactID, redacted(map[string]string{
					"version":      mr.Version,
					"content_hash": mr.ContentHash,
				}))
			}
		}

		// Populate cross-type dependency edges for §4.7.3. Each edge names
		// the layer and is written under the cycle's claim, so an edge of a
		// cycle an unregister superseded is not recorded and an edge follows
		// its layer through unregister, restore, and purge.
		//
		// Spec: §7.3.1 (Removed artifacts), §8.4
		err = putEdges(ctx, st, req, edgesFor(rec.Artifact, rec.ID, serverIDs))
		if errors.Is(err, store.ErrIngestSuperseded) {
			res.Removed, res.Superseded = []string{}, true
			return res, nil
		}
		if err != nil {
			return nil, err
		}

		// §4.7 embedding generation. Atomic per row in the vector
		// store: search returns the prior embedding until this
		// upsert lands. A failed embedding does not reject the
		// artifact; it ingests BM25-only and `podium admin reembed`
		// can retry. Skipped under the §4.7.2 outbox path: the manifest
		// commit already enqueued the embedding and the drain worker
		// writes it to the external backend asynchronously.
		if req.Embedder != nil && req.VectorPut != nil && !req.UseVectorOutbox {
			if err := embedAndStore(ctx, req, mr); err != nil {
				res.EmbeddingFailures = append(res.EmbeddingFailures, EmbeddingFailure{
					ArtifactID:   mr.ArtifactID,
					Version:      mr.Version,
					Reason:       err.Error(),
					PublicReason: ReasonEmbedFailed,
				})
			}
		}
	}

	// Spec: §7.3.1 — overlap is computed after the cycle's writes, so a peer
	// this cycle stored on a collocated backend is found, and it reports among
	// the non-blocking advisories.
	if req.SemanticOverlap != nil {
		res.Advisories = append(res.Advisories, req.SemanticOverlap(ctx, req.TenantID, req.LayerID, acceptedArtifacts(res.Ingested))...)
	}

	// Spec: §7.3.1 (Removed artifacts) — the cycle read the whole snapshot,
	// so an artifact this layer serves that it did not find is soft-deleted.
	// With an ingest claim, the store checks in the tombstoning transaction
	// that no later cycle of the layer claimed it, because that cycle's
	// snapshot can be the newer one, and a superseded cycle removes nothing.
	plan.clearRest(rowsByID)
	superseded, err := plan.write(ctx, st, req.IngestClaim)
	if err != nil {
		return nil, err
	}
	if superseded {
		res.Removed, res.Superseded = []string{}, true
		return res, nil
	}
	res.Removed = removedArtifacts(rowsByID, req.LayerID, inSnapshot, verdict.withholdsRemoval)
	if len(res.Removed) > 0 || req.IngestClaim != "" {
		err := st.SoftDeleteArtifacts(ctx, req.TenantID, req.LayerID, res.Removed, now, req.IngestClaim)
		switch {
		case errors.Is(err, store.ErrIngestSuperseded):
			res.Removed = []string{}
			res.Superseded = true
		case err != nil:
			return nil, fmt.Errorf("ingest: soft-delete removed artifacts: %w", err)
		}
	}
	// Spec: §7.3.1 (Removed artifacts) — a DOMAIN.md the snapshot no longer
	// contains is removed with the artifacts, under the same claim.
	if !res.Superseded {
		superseded, err := removeDomains(ctx, st, req, removedDomains, now)
		if err != nil {
			return nil, err
		}
		res.Superseded = superseded
	}
	// Spec: §4.7.11 (Visibility of a path-bootstrapped layer) — a cycle that
	// passed the layer step applies the visibility of its signed snapshot
	// after its removals, so a signed state that removes an artifact and
	// widens the file widens the layer only after the removal.
	if !res.Superseded {
		superseded, err := att.applySignedVisibility(ctx, st, verdict)
		if err != nil {
			return nil, err
		}
		res.Superseded = superseded
	}

	if len(res.LintFailures) > 0 && res.Accepted == 0 && res.Idempotent == 0 && len(res.Conflicts) == 0 {
		return res, lintFailedError(res.LintFailures)
	}
	return res, nil
}

// removedArtifacts returns, sorted, the identifiers of the artifacts layerID
// serves, a live row of which it contributed, whose package the snapshot no
// longer contains. rowsByID is the listing the cycle read before its writes;
// an artifact the cycle stored is in the snapshot, so the listing's age
// changes nothing. A retired row is served by no read path, so the layer does
// not serve its artifact, and the retired-row rule keeps the row stored. An
// artifact with a live row that held reports is kept, which is how a failed
// layer step keeps the versions of a type trust_require_types lists.
//
// Spec: §7.3.1 (Removed artifacts), §4.1, §4.6, §4.7.11 (Layer step)
func removedArtifacts(rowsByID map[string][]store.ManifestRecord, layerID string, inSnapshot map[string]bool, held func(store.ManifestRecord) bool) []string {
	out := []string{}
	for id, rows := range rowsByID {
		if inSnapshot[id] {
			continue
		}
		live, keep := false, false
		for _, row := range rows {
			if row.Layer == layerID && row.DeletedAt == nil && !retired(row) {
				live = true
				keep = keep || held(row)
			}
		}
		if live && !keep {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// acceptedArtifacts returns the pairs the cycle newly stored, leaving out the
// idempotent no-ops.
func acceptedArtifacts(ingested []IngestedArtifact) []IngestedArtifact {
	var out []IngestedArtifact
	for _, a := range ingested {
		if a.Accepted {
			out = append(out, a)
		}
	}
	return out
}

// placement is the outcome of placing one record in the store. At most one
// field is set; none set means the record was newly stored.
type placement struct {
	idempotent bool
	conflict   *ConflictReport
	rejected   *RejectedArtifact
}

// manifestPlacer stores one record after the per-record checks have passed.
// mr is the record being placed; its Version is rewritten for a record whose
// version the registry assigns. prepared records that signing and the
// resource upload ran, because neither depends on the version and each runs
// at most once per record.
type manifestPlacer struct {
	st       store.Store
	req      Request
	rec      filesystem.ArtifactRecord
	mr       *store.ManifestRecord
	prepared bool
	// exempt holds the user-defined layers of the tenant when the cycle is an
	// admin-defined layer's, and nil otherwise. Their rows are left out of
	// the placement, which commits through the §4.6 takeover, and taken
	// records the rows the takeover deleted.
	exempt map[string]bool
	taken  []store.TakenRow
	// take is set for the placement of an admin-defined layer whose layer
	// record is stored, or of any layer while the tenant holds a
	// user-defined layer, and the placement then commits through the §4.6
	// takeover. A layer with no stored record in a tenant with no
	// user-defined layer, which only a test ingests, puts as before.
	take bool
}

// placementRows returns the rows of the placed artifact that the placement
// reads: every row in rows, less the rows of exempt layers, which the
// takeover deletes in the transaction that stores the version.
func (p *manifestPlacer) placementRows(rows []store.ManifestRecord) []store.ManifestRecord {
	if len(p.exempt) == 0 {
		return rows
	}
	out := make([]store.ManifestRecord, 0, len(rows))
	for _, r := range rows {
		if !p.exempt[r.Layer] {
			out = append(out, r)
		}
	}
	return out
}

// takes reports whether the placement commits through the §4.6 takeover,
// which every placement of a stored admin-defined layer does, so a row of a
// user-defined layer stored after the cycle read the layer classes, even in a
// tenant that had none, is taken in the commit's transaction.
func (p *manifestPlacer) takes() bool { return p.take }

// userDefinedHolder reports whether holder, a layer whose row holds the
// placed version, is user-defined, reading the layer classes again when the
// cycle's read predates holder's registration. A placement that does not take
// has no such holder.
//
// Spec: §4.6 (Collisions), §7.3.1 (A version another layer holds)
func (p *manifestPlacer) userDefinedHolder(ctx context.Context, holder string) (bool, error) {
	if !p.takes() || holder == p.req.LayerID {
		return false, nil
	}
	if p.exempt[holder] {
		return true, nil
	}
	classes, _, err := layerClasses(ctx, p.st, p.req.TenantID)
	if err != nil {
		return false, err
	}
	for l := range classes {
		p.exempt[l] = true
	}
	return classes[holder], nil
}

// takeUnchanged takes the ID for a version the cycle found unchanged, when
// the listing shows rows of exempt layers: no version is stored, so the
// takeover transaction only deletes.
//
// Spec: §4.6 (Collisions)
func (p *manifestPlacer) takeUnchanged(ctx context.Context, rowsByID map[string][]store.ManifestRecord) error {
	if !p.takes() || len(p.placementRows(rowsByID[p.mr.ArtifactID])) == len(rowsByID[p.mr.ArtifactID]) {
		return nil
	}
	taken, err := p.st.TakeArtifact(ctx, p.req.TenantID, p.mr.ArtifactID, nil, nil, p.claim())
	if err != nil {
		return fmt.Errorf("ingest: take %s from user-defined layers: %w", p.mr.ArtifactID, err)
	}
	p.taken = taken
	return nil
}

// place runs the pre-check and the commit for the record. A record with an
// authored version takes one attempt. A record whose version the registry
// assigns takes up to autoVersionAttempts: each attempt derives the version
// from rowsByID, and a different-hash row at that version, found by the
// pre-check or by the commit, re-reads the listing into rowsByID before the
// next attempt. A duplicate that only the re-read listing reveals is
// therefore rejected rather than committed. The last attempt's conflict is
// the reported one.
//
// Spec: §7.3.1, §4.7.6
func (p *manifestPlacer) place(ctx context.Context, rowsByID map[string][]store.ManifestRecord) (placement, error) {
	attempts := 1
	if p.rec.VersionAssigned {
		attempts = autoVersionAttempts
	}
	for attempt := 1; ; attempt++ {
		if p.rec.VersionAssigned {
			v, duplicate := assignVersion(p.placementRows(rowsByID[p.mr.ArtifactID]), p.req.LayerID, p.mr.ContentHash)
			if duplicate {
				return placement{rejected: autoVersionDuplicateRejection(p.req.TenantID, p.req.LayerID, p.mr.ArtifactID)}, nil
			}
			p.mr.Version = v
		}
		out, taken, err := p.attempt(ctx, p.placementRows(rowsByID[p.mr.ArtifactID]))
		if err != nil || !taken || attempt == attempts {
			return out, err
		}
		reread, err := listManifestRows(ctx, p.st, p.req.TenantID)
		if err != nil {
			return placement{}, err
		}
		rowsByID[p.mr.ArtifactID] = reread[p.mr.ArtifactID]
	}
}

// attempt places the record at its current version. taken reports that a
// row holds that version which the record cannot be placed over, found by
// the pre-check or by the commit, in which case out carries the conflict or,
// for a row of another layer, the collision. rows are the stored rows of the
// artifact, soft-deleted ones included, which name the holder of a version
// the commit refuses.
func (p *manifestPlacer) attempt(ctx context.Context, rows []store.ManifestRecord) (out placement, taken bool, err error) {
	mr := p.mr
	existing, err := p.liveVersion(ctx, rows)
	if err == nil {
		// Spec: §4.6 (Collisions) — a user-defined layer's row at the version
		// is taken by the commit below, so the version counts as free.
		user, uerr := p.userDefinedHolder(ctx, existing.Layer)
		switch {
		case uerr != nil:
			return placement{}, false, uerr
		case user:
			err = store.ErrNotFound
		}
	}
	switch {
	case err == nil:
		// Spec: §7.3.1 (A version another layer holds), §4.7.11 (Link
		// ownership) — a row another layer contributes, with the same bytes or
		// others, is not this layer's version: counting it unchanged would report
		// that layer's row as ingested here and give it this layer's links.
		if existing.Layer != p.req.LayerID {
			return p.heldByOtherLayer(existing.Layer), true, nil
		}
		if existing.ContentHash == mr.ContentHash {
			p.fillPackageDigest(ctx, existing)
			return placement{idempotent: true}, false, nil
		}
		return placement{conflict: &ConflictReport{
			ArtifactID: mr.ArtifactID,
			Version:    mr.Version,
			OldHash:    existing.ContentHash,
			NewHash:    mr.ContentHash,
		}}, true, nil
	case errors.Is(err, store.ErrNotFound):
		// Insert below.
	default:
		return placement{}, false, err
	}
	if !p.prepared {
		rej, err := p.prepare(ctx)
		if err != nil || rej != nil {
			return placement{rejected: rej}, false, err
		}
		p.prepared = true
	}
	for round := 1; ; round++ {
		err := p.commit(ctx)
		if err == nil {
			return placement{}, false, nil
		}
		if !errors.Is(err, store.ErrImmutableViolation) {
			return placement{}, false, err
		}
		if !errors.Is(err, store.ErrVersionHeldByOtherLayer) {
			return p.commitConflict(ctx, rows), true, nil
		}
		// Spec: §7.3.1 (A version another layer holds), §4.6 — a user-defined
		// layer's row that committed after the takeover's last round is taken
		// in another round rather than answered as a collision.
		raced, rerr := p.racedByUserRow(ctx)
		if rerr != nil {
			return placement{}, false, rerr
		}
		if !raced || round == commitRounds {
			return p.concurrentConflict(), true, nil
		}
	}
}

// liveVersion returns the live row that holds the record's version, in the
// ingesting layer or in another layer whose row of the ID rows lists. The
// transitional unique index of the per-layer keys keeps one artifact version
// in one layer, so at most one such row exists. A row another layer's cycle
// stored after rows were read is not found here, and the commit's put
// refuses it with store.ErrVersionHeldByOtherLayer.
//
// Spec: §7.3.1 (A version another layer holds), §13.4 (Key migrations)
func (p *manifestPlacer) liveVersion(ctx context.Context, rows []store.ManifestRecord) (store.ManifestRecord, error) {
	layers := []string{p.req.LayerID}
	for _, r := range rows {
		if r.Version == p.mr.Version && r.Layer != p.req.LayerID {
			layers = append(layers, r.Layer)
		}
	}
	live, err := p.st.ListManifestsInLayers(ctx, p.req.TenantID, layers, p.mr.ArtifactID)
	if err != nil {
		return store.ManifestRecord{}, err
	}
	for _, r := range live {
		if r.Version == p.mr.Version {
			return r, nil
		}
	}
	return store.ManifestRecord{}, store.ErrNotFound
}

// concurrentConflict answers a record whose put the transitional unique index
// refused because a row of another layer took the version after the cycle
// read the rows: a version another ingest took between this cycle's read and
// its write, which the caller retries. The report carries no hash and no
// removal state of the holding row.
//
// Spec: §7.3.1 (A version another layer holds), §13.4 (Key migrations)
func (p *manifestPlacer) concurrentConflict() placement {
	mr := p.mr
	return placement{conflict: &ConflictReport{ArtifactID: mr.ArtifactID, Version: mr.Version, NewHash: mr.ContentHash, Concurrent: true}}
}

// commitRounds bounds the commits of one attempt that a racing user-defined
// row refuses. Each further round runs the takeover again, which takes the
// row; the bound guards against a livelock and is not a deployment setting.
const commitRounds = 3

// racedByUserRow reports whether the live row of another layer that refused
// the commit belongs to a user-defined layer, reading the tenant's rows again
// to find a holder the cycle's rows do not list and the layer classes again
// for a holder the cycle does not know.
func (p *manifestPlacer) racedByUserRow(ctx context.Context) (bool, error) {
	if !p.takes() {
		return false, nil
	}
	reread, err := listManifestRows(ctx, p.st, p.req.TenantID)
	if err != nil {
		return false, err
	}
	existing, err := p.liveVersion(ctx, reread[p.mr.ArtifactID])
	if errors.Is(err, store.ErrNotFound) || (err == nil && existing.Layer == p.req.LayerID) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return p.userDefinedHolder(ctx, existing.Layer)
}

// commit stores the placed record. A placement that takes commits through
// the §4.6 takeover, which deletes the user-defined layers' rows of the ID
// and stores the record in one transaction, so a refused record leaves those
// rows and a row a racing user-defined cycle committed is taken as well.
//
// Spec: §4.6 (Collisions)
func (p *manifestPlacer) commit(ctx context.Context) error {
	if !p.takes() {
		return commitManifest(ctx, p.st, p.req, *p.mr)
	}
	taken, err := p.st.TakeArtifact(ctx, p.req.TenantID, p.mr.ArtifactID, p.mr, outboxEntry(p.st, p.req, *p.mr), p.claim())
	if err != nil {
		return err
	}
	p.taken = taken
	return nil
}

// claim is the cycle's claim on its layer, which the §4.6 takeover checks in
// its transaction as every version write of the cycle does.
//
// Spec: §7.3.1 (Removed artifacts), §4.6 (Collisions)
func (p *manifestPlacer) claim() store.LayerClaim {
	return store.LayerClaim{Layer: p.req.LayerID, Claim: p.req.IngestClaim}
}

// fillPackageDigest stores the record's package digest on an unchanged
// stored row that holds none, which is a row a process on an earlier release
// stored after the §13.4 fill completed. The row and the record hold one
// content hash, so the digest the walk computed is the row's digest. The
// write is conditional on that hash and changes no other column. A failure
// is logged and leaves the version served without the member, because the
// cycle's placement of the version does not depend on it.
//
// Spec: §13.4 — an ingest that finds such a version unchanged stores its
// package digest.
func (p *manifestPlacer) fillPackageDigest(ctx context.Context, existing store.ManifestRecord) {
	if existing.PackageDigest != "" || p.mr.PackageDigest == "" {
		return
	}
	err := p.st.SetPackageDigest(ctx, p.req.TenantID, existing.Layer, existing.ArtifactID, existing.Version, existing.ContentHash, p.mr.PackageDigest)
	if err != nil {
		log.Printf("ingest: tenant=%s layer=%s artifact=%s@%s: store the package digest: %v",
			p.req.TenantID, p.req.LayerID, existing.ArtifactID, existing.Version, err)
	}
}

// commitConflict describes a version of the ingesting layer that the commit
// refused although the pre-check found no served row at it. Either a
// concurrent cycle of the layer stored a row there in between, which a second
// read finds, or a soft-deleted row holds it: a removed version, which a
// different content hash cannot restore. A row of another layer refuses the
// commit with store.ErrVersionHeldByOtherLayer, which concurrentConflict
// answers, so its hash and its removal state reach only the layer that holds
// it.
//
// Spec: §7.3.1 (Removed artifacts, A version another layer holds)
func (p *manifestPlacer) commitConflict(ctx context.Context, rows []store.ManifestRecord) placement {
	mr := p.mr
	out := &ConflictReport{ArtifactID: mr.ArtifactID, Version: mr.Version, NewHash: mr.ContentHash}
	if existing, err := p.st.GetManifest(ctx, p.req.TenantID, p.req.LayerID, mr.ArtifactID, mr.Version); err == nil {
		out.OldHash = existing.ContentHash
		return placement{conflict: out}
	}
	// The collision step already refused an authored version that a row of
	// another layer in rows holds, and a registry-assigned version lies above
	// every row in rows, so only the layer's own removed row can hold the
	// version here. Matching only that layer's rows keeps another layer's
	// hash out of the report in any case.
	for _, row := range rows {
		if row.Version == mr.Version && row.DeletedAt != nil && row.Layer == p.req.LayerID {
			out.OldHash, out.Removed = row.ContentHash, true
			break
		}
	}
	return placement{conflict: out}
}

// heldByOtherLayer answers a record whose version a row of holder, another
// layer, holds. An authored version is rejected with the §4.6 collision
// rejection, which reads the same whether the holding row is served,
// soft-deleted, or retired, and whether or not the ingesting layer's owner
// can see holder. A registry-assigned version is a version another ingest
// took between this cycle's read and its write, so it stays a conflict that
// the caller retries, and the report carries no hash and no removal state of
// the holding row.
//
// Spec: §4.6 (Collisions), §7.3.1 (A version another layer holds)
func (p *manifestPlacer) heldByOtherLayer(holder string) placement {
	mr := p.mr
	// Spec: §7.3.1 (A version another layer holds) — an admin-defined layer's
	// cycle never answers a user-defined row with a collision; a row that
	// outlasted the takeover rounds is a hash-free conflict, and the next
	// cycle takes it.
	if p.rec.VersionAssigned || (p.takes() && p.exempt[holder]) {
		return placement{conflict: &ConflictReport{ArtifactID: mr.ArtifactID, Version: mr.Version, NewHash: mr.ContentHash, Concurrent: true}}
	}
	rej := collisionRejection(p.req.TenantID, p.req.LayerID, mr.ArtifactID, holder)
	return placement{rejected: &rej}
}

// prepare runs the insert-path steps that precede the commit: §4.7.9 signing
// and the §7.2 resource upload. It returns a rejection when one of them
// refuses the record. The caller runs it on the
// first attempt whose pre-check finds no row, so a record the pre-check
// classifies as unchanged is never judged, and a re-derived version does not
// repeat it: none of its inputs is the version.
func (p *manifestPlacer) prepare(ctx context.Context) (*RejectedArtifact, error) {
	mr := p.mr
	// §4.7.9 signing: when a Signer is configured, attach the
	// signature envelope before PutManifest commits so callers
	// see signed bytes from the moment ingest accepts them. A
	// signing failure rejects the artifact — unsigned bytes
	// must not sneak in when a signer is configured.
	if p.req.Signer != nil {
		env, err := p.req.Signer(ctx, mr.ContentHash)
		if err != nil {
			return &RejectedArtifact{
				ArtifactID:   mr.ArtifactID,
				Reason:       fmt.Sprintf("sign: %v", err),
				PublicReason: ReasonSignFailed,
				Code:         "ingest.sign_failed",
			}, nil
		}
		mr.Signature = env
	}

	// §7.2 data plane: persist bundled resources before the manifest
	// commits so a served artifact's resources are retrievable the
	// moment ingest accepts it. Large resources upload to object
	// storage and drop their inline bytes; small ones stay inline.
	if err := persistResources(ctx, p.req.ResourcePut, mr.Resources); err != nil {
		return &RejectedArtifact{
			ArtifactID:   mr.ArtifactID,
			Reason:       fmt.Sprintf("persist resources: %v", err),
			PublicReason: ReasonResourcesNotStored,
			Code:         "ingest.resource_store_failed",
		}, nil
	}
	return nil, nil
}

// commitManifest persists the manifest. Under the §4.7 outbox path
// (req.UseVectorOutbox set and the store implementing store.VectorOutbox) it
// commits the manifest and a vector_pending row atomically, so an external
// backend is reconciled asynchronously without ingest blocking on it. With no
// embedding text, or a store that does not implement the outbox, or the inline
// path, it falls back to a plain put. Either write applies only while the
// layer holds the cycle's claim, so a cycle that a later claim or an
// unregister superseded stores nothing more and gets store.ErrIngestSuperseded.
//
// Spec: §7.3.1 (Removed artifacts)
func commitManifest(ctx context.Context, st store.Store, req Request, mr store.ManifestRecord) error {
	if pending := outboxEntry(st, req, mr); pending != nil {
		return st.(store.VectorOutbox).PutManifestWithVectorPending(ctx, mr, *pending, req.IngestClaim)
	}
	return st.PutManifestClaimed(ctx, mr, req.IngestClaim)
}

// outboxEntry returns the §4.7 outbox row the commit of mr writes beside the
// manifest, and nil when the cycle embeds inline, the store keeps no outbox,
// or mr has no embedding text.
func outboxEntry(st store.Store, req Request, mr store.ManifestRecord) *store.VectorPending {
	if !req.UseVectorOutbox {
		return nil
	}
	if _, ok := st.(store.VectorOutbox); !ok {
		return nil
	}
	text := projection.Artifact(mr)
	if text == "" {
		return nil
	}
	now := time.Now().UTC()
	return &store.VectorPending{
		TenantID:    mr.TenantID,
		ArtifactID:  mr.ArtifactID,
		Version:     mr.Version,
		Text:        text,
		EnqueuedAt:  now,
		NextRetryAt: now,
	}
}

// putEdges records the §4.7.3 dependency edges of one artifact under the
// cycle's layer and claim; a cycle a later claim or an unregister superseded
// records none and gets store.ErrIngestSuperseded.
//
// Spec: §7.3.1 (Removed artifacts), §8.4
func putEdges(ctx context.Context, st store.Store, req Request, edges []store.DependencyEdge) error {
	for _, edge := range edges {
		edge.Layer = req.LayerID
		if err := st.PutDependency(ctx, req.TenantID, edge, req.IngestClaim); err != nil {
			return err
		}
	}
	return nil
}

// embedAndStore takes the §4.7 embedding text projection from the
// manifest, calls the configured embedder, and upserts the vector.
func embedAndStore(ctx context.Context, req Request, mr store.ManifestRecord) error {
	text := projection.Artifact(mr)
	if text == "" {
		return nil
	}
	vec, err := req.Embedder(ctx, text)
	if err != nil {
		return fmt.Errorf("embed: %w", err)
	}
	if err := req.VectorPut(ctx, mr.TenantID, mr.Layer, mr.ArtifactID, mr.Version, vec); err != nil {
		return fmt.Errorf("vector put: %w", err)
	}
	return nil
}

// embedDomain composes the §4.7 domain projection from a DOMAIN.md
// record and upserts its embedding into the domain index. A DOMAIN.md with
// malformed frontmatter (the linter reports it at ingest) or with no
// projectable text (e.g. an include-only DOMAIN.md), and one whose embedding
// or write fails, has its layer's row for the path deleted instead, so the
// path never ranks by text the file no longer holds.
//
// Spec: §4.7
func embedDomain(ctx context.Context, req Request, dr store.DomainRecord) error {
	text := ""
	if d, err := manifest.ParseDomain(dr.Raw); err == nil {
		text = domainpkg.EmbeddingProjection(d)
	}
	if text == "" {
		return deleteDomainVector(ctx, req, dr, nil)
	}
	vec, err := req.Embedder(ctx, text)
	if err != nil {
		return deleteDomainVector(ctx, req, dr, fmt.Errorf("embed: %w", err))
	}
	if err := req.DomainVectorPut(ctx, dr.TenantID, dr.Layer, dr.Path, vec); err != nil {
		return deleteDomainVector(ctx, req, dr, fmt.Errorf("vector put: %w", err))
	}
	return nil
}

// deleteStaleDomainVectors deletes, on a cycle that embeds no DOMAIN.md, each
// of the layer's DOMAIN.md embeddings marked as pending deletion: those this
// cycle marked and those an earlier cycle could not delete. It clears a mark
// once the deletion succeeds and reports the deletions that failed, whose
// marks stay for the next cycle and the retention sweep. An embedding a
// re-embed wrote for the record's earlier text, or for an earlier
// registration of the layer's ID, would otherwise rank the path.
//
// Spec: §4.7 (Domain embeddings), §8.4
func deleteStaleDomainVectors(ctx context.Context, st store.Store, req Request) []EmbeddingFailure {
	pending, err := st.ListDomainEmbeddingsPending(ctx, req.TenantID)
	if err != nil {
		return []EmbeddingFailure{{ArtifactID: req.LayerID, Reason: fmt.Sprintf("list pending DOMAIN.md embedding deletions: %v", err), PublicReason: ReasonDomainVectorsKept}}
	}
	var failed []EmbeddingFailure
	for _, k := range pending {
		if k.Layer != req.LayerID {
			continue
		}
		err := req.DomainVectorDelete(ctx, req.TenantID, k.Layer, k.Path)
		if err == nil {
			err = st.SetDomainEmbeddingPending(ctx, req.TenantID, k, false)
		}
		if err != nil {
			failed = append(failed, EmbeddingFailure{ArtifactID: k.Path, Reason: fmt.Sprintf("vector delete: %v", err), PublicReason: ReasonDomainVectorsKept})
		}
	}
	return failed
}

// deleteDomainVector deletes the layer's domain row for dr's path through
// DomainVectorPut with a nil vector and returns cause joined with any
// deletion error.
func deleteDomainVector(ctx context.Context, req Request, dr store.DomainRecord, cause error) error {
	if err := req.DomainVectorPut(ctx, dr.TenantID, dr.Layer, dr.Path, nil); err != nil {
		return errors.Join(cause, fmt.Errorf("vector delete: %w", err))
	}
	return cause
}

// walkLayer enumerates every artifact package in the snapshot by the §4.2
// discovery rule that the filesystem-source walk in pkg/registry/filesystem
// applies, through the shared filesystem.PackageManifests predicate.
//
// Spec: §4.2
func walkLayer(fsys fs.FS, layerID string) ([]filesystem.ArtifactRecord, error) {
	var out []filesystem.ArtifactRecord
	packages := map[string]bool{}
	walkErr := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			// spec: §6.10 — a directory of the snapshot that cannot be read is
			// the layer's source being unreachable, the same condition the git
			// provider reports when its fetch fails. Without the sentinel this
			// reaches the handler unclassified and is coded
			// registry.unavailable, which tells the reader the registry did not
			// answer when the registry answered and the source is the problem.
			return fmt.Errorf("%w: %v", source.ErrSourceUnreachable, err)
		}
		if !d.IsDir() {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") && p != "." {
			return fs.SkipDir
		}
		rec, found, err := loadPackage(fsys, packages, p, layerID)
		if err != nil || !found {
			return err
		}
		packages[p] = true
		out = append(out, rec)
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// walkDomains finds every DOMAIN.md in the snapshot and returns one
// store.DomainRecord per file, keyed by the canonical domain path
// (directory relative to the layer root). A root-level DOMAIN.md is
// skipped: §4.5.5 gives the registry root no DOMAIN.md. Parse failures
// are not surfaced here; the record stores the raw bytes, the registry
// re-parses them and reads a file that does not parse as unlisted (§4.5.1),
// and the cycle reports it with lint.domain_unparseable.
//
// A directory the walk cannot read, and a DOMAIN.md it cannot read, fail the
// walk, which the cycle runs before its first store write: a skipped file
// would read as removed from the source, and the cycle would remove its
// record although it did not read the whole snapshot.
//
// Spec: §7.3.1 (Removed artifacts)
func walkDomains(fsys fs.FS, tenantID, layerID string) ([]store.DomainRecord, error) {
	var out []store.DomainRecord
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			// spec: §6.10 — as for the package walk, an unreadable
			// directory is the layer's source being unreachable.
			return fmt.Errorf("%w: %v", source.ErrSourceUnreachable, err)
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") && p != "." {
				return fs.SkipDir
			}
			return nil
		}
		if d.Name() != "DOMAIN.md" {
			return nil
		}
		path := dirToCanonical(dirOf(p))
		if path == "" {
			return nil // root has no DOMAIN.md (§4.5.5)
		}
		data, rerr := fs.ReadFile(fsys, p)
		if rerr != nil {
			return rerr
		}
		out = append(out, store.DomainRecord{
			TenantID: tenantID,
			Layer:    layerID,
			Path:     path,
			Raw:      data,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// newlyUnlistedAdvisory implements the §12 mitigation "ingest-time lint
// flags newly-set unlisted: true for review". It returns a
// warning advisory when dr sets unlisted: true and the value is newly set:
// either the DOMAIN.md is new to this layer (no prior record), or the prior
// record did not set unlisted. A domain that was already unlisted before
// this ingest draws no advisory so a steady-state reingest stays quiet. A
// DOMAIN.md that fails to parse draws nothing here; the cycle reports it
// with lint.domain_unparseable (§4.5.1). prevRaw/seen come from the prior stored DOMAIN.md for the
// same (tenant, layer, path).
func newlyUnlistedAdvisory(dr store.DomainRecord, prevRaw string, seen bool) *lint.Diagnostic {
	cur, err := manifest.ParseDomain(dr.Raw)
	if err != nil || cur == nil || !cur.Unlisted {
		return nil
	}
	if seen {
		// Already unlisted in the prior ingest? Then it is not newly set.
		if prev, perr := manifest.ParseDomain([]byte(prevRaw)); perr == nil && prev != nil && prev.Unlisted {
			return nil
		}
	}
	return &lint.Diagnostic{
		ArtifactID: dr.Path,
		Code:       "lint.domain_newly_unlisted",
		Severity:   lint.SeverityWarning,
		Message: fmt.Sprintf(
			"DOMAIN.md %q sets unlisted: true, hiding the subtree from load_domain and search_domains enumeration; review whether this is intended",
			dr.Path),
	}
}

// invalidArtifactError carries a structural package failure, such as a
// canonical-ID violation, under ErrInvalidArtifact without spelling the
// sentinel into the message. The message is the operator-facing text, and it
// already names the manifest; repeating the code there would duplicate the
// envelope's own code field. A manifest that does not parse is refused per
// artifact instead (§4.1), so it never reaches this type.
type invalidArtifactError struct{ cause error }

func (e invalidArtifactError) Error() string   { return e.cause.Error() }
func (e invalidArtifactError) Unwrap() []error { return []error{ErrInvalidArtifact, e.cause} }

// invalidArtifact classifies a package the walk cannot hold as an artifact as
// a fault in the layer's content. spec: §7.3.1 — without the sentinel the
// failure reaches the server's unclassified default, which reports the
// registry as unavailable and advises a retry that reproduces the same
// failure until the source is corrected.
func invalidArtifact(cause error) error { return invalidArtifactError{cause: cause} }

// loadPackage applies the §4.2 discovery rule to the directory dir and loads
// the package it holds. found is false when dir is not a package. It reads
// every file of the package once, the root manifests included, and resolves
// and digests the package through filesystem.NewPackageRecord, the function
// the filesystem-source walk calls, so both walks give one package the same
// record and package digest. A manifest that does not parse, and a type:
// skill with no SKILL.md, yield an unparseable record that Ingest refuses on
// its own, so the other artifacts of the layer proceed (§4.1). A stat or
// read failure other than an absent manifest is returned, so a manifest the
// confined source refuses fails the layer's ingest (§7.3.1).
//
// Spec: §4.1, §4.2, §4.7.6, §7.3.1
func loadPackage(fsys fs.FS, packages map[string]bool, dir, layerID string) (rec filesystem.ArtifactRecord, found bool, err error) {
	artifact, skill, err := filesystem.PackageManifests(fsys, dir)
	if err != nil {
		return filesystem.ArtifactRecord{}, false, err
	}
	manifestPath := joinPath(dir, manifest.ArtifactFile)
	switch {
	case artifact:
	case skill && !filesystem.WithinPackage(packages, dir):
		manifestPath = joinPath(dir, manifest.SkillFile)
	default:
		return filesystem.ArtifactRecord{}, false, nil
	}
	id, err := packageID(manifestPath)
	if err != nil {
		return filesystem.ArtifactRecord{}, false, err
	}
	files, err := packageFiles(fsys, dir)
	if err != nil {
		return filesystem.ArtifactRecord{}, false, err
	}
	return filesystem.NewPackageRecord(id, filesystem.Layer{ID: layerID}, artifact, skill, files), true, nil
}

// packageID returns the canonical ID of the package whose manifest is at
// manifestPath. spec: §4.2 — it enforces the canonical-ID invariants the
// filesystem-source registry enforces, so both walk paths reject a root-level
// manifest (empty ID) and any segment containing "@" identically. The error is
// a content fault, so it carries ErrInvalidArtifact and the reingest endpoint
// answers ingest.lint_failed rather than a retryable registry.unavailable.
func packageID(manifestPath string) (string, error) {
	id := dirToCanonical(dirOf(manifestPath))
	if err := filesystem.ValidateCanonicalID(id); err != nil {
		return "", fmt.Errorf("%s: %w", manifestPath, invalidArtifact(err))
	}
	return id, nil
}

// packageFiles walks the package directory dir and returns every file in it
// keyed by slash path relative to dir: the root manifests and the §4.4
// bundled resources, without the files of a nested package and without
// version-control data. filesystem.NewPackageRecord separates the manifests
// from the resources.
//
// Spec: §4.4, §4.7.6
func packageFiles(fsys fs.FS, dir string) (map[string][]byte, error) {
	files := map[string][]byte{}
	err := fs.WalkDir(fsys, dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			// spec: §6.10 — an unreadable directory under the artifact package
			// is the same source-unreachable condition walkLayer reports.
			return fmt.Errorf("%w: %v", source.ErrSourceUnreachable, err)
		}
		// Spec: §4.4 — a directory or file named exactly .git is
		// version-control data, left out of the set and never read.
		if p != dir && filesystem.SkipVersionControl(d.Name()) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			// spec: §4.2/§4.4 — stop at a nested artifact-package boundary so
			// a child artifact's files are not captured as the parent's
			// bundled resources. Only a nested ARTIFACT.md is a boundary; a
			// subdirectory holding SKILL.md alone stays a bundled resource,
			// and so does a directory below a dot-prefixed one, which
			// discovery never visits, so no other package owns its files.
			if p == dir || !filesystem.Discoverable(p) {
				return nil
			}
			artifact, _, err := filesystem.PackageManifests(fsys, p)
			if err != nil {
				return err
			}
			if artifact {
				return fs.SkipDir
			}
			return nil
		}
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		files[strings.TrimPrefix(p, dir+"/")] = data
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

// LayerContent walks the snapshot fsys with the registry ingest walk and
// returns the input of its §4.7.6 layer digest. Every package discovery finds
// is listed, before the §4.1 and §4.6 refusals that Ingest applies, and
// filesystem.LayerContent gives the same input for the same directory.
//
// Spec: §4.7.6
func LayerContent(fsys fs.FS) (attest.Layer, error) {
	records, err := LayerRecords(fsys)
	if err != nil {
		return attest.Layer{}, err
	}
	return filesystem.LayerDigestInput(records, fsys)
}

// LayerRecords walks the snapshot fsys with the registry ingest walk and
// returns every package discovery finds, before the §4.1 and §4.6 refusals
// that Ingest applies. `podium attest --commit` reads a commit's tree through
// it, so the packages it lists are the ones ingest lists for that commit.
//
// Spec: §4.2, §4.7.6, §7.3.5
func LayerRecords(fsys fs.FS) ([]filesystem.ArtifactRecord, error) {
	return walkLayer(fsys, "")
}

// manifestRecordFor canonicalizes one ArtifactRecord into a ManifestRecord
// suitable for the store, computing the content hash per §4.7.6.
func manifestRecordFor(rec filesystem.ArtifactRecord, tenantID, layerID string, ingestedAt time.Time) (store.ManifestRecord, error) {
	hash := contentHashOf(rec)
	body := rec.Artifact.Body
	name := rec.Artifact.Name
	description := rec.Artifact.Description
	if rec.Artifact.Type == manifest.TypeSkill && rec.Skill != nil {
		body = rec.Skill.Body
		// spec: §4.3.4 — a skill's name and description live in SKILL.md;
		// ARTIFACT.md omits them ("Podium reads from SKILL.md"). Index the
		// SKILL.md name and description so the skill is searchable without
		// duplicating the fields into ARTIFACT.md. The §4.7 embedding
		// projection leads with `name`, so it must be populated here.
		if rec.Skill.Name != "" {
			name = rec.Skill.Name
		}
		if rec.Skill.Description != "" {
			description = rec.Skill.Description
		}
	}
	return store.ManifestRecord{
		TenantID:         tenantID,
		ArtifactID:       rec.ID,
		Version:          rec.Artifact.Version,
		ContentHash:      "sha256:" + hash,
		Type:             string(rec.Artifact.Type),
		Name:             name,
		Description:      description,
		WhenToUse:        append([]string(nil), rec.Artifact.WhenToUse...),
		Tags:             rec.Artifact.Tags,
		Sensitivity:      string(rec.Artifact.Sensitivity),
		SearchVisibility: string(rec.Artifact.SearchVisibility),
		Layer:            layerID,
		Deprecated:       rec.Artifact.Deprecated,
		ReplacedBy:       rec.Artifact.ReplacedBy,
		AuditRedact:      append([]string(nil), rec.Artifact.AuditRedact...),
		IngestedAt:       ingestedAt,
		Frontmatter:      rec.ArtifactBytes,
		Body:             []byte(body),
		// spec: §11 / §2.2 — preserve the verbatim SKILL.md so server-source
		// delivery reproduces the authored skill file byte-for-byte. The walk
		// captured the raw bytes in rec.SkillBytes; empty for non-skills.
		SkillRaw:  append([]byte(nil), rec.SkillBytes...),
		Resources: resourceRefsFor(rec),
		// Spec: §4.7.6, §13.4 — the package digest the walk computed from
		// the files it read, which the stored manifest, SKILL.md, and
		// resource refs reproduce, so the §13.4 fill computes the same value
		// from this row.
		PackageDigest: rec.PackageDigest,
	}, nil
}

// resourceRefsFor builds the §4.4 bundled-resource refs for a record in
// sorted-path order. Each ref carries the per-resource content hash,
// size, guessed content type, and (initially) the bytes inline. The
// ingest loop later uploads the bytes to the object store and drops the
// inline copy for resources above the §4.2 cutoff (see persistResources).
func resourceRefsFor(rec filesystem.ArtifactRecord) []store.ResourceRef {
	if len(rec.Resources) == 0 {
		return nil
	}
	paths := make([]string, 0, len(rec.Resources))
	for p := range rec.Resources {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	refs := make([]store.ResourceRef, 0, len(paths))
	for _, p := range paths {
		body := rec.Resources[p]
		h := sha256.Sum256(body)
		refs = append(refs, store.ResourceRef{
			Path:        p,
			ContentHash: "sha256:" + hex.EncodeToString(h[:]),
			Size:        int64(len(body)),
			ContentType: objectstore.GuessContentType(p),
			Inline:      body,
		})
	}
	return refs
}

// persistResources realizes the §7.2 data-plane split for one record's
// bundled resources before the manifest commits. With an object store
// configured (put non-nil), every resource uploads keyed by its content
// hash (§4.4 deduplicates identical bytes), and resources above the
// §4.2 inline cutoff drop their inline copy so the control plane never
// carries large bytes. Without an object store, every resource keeps its
// bytes inline regardless of size (the standalone-without-storage mode).
func persistResources(ctx context.Context, put ResourcePutFunc, refs []store.ResourceRef) error {
	if put == nil {
		return nil
	}
	for i := range refs {
		ref := &refs[i]
		key := strings.TrimPrefix(ref.ContentHash, "sha256:")
		if err := put(ctx, key, ref.Inline, ref.ContentType); err != nil {
			return fmt.Errorf("%s: %w", ref.Path, err)
		}
		if ref.Size > objectstore.InlineCutoff {
			ref.Inline = nil
		}
	}
	return nil
}

// contentHashOf computes the canonical content hash for an artifact:
// SHA-256 over the authored ARTIFACT.md bytes, the optional SKILL.md bytes,
// and every bundled resource in sorted-path order. At ingest AuthoredBytes
// and ArtifactBytes hold the same bytes; the field names the digest's input
// so every composer reads one field. Spec §4.7.6.
func contentHashOf(rec filesystem.ArtifactRecord) string {
	return version.CanonicalContentHash(rec.AuthoredBytes, rec.SkillBytes, rec.Resources)
}

// edgesFor extracts cross-type dependency edges from the artifact
// frontmatter (§4.7.3): delegates_to and mcpServers references.
// serverIDs maps a canonical server_identifier to the mcp-server-type
// artifact ID that declares it; an mcpServers entry produces an edge
// only when its derived server identifier resolves to such an artifact.
func edgesFor(a *manifest.Artifact, id string, serverIDs map[string]string) []store.DependencyEdge {
	var out []store.DependencyEdge
	for _, target := range a.DelegatesTo {
		out = append(out, store.DependencyEdge{
			From: id, To: version.StripPin(target), Kind: "delegates_to",
		})
	}
	// spec: §4.7.3 — an mcpServers reference resolves to an
	// mcp-server-type artifact via server_identifier. The consumer-side
	// entry carries only name/transport/command/args, so derive the
	// canonical identifier from it and match it against the ingested
	// mcp-server artifacts. Emit no edge when nothing resolves: keying
	// on the local consumer-side name would point the index at a
	// non-existent artifact.
	for _, srv := range a.MCPServers {
		sid := serverIdentifierFor(srv)
		if sid == "" {
			continue
		}
		target, ok := serverIDs[sid]
		if !ok {
			continue
		}
		out = append(out, store.DependencyEdge{
			From: id, To: target, Kind: "mcpServers",
		})
	}
	return out
}

// serverIdentifierFor derives the canonical server_identifier (§4.3,
// §4.7.3) from a consumer-side mcpServers entry. The spec example
// `server_identifier: npx:@company/finance-warehouse-mcp` corresponds
// to `command: npx` with `args: ["-y", "@company/finance-warehouse-mcp"]`,
// so the identifier is `<command>:<first non-flag arg>`. A flag arg
// begins with "-". When the entry has no command, the identifier
// cannot be derived and the empty string is returned.
func serverIdentifierFor(srv manifest.MCPServerRef) string {
	if srv.Command == "" {
		return srv.Transport
	}
	for _, arg := range srv.Args {
		if strings.HasPrefix(arg, "-") {
			continue
		}
		return srv.Command + ":" + arg
	}
	return srv.Command
}

// serverIdentifierIndex maps each mcp-server-type artifact's
// server_identifier to its canonical artifact ID, for §4.7.3
// mcpServers edge resolution. Records that are not mcp-server type or
// that lack a server_identifier are skipped.
func serverIdentifierIndex(records []filesystem.ArtifactRecord) map[string]string {
	out := map[string]string{}
	for _, rec := range records {
		if rec.Artifact == nil {
			continue
		}
		if rec.Artifact.Type != manifest.TypeMCPServer {
			continue
		}
		if rec.Artifact.ServerIdentifier == "" {
			continue
		}
		out[rec.Artifact.ServerIdentifier] = rec.ID
	}
	return out
}

// recordBytes is the size of a manifest record's persisted bytes.
// Used by the §4.7.8 quota check.
func recordBytes(rec store.ManifestRecord) int64 {
	return int64(len(rec.Frontmatter)) + int64(len(rec.Body))
}

// collisionRejection builds the §4.6 cross-layer collision rejection for id.
// The reason names the artifact and the remedy and never the contributing
// layer: the reingest response reaches a non-admin layer owner, and the layer
// that already contributes id is a §4.7.2 configuration fact about a part of
// the tenant that caller may not be able to read. The layer is logged
// server-side so an operator can still trace the collision.
//
// Spec: §4.6, §4.7.2
func collisionRejection(tenantID, layerID, id, existingLayer string) RejectedArtifact {
	log.Printf("ingest: tenant %s layer %s: cross-layer collision on %q with layer %q", tenantID, layerID, id, existingLayer)
	return RejectedArtifact{
		ArtifactID: id,
		Reason:     layer.Collision{ArtifactID: id}.Reason(),
		Code:       layer.CollisionCode,
	}
}

// refuseInvalidArtifacts partitions the walked records under the §4.1
// unparseable-manifest rule, the §4.6 no-inheritance rule, the §4.1
// removed-type rule, the §4.1 MCP server name rule, and the §4.2
// control-character rule, in that order. Each
// record that filesystem.ArtifactRecord.Refusal refuses becomes an
// ingest.invalid_artifact rejection whose details carry the refusing rule's
// constraint, and the rest are returned in walk order. filesystem.Walk calls
// the same classifier, so both deployment modes refuse the same artifacts
// with the same details.
//
// Spec: §4.1, §4.6, §7.3.1
func refuseInvalidArtifacts(records []filesystem.ArtifactRecord) ([]filesystem.ArtifactRecord, []RejectedArtifact) {
	var refused []RejectedArtifact
	kept := records[:0:0]
	for i := range records {
		rec := records[i]
		constraint, reason, ok := rec.Refusal()
		if !ok {
			kept = append(kept, rec)
			continue
		}
		refused = append(refused, RejectedArtifact{
			ArtifactID: rec.ID,
			Reason:     reason,
			Code:       layer.InvalidArtifactCode,
			Details:    map[string]any{"constraint": constraint},
		})
	}
	return kept, refused
}

func dirOf(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[:i]
	}
	return "."
}

func joinPath(dir, name string) string {
	if dir == "" || dir == "." {
		return name
	}
	return dir + "/" + name
}

func dirToCanonical(dir string) string {
	if dir == "" || dir == "." {
		return ""
	}
	return dir
}

// sensitivityRejection reports the §13.10 public-mode rejection for an
// artifact whose sensitivity sits at or above the floor, and false when the
// floor admits it. The ingest loop applies it to the authored value.
func sensitivityRejection(id string, floor, actual manifest.Sensitivity) (RejectedArtifact, bool) {
	if !rejectsSensitivity(floor, actual) {
		return RejectedArtifact{}, false
	}
	return RejectedArtifact{
		ArtifactID: id,
		Reason:     fmt.Sprintf("sensitivity %q rejected at floor %q", actual, floor),
		Code:       "ingest.public_mode_rejects_sensitive",
	}, true
}

func rejectsSensitivity(floor, actual manifest.Sensitivity) bool {
	if floor == "" {
		return false
	}
	rank := func(s manifest.Sensitivity) int {
		switch s {
		case manifest.SensitivityHigh:
			return 3
		case manifest.SensitivityMedium:
			return 2
		case manifest.SensitivityLow:
			return 1
		}
		return 0
	}
	return rank(actual) >= rank(floor)
}

// sandboxProfileUnenforceable reports whether profile cannot be honored by a
// host whose enforceable set is enforceable (§13.10 / §4.4.1). The empty
// profile and unrestricted impose no constraint and are always enforceable;
// any other profile must appear in the host's enforceable set. Callers gate
// this on Request.EnforceSandboxProfile so the standalone default never
// rejects on sandbox grounds.
func sandboxProfileUnenforceable(profile string, enforceable []string) bool {
	if profile == "" || profile == string(manifest.SandboxUnrestricted) {
		return false
	}
	for _, e := range enforceable {
		if e == profile {
			return false
		}
	}
	return true
}

// sandboxProfileList renders the host's enforceable sandbox set for a
// rejection message, defaulting to unrestricted when the set is empty.
func sandboxProfileList(enforceable []string) string {
	if len(enforceable) == 0 {
		return string(manifest.SandboxUnrestricted)
	}
	return strings.Join(enforceable, ", ")
}

// groupLintErrors keeps only error-severity diagnostics, grouped by
// artifact ID. Warning and info diagnostics do not block ingest.
func groupLintErrors(diags []lint.Diagnostic) map[string][]lint.Diagnostic {
	out := map[string][]lint.Diagnostic{}
	for _, d := range diags {
		if d.Severity != lint.SeverityError {
			continue
		}
		out[d.ArtifactID] = append(out[d.ArtifactID], d)
	}
	return out
}

// ArtifactEventRedactor returns the §8.2 manifest-declared redaction for one
// stored artifact: a function that merges the author-named sensitive
// frontmatter fields into an event's context, without overwriting a structural
// key, and then replaces every named value with "[redacted]". A raw value never
// leaves the returned function.
//
// The key set is the record's AuditRedact when it carries one, and otherwise
// the audit_redact of the record's parsed frontmatter, because the SQL backends
// store no audit_redact column and a row read back from them carries an empty
// AuditRedact. A frontmatter that does not parse yields no key set and no added
// field, so the base context passes through unredacted.
//
// Ingest calls it for the artifact.published, artifact.deprecated, and
// artifact.signed events it emits; the §13.4 rehash pass calls it for the
// artifact.signed event it appends for each row it re-signs, so a re-signed row
// carries the redaction its own manifest declares.
func ArtifactEventRedactor(mr store.ManifestRecord) func(base map[string]string) map[string]string {
	keys := mr.AuditRedact
	if len(keys) == 0 {
		if art, err := manifest.ParseArtifact(mr.Frontmatter); err == nil {
			keys = art.AuditRedact
		}
	}
	extra := manifest.FrontmatterFields(mr.Frontmatter, keys)
	return func(base map[string]string) map[string]string {
		for k, v := range extra {
			if _, ok := base[k]; !ok {
				base[k] = v
			}
		}
		return audit.RedactFields(base, keys)
	}
}
