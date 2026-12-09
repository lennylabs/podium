// Package core implements the meta-tool operations against a Store
// (spec §2.2 shared library code, §5 meta-tools).
//
// The core sits between the storage layer (Store) and the consumer
// surfaces (HTTP server, MCP server, SDK, sync). It exposes typed
// methods for load_domain, search_domains, search_artifacts, and
// load_artifact, applies visibility filtering when an Identity is
// supplied (§4.6), and resolves "latest" version per §4.7.6.
package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	domainpkg "github.com/lennylabs/podium/pkg/domain"
	"github.com/lennylabs/podium/pkg/embedding"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/layer/layerid"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/objectstore"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
	"github.com/lennylabs/podium/pkg/version"
)

// Errors returned by the core. Tests assert via errors.Is. Codes align
// with §6.10.
var (
	// ErrNotFound is returned when a resource is missing
	// (registry.not_found in §6.10).
	ErrNotFound = errors.New("registry.not_found")
	// ErrInvalidArgument signals a malformed argument
	// (registry.invalid_argument).
	ErrInvalidArgument = errors.New("registry.invalid_argument")
	// ErrDomainNotFound (domain.not_found) is returned by LoadDomain
	// for unknown paths.
	ErrDomainNotFound = errors.New("domain.not_found")
	// ErrUnavailable wraps store-layer failures so callers see the
	// documented §6.10 namespace. Maps to registry.unavailable.
	ErrUnavailable = errors.New("registry.unavailable")
	// ErrScopePreviewDisabled signals the §3.5 tenant gate is closed
	// (expose_scope_preview: false). The HTTP layer maps it to
	// 403 config.scope_preview_disabled.
	ErrScopePreviewDisabled = errors.New("config.scope_preview_disabled")
	// ErrContentHashMismatch is the §13.4 stored-row admission refusal of a
	// row whose bytes do not reproduce its stored content hash, whose
	// resource refs do not match their bodies, or whose body object storage
	// reports absent (materialize.content_hash_mismatch).
	ErrContentHashMismatch = errors.New("materialize.content_hash_mismatch")
	// ErrStoredSignatureMissing is the §13.4 admission refusal of a row that
	// carries no signature on a registry with a signer configured
	// (materialize.signature_missing).
	ErrStoredSignatureMissing = errors.New("materialize.signature_missing")
	// ErrStoredSignatureInvalid is the §13.4 admission refusal of a row whose
	// stored signature does not verify over its stored content hash under the
	// configured signer (materialize.signature_invalid).
	ErrStoredSignatureInvalid = errors.New("materialize.signature_invalid")
)

// Registry is the core registry type. Construct one per tenant; the
// caller passes Identity in per request to drive visibility filtering.
type Registry struct {
	store store.Store
	// attestationPolicy decides the §4.7.11 served outcome of a verified
	// version while its layer's policy is invalid. Nil serves the stored
	// outcome.
	attestationPolicy AttestationPolicyCheck
	tenantID          string
	layers            []layer.Layer
	// fallback is the per-tenant layer list of a read that cannot read the
	// layer rows, set by WithLayerRows on a store that keeps them. Nil keeps
	// the boot-time layers as the fallback of every read.
	fallback *layerFallback
	// projection caches the name and when_to_use a stored row's bytes
	// resolve to, for the rows a SQL store returns without them.
	projection *projectionFieldCache
	audit      AuditEmitter
	// notFoundObserver fires once per load_artifact answered as not found,
	// whatever the cause. Nil observes nothing.
	notFoundObserver func()

	// sessions holds the §4.7.6 latest pins keyed by tenant, caller,
	// session, and artifact, bounded per tenant (session_pins.go).
	sessions *sessionPins
	// vector and embedder enable §4.7 hybrid retrieval. When both are
	// set, SearchArtifacts blends BM25 with vector cosine via RRF.
	// When either is nil, search degrades to BM25-only and the
	// SearchResult carries Degraded=true so consumers can surface
	// the reduced fidelity.
	vector   vector.Provider
	embedder embedding.Provider
	// vectorSearchMaxRows bounds the vector rows one search reads (§13.12
	// PODIUM_VECTOR_SEARCH_MAX_ROWS); below 1 selects the default.
	vectorSearchMaxRows int
	// directory expands a layer's `groups:` filter via the §6.3.1
	// SCIM membership store. Nil disables expansion: visibility falls
	// back to JWT-claim group matching only.
	directory layer.DirectoryResolver
	// notifier delivers §9 operational notifications through the
	// configured NotificationProvider. Nil = no outbound notifications.
	notifier NotificationFunc
	// discoveryDefaults are the §13.12 tenant-scope `discovery:` knobs
	// from registry.yaml. They override the package defaults and are in
	// turn overridden by a per-domain DOMAIN.md `discovery:` block
	// (§4.5.5 "Where they're configured"). The zero value leaves the
	// package defaults in force.
	discoveryDefaults DiscoveryDefaults
	// allowPerDomainOverrides gates whether a per-domain DOMAIN.md
	// `discovery:` block overrides the tenant defaults (§4.5.5). The
	// default is true; a tenant that sets
	// discovery.allow_per_domain_overrides: false disables per-domain
	// discovery overrides registry-wide.
	allowPerDomainOverrides bool
	// importCache memoizes §4.5.2 DOMAIN.md include/exclude glob expansion
	// per visible artifact-ID snapshot (§12 "Glob expansion is cached
	// server-side per artifact-version snapshot; cache invalidation is
	// keyed on ingest events"). Nil falls back to uncached resolution.
	importCache *importCache
	// usageRank reads the §8.7 stored loads that search_artifacts and
	// load_domain blend into their ordering (§3.3 learn-from-usage
	// reranking). Nil leaves ranking on its lexical, vector, and
	// author-curated order alone.
	usageRank *UsageRanking
	// usageCounts buffers the §8.7 usage counts. Nil records none.
	usageCounts *UsageCounter
	// admitSigner, admitObjects, and admitReadTimeout are the §13.4 stored-row
	// admission inputs WithAdmission sets. They are written once, before the
	// registry serves a request, and only read afterwards.
	admitSigner      sign.Provider
	admitObjects     objectstore.Provider
	admitReadTimeout time.Duration
	// retiredMu guards retired, the memo of the manifest.RetiredRow verdict
	// (the §4.1 removed-type and §4.6 no-inheritance rules) keyed by
	// (tenant, content hash). An entry is written once and never
	// changed or evicted, so the map holds one boolean per distinct stored
	// content hash the registry has listed. The content hash is injective
	// over the ARTIFACT.md bytes (§4.7.6), so a key names one verdict even
	// when a purge and a re-ingest store other bytes under a reused
	// (id, version). A row whose bytes no longer reproduce its hash is
	// refused at admission whatever the memo says, so a stale verdict fails
	// closed.
	retiredMu sync.RWMutex
	retired   map[retiredKey]bool
	// overlap holds the §7.3.1 description-check thresholds and the semantic
	// overlap configuration WithOverlapChecks sets. It is written once,
	// before the registry serves a request, and only read afterwards.
	overlap overlapSettings
	// rekey is where the next §13.4 re-key drain pass continues the work
	// list.
	rekey rekeyCursor
}

// DiscoveryDefaults carries the §13.12 tenant-scope discovery knobs from
// registry.yaml. A zero field means "unset" and leaves the §4.5.5 package
// default in force (max_depth 3, notable_count 10, target_response_tokens
// 4000, fold_below_artifacts 0, fold_passthrough_chains true).
type DiscoveryDefaults struct {
	MaxDepth              int
	NotableCount          int
	FoldBelowArtifacts    int
	TargetResponseTokens  int
	FoldPassthroughChains *bool
}

// NotificationFunc fires when the registry observes an operational
// event worth alerting an operator on. Wrappers exist in
// pkg/notification (Webhook, LogProvider, MultiProvider).
type NotificationFunc func(ctx context.Context, severity, title, body string, tags map[string]string)

// AuditEmitter records audit events for every meta-tool call per §8.
// The default is a no-op; callers wire pkg/audit.Sink to persist.
type AuditEmitter func(ctx context.Context, e AuditEvent)

// AuditEvent is one structured event the registry emits. Maps to a
// pkg/audit.Event in callers that wire one in.
type AuditEvent struct {
	Type    string
	Caller  string
	Target  string
	Context map[string]string
	// ResolvedLayers is the ordered set of layer IDs composing the
	// caller's effective view (§4.6 precedence order), recorded on every
	// read call per §4.7.5 "resolved layer composition". Empty when no
	// layer list is configured (filesystem source) or the call is not a
	// read. spec: §4.7.5, §8.1.
	ResolvedLayers []string
	// ResultSize is the number of result items the read call returned to
	// the caller per §4.7.5 "result size": matched artifacts/domains for
	// a search, rendered subdomains plus notable entries for load_domain,
	// and 1 for a resolved load_artifact. Zero on the error paths and for
	// non-read events. spec: §4.7.5, §8.1.
	ResultSize int
	// RedactKeys lists the context keys the resolved artifact's manifest
	// named in audit_redact (§8.2 manifest-declared redaction). The audit
	// adapter replaces those context values with [redacted] before writing
	// to a sink. Eligible context keys on artifact.loaded are version,
	// content_hash, and layer (the same keys the publish event carries),
	// so a directive that names one of them is honored on reads as well as
	// on ingest. Empty for events that do not reference a single resolved
	// manifest. spec: §8.2.
	RedactKeys []string
}

// New returns a Registry backed by the given store, tenant, and layer
// list. The layer list governs visibility filtering (§4.6); empty means
// every record is visible.
func New(s store.Store, tenantID string, layers []layer.Layer) *Registry {
	// §4.5.5: per-domain discovery overrides are allowed unless a tenant
	// opts out via discovery.allow_per_domain_overrides: false.
	return &Registry{store: s, tenantID: tenantID, layers: validLayers(layers), allowPerDomainOverrides: true, importCache: newImportCache(),
		projection: &projectionFieldCache{}, sessions: newSessionPins(SessionPinBounds{})}
}

// WithSessionPinBounds replaces the §4.7.6 session pins with an empty memo
// bounded by b (§13.12 PODIUM_SESSION_PIN_LIMIT and
// PODIUM_SESSION_PIN_IDLE_TIMEOUT). A zero field selects its default. It is
// called once, before the registry serves a request.
//
// Spec: §4.7.6, §13.12
func (r *Registry) WithSessionPinBounds(b SessionPinBounds) *Registry {
	r.sessions = newSessionPins(b)
	return r
}

// tenantCtxKey carries the per-request tenant a multi-tenant registry resolves
// from the caller's organization (§6.3.1). When absent, the registry uses its
// bound tenant, so a single-tenant deployment is unaffected.
type tenantCtxKey struct{}

// ContextWithTenant returns ctx carrying tenantID as the per-request tenant. A
// multi-tenant server (§6.3.1) sets this after resolving the caller's
// organization; core then scopes every store call to it.
func ContextWithTenant(ctx context.Context, tenantID string) context.Context {
	return context.WithValue(ctx, tenantCtxKey{}, tenantID)
}

// TenantFromContext recovers the per-request tenant ContextWithTenant attached,
// reporting false when none is set. The §7.3.1 layer endpoints read it to tell
// a routed request from an unrouted one on a multi-tenant registry, where
// TenantFor's fallback to the bound tenant would hide the difference.
//
// Spec: §6.3.1
func TenantFromContext(ctx context.Context) (string, bool) {
	t, ok := ctx.Value(tenantCtxKey{}).(string)
	return t, ok && t != ""
}

// TenantFor returns the tenant the request resolves against: the per-request
// tenant carried on the context (multi-tenant routing, §6.3.1) when present,
// otherwise the registry's bound tenant (the single-tenant default).
func (r *Registry) TenantFor(ctx context.Context) string {
	if t, ok := TenantFromContext(ctx); ok {
		return t
	}
	return r.tenantID
}

// WithDiscoveryDefaults wires the §13.12 tenant-scope `discovery:` knobs
// (from registry.yaml) and the allow_per_domain_overrides gate. These
// override the §4.5.5 package defaults; a per-domain DOMAIN.md
// `discovery:` block overrides them in turn unless allowPerDomain is
// false. Returns the registry for chaining.
func (r *Registry) WithDiscoveryDefaults(d DiscoveryDefaults, allowPerDomain bool) *Registry {
	r.discoveryDefaults = d
	r.allowPerDomainOverrides = allowPerDomain
	return r
}

// WithAudit attaches an AuditEmitter so every meta-tool invocation
// produces an audit event per §8.1.
func (r *Registry) WithAudit(emit AuditEmitter) *Registry {
	r.audit = emit
	return r
}

// WithCacheObserver attaches a callback that fires once per server-side
// import-glob cache lookup, reporting whether the result was served from the
// cache (true) or recomputed (false). It feeds the §13.8 cache-hit/miss
// counters without giving the core a metrics dependency. nil disables it.
// Returns the registry for chaining.
func (r *Registry) WithCacheObserver(observe func(hit bool)) *Registry {
	if r.importCache != nil {
		r.importCache.observe = observe
	}
	return r
}

// WithNotFoundObserver attaches a callback that fires once per LoadArtifact
// answered with ErrNotFound. It feeds the §13.8 visibility-denial counter
// without giving the core a metrics dependency. It fires alike for an ID that
// does not exist and for one the caller cannot see, because a counter that
// moved only for the second would tell a reader of the metrics that the ID
// exists in a layer hidden from them. nil disables it. Returns the registry
// for chaining.
//
// Spec: §13.8 (Metric content)
func (r *Registry) WithNotFoundObserver(observe func()) *Registry {
	r.notFoundObserver = observe
	return r
}

// WithVectorSearch attaches the §4.7 hybrid-retrieval pieces.
// SearchArtifacts RRF-fuses BM25 ranks with vector cosine ranks when the
// vector path is active. The embedder may be nil when the vector backend
// self-embeds (§13.12): the registry then sends raw text through
// the backend's TextVectorizer methods. A nil vector store, or a nil
// embedder against a backend that does not self-embed, disables the vector
// path; search continues BM25-only and reports Degraded=true.
func (r *Registry) WithVectorSearch(v vector.Provider, e embedding.Provider) *Registry {
	r.vector = v
	r.embedder = e
	return r
}

// vectorSearchActive reports whether the §4.7 vector path is wired and can
// run: a vector store plus either a local embedder or a self-embedding
// backend (§13.12). When false, search and reembed degrade to BM25-only.
func (r *Registry) vectorSearchActive() bool {
	return r.vector != nil && (r.embedder != nil || vector.SelfEmbeds(r.vector))
}

// upsertVector persists the embedding for one (tenant, layer, id, version)
// row from its composed text, and then releases the row's old ID (§13.4). With
// a self-embedding backend it sends the text via PutText; otherwise it embeds
// locally and upserts the vector. An empty text is a no-op. spec: §4.7 /
// §13.12.
func (r *Registry) upsertVector(ctx context.Context, tenantID, layerID, artifactID, version, text string) error {
	if text == "" {
		return nil
	}
	if err := MarkVectorRekey(ctx, r.store, tenantID, layerID, artifactID, version); err != nil {
		return err
	}
	if err := r.putVector(ctx, tenantID, layerID, artifactID, version, text); err != nil {
		return err
	}
	return ReleaseOldVectorID(ctx, r.store, r.vector, tenantID, layerID, artifactID, version)
}

// putVector writes the row's vector from text under its per-layer key.
func (r *Registry) putVector(ctx context.Context, tenantID, layerID, artifactID, version, text string) error {
	if r.embedder == nil && vector.SelfEmbeds(r.vector) {
		if err := r.vector.(vector.TextVectorizer).PutText(ctx, tenantID, layerID, artifactID, version, text); err != nil {
			return fmt.Errorf("vector put: %w", err)
		}
		return nil
	}
	vecs, err := r.embedder.Embed(ctx, []string{text})
	if err != nil {
		return fmt.Errorf("embed: %w", err)
	}
	if len(vecs) != 1 {
		return fmt.Errorf("embed: expected 1 vector, got %d", len(vecs))
	}
	// §4.7 model versioning: tag the row with the embedding model so a query
	// during a later model switch can restrict to the current model.
	if mv, ok := vector.ModelVersionedOf(r.vector); ok {
		if err := mv.PutModel(ctx, tenantID, layerID, artifactID, version, vecs[0], r.embedder.Model()); err != nil {
			return fmt.Errorf("vector put: %w", err)
		}
		return nil
	}
	if err := r.vector.Put(ctx, tenantID, layerID, artifactID, version, vecs[0]); err != nil {
		return fmt.Errorf("vector put: %w", err)
	}
	return nil
}

// WithNotifier wires the §9 NotificationProvider so the registry can
// fire operational notifications through Notify without callers having
// to subscribe to the audit log.
func (r *Registry) WithNotifier(fn NotificationFunc) *Registry {
	r.notifier = fn
	return r
}

// Notify is the registry-internal entry point that forwards to the
// configured notifier (no-op when none is wired). Exported so
// neighboring packages can fire events through the same channel.
func (r *Registry) Notify(ctx context.Context, severity, title, body string, tags map[string]string) {
	if r.notifier == nil {
		return
	}
	r.notifier(ctx, severity, title, body, tags)
}

// WithGroupResolver wires a §6.3.1 SCIM-backed expander so the
// visibility evaluator turns a layer's `groups:` filter into the
// underlying user set. The expander reads the directory of the tenant
// each request resolves to (TenantFor). Without one, visibility checks
// the identity's JWT claim list directly.
//
// Spec: §4.7.1, §6.3.1
func (r *Registry) WithGroupResolver(fn layer.DirectoryResolver) *Registry {
	r.directory = fn
	return r
}

// groupsFor returns the group expander for one request: the directory
// expander bound to the tenant the request resolves to, or nil, the
// claim-only path, when no expander is wired.
//
// Spec: §4.7.1, §6.3.1
func (r *Registry) groupsFor(ctx context.Context) layer.GroupResolver {
	return r.directory.For(ctx, r.TenantFor(ctx))
}

// VectorStore returns the configured vector store, or nil. Used by
// the ingest pipeline to upsert embeddings on content-hash change.
func (r *Registry) VectorStore() vector.Provider { return r.vector }

// Embedder returns the configured embedding provider, or nil. Used
// by the ingest pipeline.
func (r *Registry) Embedder() embedding.Provider { return r.embedder }

// ChangeEventLog returns the metadata store's §7.6 change-event log, which
// the change-event stream records into and delivers from.
//
// Spec: §7.6 (Change-event stream)
func (r *Registry) ChangeEventLog() store.ChangeEventLog { return r.store }

// emit fires the configured audit emitter, if any.
func (r *Registry) emit(ctx context.Context, e AuditEvent) {
	if r.audit == nil {
		return
	}
	r.audit(ctx, e)
}

// effectiveLayerComposition returns the ordered layer IDs composing id's
// effective view (§4.6 precedence order, lowest first), for the §4.7.5
// audit "resolved layer composition" field. Returns nil when no layer
// list is configured (filesystem source) so the audit field stays empty
// rather than carrying a misleading value.
func (r *Registry) effectiveLayerComposition(ctx context.Context, id layer.Identity) []string {
	eff := layer.EffectiveLayersWith(r.resolveLayers(ctx), id, r.groupsFor(ctx))
	if len(eff) == 0 {
		return nil
	}
	out := make([]string, len(eff))
	for i, l := range eff {
		out[i] = l.ID
	}
	return out
}

// resolveLayers builds the tenant's ordered layer list for one read call,
// composing admin-defined layers (config order, lowest precedence) below the
// caller's user-defined layers, per the §4.6 composition order. Runtime-
// registered layers — user-defined layers (§7.3.1) and admin-defined layers
// added through the API after boot — are persisted as store.LayerConfig rows,
// so resolving the list per request is what brings them into the effective
// view; a static slice fixed at construction never sees them. The
// boot-time slice is the fallback when the store carries no layer configs (the
// standalone filesystem path does not persist them and bypasses visibility in
// public mode anyway), unless WithLayerRows declared that the store keeps
// them.
//
// spec: §4.6 — "Resolution of layers 1 and 2 happens at the registry on every
// load_domain, search_domains, search_artifacts, and load_artifact call."
//
// On a store that keeps layer rows (WithLayerRows), a read that succeeds is
// authoritative, an empty one included, and replaces the tenant's fallback
// list, and a read that fails returns that list (§4.6 Fallback list).
func (r *Registry) resolveLayers(ctx context.Context) []layer.Layer {
	tenant := r.TenantFor(ctx)
	if r.fallback == nil {
		out, err := r.layerConfigs(ctx, tenant)
		if err != nil || len(out) == 0 {
			return r.layers
		}
		return out
	}
	out, err := r.layerConfigs(ctx, tenant)
	if err != nil {
		return r.fallback.load(tenant)
	}
	r.fallback.replace(tenant, out)
	return out
}

// layerConfigs reads tenant's stored layer configs and composes them in §4.6
// order: admin-defined layers (config order, lowest precedence) below every
// user-defined layer. It returns the store error unchanged and applies no
// fallback, so the read path (resolveLayers) can fall back to the boot-time
// layers while the §7.6 change-event path withholds on the same error.
//
// Spec: §4.6
func (r *Registry) layerConfigs(ctx context.Context, tenant string) ([]layer.Layer, error) {
	cfgs, err := r.store.ListLayerConfigs(ctx, tenant)
	if err != nil {
		return nil, err
	}
	var admin, user []store.LayerConfig
	for _, c := range cfgs {
		// Spec: §4.6 (Stored layers whose ID breaks the rule) — a layer an
		// earlier release stored under an ID the rule refuses is left out of
		// every caller's resolution order, the admin diagnostic override and
		// the bypass views included, so no read, search, domain listing, sync
		// manifest, or change event carries its content.
		if !layerid.Valid(c.ID) {
			continue
		}
		if c.UserDefined {
			user = append(user, c)
		} else {
			admin = append(admin, c)
		}
	}
	// Spec: §4.6 (Resolution order) — within a class a higher stored order
	// ranks higher, and two layers of one order rank by ID compared byte by
	// byte, the greater ID higher. The sort is in Go, so neither a backend's
	// iteration order nor a database collation decides a tie.
	byOrder := func(cs []store.LayerConfig) func(i, j int) bool {
		return func(i, j int) bool {
			if cs[i].Order != cs[j].Order {
				return cs[i].Order < cs[j].Order
			}
			return cs[i].ID < cs[j].ID
		}
	}
	sort.SliceStable(admin, byOrder(admin))
	sort.SliceStable(user, byOrder(user))
	out := make([]layer.Layer, 0, len(cfgs))
	prec := 1
	for _, c := range admin {
		out = append(out, layerFromConfig(c, prec))
		prec++
	}
	// §4.6 composition order places every user-defined layer above every
	// admin-defined layer, regardless of the stored Order values.
	for _, c := range user {
		out = append(out, layerFromConfig(c, prec))
		prec++
	}
	return out, nil
}

// validLayers returns the layers whose ID meets the §4.6 layer ID rule, so the
// boot-time fallback list leaves out a layer the rule refuses as the stored
// list does.
//
// Spec: §4.6 (Stored layers whose ID breaks the rule)
func validLayers(layers []layer.Layer) []layer.Layer {
	out := make([]layer.Layer, 0, len(layers))
	for _, l := range layers {
		if layerid.Valid(l.ID) {
			out = append(out, l)
		}
	}
	return out
}

// VisibilityOf projects a stored layer config onto the §4.6 visibility
// record carried by the layer.Layer the evaluator consumes. It is the one
// projection: layerFromConfig builds the composed view's layers on it, and
// the §7.3.1 layer-list read builds the layer.Layer it filters with on it.
//
// Spec: §4.6
func VisibilityOf(c store.LayerConfig) layer.Visibility {
	return layer.Visibility{
		Public:       c.Public,
		Organization: c.Organization,
		Groups:       c.Groups,
		Users:        c.Users,
	}
}

// layerFromConfig projects a stored layer config onto the visibility layer
// the §4.6 evaluator consumes, at the given precedence.
func layerFromConfig(c store.LayerConfig, precedence int) layer.Layer {
	return layer.Layer{ID: c.ID, Precedence: precedence, Visibility: VisibilityOf(c), UserDefined: c.UserDefined, Owner: c.Owner}
}

// ----- LoadDomain ----------------------------------------------------------

// LoadDomainResult is the return value of LoadDomain.
type LoadDomainResult struct {
	Path        string
	Description string
	Keywords    []string
	Subdomains  []DomainDescriptor
	Notable     []ArtifactDescriptor
	Note        string
}

// DomainDescriptor describes one subdomain entry (load_domain) or one
// ranked domain result (search_domains).
type DomainDescriptor struct {
	Path        string
	Name        string
	Description string
	// Keywords carries the domain's author-curated keywords. Populated for
	// search_domains results per the §3.2 Layer 1 descriptor (path, name,
	// description, keywords, score); empty for load_domain subdomain
	// entries, which carry path/name/description only.
	Keywords []string
	// Score is the retrieval relevance of a search_domains result (the
	// lexical BM25 score, consistent with search_artifacts). Zero for
	// load_domain subdomain entries and for a vector-only match.
	Score float64
	// Subdomains is the nested child tree rendered when load_domain
	// expands more than one level (§4.5.5 depth). It is empty for leaf
	// subdomains and for entries at the deepest rendered level. Each
	// nested entry carries its short description only; bodies are
	// returned solely for the originally requested domain.
	Subdomains []DomainDescriptor
}

// ArtifactDescriptor describes one artifact entry. Used by LoadDomain's
// notable list and by the search responses.
type ArtifactDescriptor struct {
	ID          string
	Type        string
	Version     string
	Description string
	Tags        []string
	Score       float64
	// Sensitivity is the artifact's declared classification label, surfaced
	// in search_artifacts results for filtering and display (§4.7.4). Empty
	// when the artifact declares no sensitivity.
	Sensitivity string
	// FoldedFrom records the relative subpath an artifact was lifted
	// from when fold_below_artifacts collapsed its sparse subdomain
	// into the parent's leaf set (§4.5.5 folding mechanics). Empty
	// when the artifact was a direct child of the requested domain.
	FoldedFrom string
	// Source discriminates the §4.5.5 notable-selection sources for an
	// entry in load_domain's notable list: "featured" for an artifact
	// named in the domain's featured: list, "signal" otherwise. Per
	// §4.5.5 an artifact present in both sources is tagged "featured"
	// (featured wins). The learn-from-usage signal source (§3.3) is not
	// yet wired, so the "signal" slot is currently filled by domain
	// enumeration ranking. Empty outside load_domain (search results do
	// not carry a notable source).
	Source string
	// Frontmatter is the artifact's ---fenced--- frontmatter block (the YAML
	// header without the prose body), surfaced in search_artifacts results per
	// the §7.6.1 read-CLI/SDK JSON schema ({id, type, version, score,
	// frontmatter}). The manifest body stays at the registry until
	// load_artifact (§5). Empty for load_domain notable entries, which carry
	// Summary instead.
	Frontmatter string
	// Summary is the artifact's short description, surfaced in load_domain
	// notable entries per the §7.6.1 schema ({id, type, summary, source,
	// folded_from}). Empty for search results, which carry Frontmatter.
	Summary string
	// Layer is the layer of the row the descriptor describes, which is the
	// caller's serving layer of the artifact. Empty for a row that an earlier
	// release stored with no layer.
	//
	// Spec: §5, §4.6 (Same-ID copies)
	Layer string
	// AttestationOutcome is the outcome the registry serves for the version
	// the entry names, nil for not_evaluated. Search results and load_domain
	// notable entries carry it.
	//
	// Spec: §7.2 (Attestation outcome of a listed artifact)
	AttestationOutcome *ServedOutcome
}

// LoadDomainOptions are the optional knobs from §5.
type LoadDomainOptions struct {
	// Depth requests a deeper map than the configured default
	// (§4.5.5). A value of 0 uses the registry default; values
	// exceeding the resolved max_depth ceiling are capped.
	Depth int
	// NotableCount caps the notable list per §4.5.5; 0 uses the default.
	NotableCount int
	// Featured artifact IDs are surfaced first in the notable list.
	Featured []string
	// FoldBelowArtifacts collapses subdomains whose recursive visible
	// artifact count is below the threshold into the parent's leaf
	// set per §4.5.5. 0 (default) disables folding.
	FoldBelowArtifacts int
	// FoldPassthroughChains collapses single-child intermediate
	// domains into the deepest non-passthrough descendant per
	// §4.5.5. nil treats as the §4.5.5 default of true; pass a
	// pointer to false to opt out.
	FoldPassthroughChains *bool
	// TargetResponseTokens is the §4.5.5 soft response budget. The
	// renderer tightens notable count to fit, surfacing the reduction
	// in the rendering note. 0 disables budget enforcement.
	TargetResponseTokens int
}

// DefaultMaxDepth, DefaultNotableCount, and DefaultTargetResponseTokens
// are the §4.5.5 tenant defaults applied when neither the tenant
// registry.yaml `discovery:` block nor a per-domain DOMAIN.md sets them.
const (
	DefaultMaxDepth             = 3
	DefaultNotableCount         = 10
	DefaultTargetResponseTokens = 4000
)

// LoadDomain returns the domain map for path. An empty path returns
// the registry root.
//
// Visibility: artifacts whose Layer is invisible to id are excluded.
// In standalone mode (no identity provider), pass an empty Identity
// with IsPublic=true to bypass visibility filtering, mirroring the
// §13.10 / §13.11 behavior.
func (r *Registry) LoadDomain(ctx context.Context, id layer.Identity, path string, opts LoadDomainOptions) (res *LoadDomainResult, err error) {
	// spec: §4.7.5 — log the read with resolved layer composition and
	// result size (rendered subdomains plus notable entries). Deferred
	// over a named return so the size lands on the success path.
	ev := AuditEvent{
		Type:           "domain.loaded",
		Caller:         callerOf(id),
		Target:         path,
		ResolvedLayers: r.effectiveLayerComposition(ctx, id),
	}
	defer func() {
		if res != nil {
			ev.ResultSize = len(res.Subdomains) + len(res.Notable)
		}
		r.emit(ctx, ev)
	}()
	visible, err := r.visibleManifests(ctx, id)
	if err != nil {
		return nil, err
	}
	// §4.5.1 / §4.5.4 — load every visible DOMAIN.md and merge the
	// candidates for each path across layers. The merged set drives
	// description, keywords, unlisted, imports, and per-domain
	// discovery overrides below.
	merged, err := r.mergedDomains(ctx, id)
	if err != nil {
		return nil, err
	}

	// §4.5.5 unknown paths: a path that resolves to no domain the caller can
	// see returns domain.not_found, and a path that exists only under an
	// unlisted folder is indistinguishable from a typo. Existence is decided
	// before the §5 bridge filter and the response budget touch the view, by
	// the rule the §7.3.6 domain listing applies, so a domain whose rendered
	// response would be empty still exists.
	if path != "" && !listedDomainPaths(manifestIDs(visible), merged)[path] {
		return nil, fmt.Errorf("%w: %s", ErrDomainNotFound, path)
	}
	// §5: the MCP bridge's domain map names no artifact whose latest
	// version is an mcp-server.
	visible = bridgeView(ctx, visible)
	tree := r.newDomainTree(visible, merged)

	requested := merged[path]
	knobs := resolveKnobs(opts, requested, r.discoveryDefaults, r.allowPerDomainOverrides)

	// §4.5.5 caller overrides: depth overrides the configured default
	// (the resolved max_depth ceiling) and is silently capped at it.
	renderDepth := knobs.maxDepth
	depthCapped := false
	if opts.Depth > 0 {
		renderDepth = opts.Depth
		if renderDepth > knobs.maxDepth {
			renderDepth = knobs.maxDepth
			depthCapped = true
		}
	}

	res = &LoadDomainResult{Path: path}

	// §4.5.5 description rendering and keywords. The root has no
	// DOMAIN.md: description is omitted and keywords is the empty list.
	if path == "" {
		res.Keywords = []string{}
	} else {
		res.Description = requestedDescription(requested, path)
		res.Keywords = knobs.keywords
	}

	under := manifestsUnder(visible, path)
	byID := tree.byID
	// §4.5.5: domains that carry curated content (a DOMAIN.md
	// description/body/keywords or resolved include: members) are not bare
	// pass-throughs and must not be collapsed away. Precomputed once and
	// shared by the fold/collapse logic at every level. The tree routes every
	// include/exclude resolution through the §12 per-snapshot import cache.
	curated := curatedDomainPaths(merged, tree.resolve)

	// §4.5.5 candidate pool for the notable list: the requested
	// domain's direct artifacts plus those brought in by include:
	// (after exclude:), deduplicated by canonical ID.
	notable := make([]ArtifactDescriptor, 0)
	seen := map[string]bool{}
	addCandidate := func(d ArtifactDescriptor) {
		if seen[d.ID] {
			return
		}
		seen[d.ID] = true
		// spec: §7.6.1 — a load_domain notable entry carries a short summary
		// ({id, type, summary, source, folded_from}); the search-only
		// frontmatter field is cleared so the two response schemas stay
		// distinct (output drift is a bug, §7.6.1).
		d.Summary = d.Description
		d.Frontmatter = ""
		notable = append(notable, d)
	}
	for _, iid := range tree.pool(path) {
		addCandidate(descriptorOf(byID[iid]))
	}

	// Immediate children: fold sparse subdomains into the notable list
	// (§4.5.5 folding mechanics) and render the rest as the subdomain
	// tree, dropping any unlisted subtree.
	// foldedSubdomains counts how many sparse subdomains fold_below_artifacts
	// collapses here, for the §4.5.5 / §8 domain.loaded fold summary.
	foldedSubdomains := 0
	// §4.5.5 visibility-aware count: a listed child whose canonical
	// descendants plus the members a DOMAIN.md in its subtree pulls in via
	// include: number fewer than fold_below_artifacts folds.
	folded := tree.foldedSubdomains(path, knobs.foldBelow, knobs.exclude)
	// §4.5.3: the tree's child domains leave out every unlisted subtree.
	for _, name := range tree.childNames(path) {
		childPath := joinPath(path, name)
		if folded[childPath] {
			// §4.5.5 folding mechanics: the folded subdomain contributes
			// the artifacts of its subtree set whose home lies under it,
			// less those the parent's exclude: matches.
			foldedSubdomains++
			for _, f := range tree.foldedFrom(path, childPath, knobs.exclude) {
				d := descriptorOf(byID[f.id])
				d.FoldedFrom = f.foldedFrom
				addCandidate(d)
			}
			continue
		}
		renderedPath := childPath
		if knobs.foldPassthrough {
			renderedPath = collapsePassthroughChain(tree, under, childPath, curated)
		}
		if unlistedAt(renderedPath, merged) {
			continue // collapsed through an unlisted intermediate
		}
		res.Subdomains = append(res.Subdomains, DomainDescriptor{
			Path:        renderedPath,
			Name:        lastSegment(renderedPath),
			Description: childDescription(renderedPath, merged),
			Subdomains:  r.renderSubtree(tree, under, renderedPath, renderDepth-1, knobs.foldPassthrough, curated),
		})
	}
	sort.Slice(res.Subdomains, func(i, j int) bool {
		return res.Subdomains[i].Path < res.Subdomains[j].Path
	})

	// §4.5.5 / §8: whether pass-through chain collapse fired, read
	// off the rendered tree before the budget pass trims it. A rendered
	// subdomain sitting more than one path segment below its parent is the
	// signature of a collapsed single-child chain.
	passthroughCollapsed := knobs.foldPassthrough && passthroughFired(path, res.Subdomains)

	// §12 learn-from-usage reranking restricted to the notable pool so the
	// signal orders the candidates within their tier without pulling in
	// artifacts outside this domain's view.
	notableRefs := make([]usageRef, 0, len(notable))
	for _, n := range notable {
		notableRefs = append(notableRefs, usageRef{id: n.ID, layer: byID[n.ID].Layer})
	}
	notable = orderNotable(notable, knobs.featured, knobs.deprioritize, r.usageRanking(ctx, notableRefs))
	if len(notable) > knobs.notableCount {
		notable = notable[:knobs.notableCount]
	}

	// §4.5.5 target_response_tokens soft budget: when the estimated
	// response exceeds the budget, tighten the rendered subtree depth
	// first (coarse) and then the notable list (fine), surfacing each
	// reduction in the rendering note. Depth reduction drops the deepest
	// nested levels; the immediate children (level 1) and the curated
	// notable list survive as long as the budget allows.
	notableFrom, notableTo := len(notable), -1
	depthFrom, depthTo := 0, 0
	if knobs.targetResponseTokens > 0 {
		budget := knobs.targetResponseTokens
		startDepth := renderedDepth(res.Subdomains)
		eff := startDepth
		for eff > 1 && estimateResponseTokens(res.Subdomains, notable) > budget {
			eff--
			res.Subdomains = truncateToDepth(res.Subdomains, eff)
		}
		if eff < startDepth {
			depthFrom, depthTo = startDepth, eff
		}
		for len(notable) > 0 && estimateResponseTokens(res.Subdomains, notable) > budget {
			notable = notable[:len(notable)-1]
			notableTo = len(notable)
		}
	}
	// §7.2: each notable entry carries the served outcome of its version.
	if err := r.outcomeReader(r.TenantFor(ctx)).withOutcomes(ctx, notable, visible); err != nil {
		return nil, err
	}
	res.Notable = notable

	// §4.5.5 rendering note: budget reductions (notable and depth, as one
	// sentence) and the depth-cap case. Folding decisions are not surfaced
	// — folded artifacts already carry FoldedFrom in the response.
	notes := []string{}
	clauses := []string{}
	if notableTo >= 0 {
		clauses = append(clauses, fmt.Sprintf("notable list reduced from %d to %d", notableFrom, notableTo))
	}
	if depthFrom > 0 {
		clauses = append(clauses, fmt.Sprintf("subtree depth reduced from %d to %d", depthFrom, depthTo))
	}
	if len(clauses) > 0 {
		s := strings.Join(clauses, "; ") + " to fit the response budget."
		notes = append(notes, strings.ToUpper(s[:1])+s[1:])
	}
	if depthCapped {
		notes = append(notes, fmt.Sprintf(
			"Requested depth %d capped at the configured ceiling of %d.",
			opts.Depth, knobs.maxDepth,
		))
	}
	res.Note = strings.Join(notes, " ")

	// spec: §4.5.5 line 540 — "Audit events (§8) record the resolved depth
	// and fold decisions per call." Record the resolved render depth (after
	// caller-override capping), whether the requested depth was capped at the
	// ceiling, the count of sparse subdomains folded into the leaf set, and
	// whether pass-through chain collapse fired. The deferred emitter reads
	// ev.Context, so set it before the success return.
	ev.Context = map[string]string{
		"depth":                 strconv.Itoa(renderDepth),
		"depth_capped":          strconv.FormatBool(depthCapped),
		"folded_subdomains":     strconv.Itoa(foldedSubdomains),
		"passthrough_collapsed": strconv.FormatBool(passthroughCollapsed),
	}
	return res, nil
}

// passthroughFired reports whether any rendered subdomain sits more than one
// path segment below its parent, the signature of a §4.5.5 pass-through chain
// collapse. It walks the rendered tree so a collapse at any depth is detected.
// Used for the domain.loaded audit fold summary.
func passthroughFired(parent string, subs []DomainDescriptor) bool {
	for _, s := range subs {
		if segmentCount(s.Path)-segmentCount(parent) > 1 {
			return true
		}
		if passthroughFired(s.Path, s.Subdomains) {
			return true
		}
	}
	return false
}

// segmentCount returns the number of "/"-delimited path segments; the empty
// (root) path has zero segments.
func segmentCount(path string) int {
	if path == "" {
		return 0
	}
	return strings.Count(path, "/") + 1
}

// manifestsUnder returns the subset of manifests whose ArtifactID is
// strictly within prefix (excludes records that are not under the
// path at all). An empty prefix returns the input.
func manifestsUnder(all []store.ManifestRecord, prefix string) []store.ManifestRecord {
	if prefix == "" {
		return all
	}
	out := make([]store.ManifestRecord, 0, len(all))
	for _, m := range all {
		if inPrefix(m.ArtifactID, prefix) {
			out = append(out, m)
		}
	}
	return out
}

// groupByImmediateChild groups manifests under prefix by the first
// path segment beyond prefix. Direct children of prefix (no trailing
// segments) are not included; use directArtifactsOf for those.
func groupByImmediateChild(under []store.ManifestRecord, prefix string) map[string][]store.ManifestRecord {
	groups := map[string][]store.ManifestRecord{}
	for _, m := range under {
		if !inPrefix(m.ArtifactID, prefix) {
			continue
		}
		rest := stripPrefix(m.ArtifactID, prefix)
		if rest == "" || !strings.Contains(rest, "/") {
			continue
		}
		first := strings.SplitN(rest, "/", 2)[0]
		groups[first] = append(groups[first], m)
	}
	return groups
}

// directArtifactsOf returns manifests directly under prefix (no
// further nesting). The inPrefix guard keeps it correct when callers
// pass a record set scoped to an ancestor of prefix (the recursive
// subtree renderer reuses one slice across nested levels).
func directArtifactsOf(under []store.ManifestRecord, prefix string) []store.ManifestRecord {
	out := make([]store.ManifestRecord, 0, len(under))
	for _, m := range under {
		if !inPrefix(m.ArtifactID, prefix) {
			continue
		}
		rest := stripPrefix(m.ArtifactID, prefix)
		if rest != "" && !strings.Contains(rest, "/") {
			out = append(out, m)
		}
	}
	return out
}

// collapsePassthroughChain walks down a single-child chain that has no
// direct artifacts and no curated DOMAIN.md at the current level,
// returning the deepest non-passthrough path. A level stops the collapse
// when it has direct artifacts, is curated (a DOMAIN.md description,
// body, keywords, or resolved include: members), or has other than one
// immediate child domain in tree. Used by §4.5.5 fold_passthrough_chains.
func collapsePassthroughChain(tree *domainTree, under []store.ManifestRecord, path string, curated map[string]bool) string {
	for {
		if len(directArtifactsOf(under, path)) > 0 {
			return path
		}
		if curated[path] {
			return path
		}
		children := tree.childNames(path)
		if len(children) != 1 {
			return path
		}
		path = joinPath(path, children[0])
	}
}

// curatedDomainPaths returns the set of domain paths that must not be
// collapsed away as bare pass-throughs (§4.5.5). A path is
// curated when its merged DOMAIN.md carries a description, a prose body,
// or keywords, or when its include: (after exclude:) resolves at least
// one imported member. Collapsing past such a domain would drop its
// description and curated member set from the rendered tree.
func curatedDomainPaths(merged map[string]*manifest.Domain, resolveImports func(include, exclude []string) []string) map[string]bool {
	out := map[string]bool{}
	for p, dom := range merged {
		if dom == nil {
			continue
		}
		if strings.TrimSpace(dom.Description) != "" || strings.TrimSpace(dom.Body) != "" {
			out[p] = true
			continue
		}
		if dom.Discovery != nil && len(dom.Discovery.Keywords) > 0 {
			out[p] = true
			continue
		}
		if len(resolveImports(dom.Include, dom.Exclude)) > 0 {
			out[p] = true
		}
	}
	return out
}

// resolveImports expands the §4.5.2 include/exclude globs against the
// visible artifact-ID snapshot, serving the §12 per-snapshot importCache
// when one is wired. A nil cache (a Registry built without New) falls back
// to uncached resolution so the result is identical either way.
func (r *Registry) resolveImports(include, exclude, allIDs []string) []string {
	if r.importCache == nil {
		return domainpkg.ResolveImports(include, exclude, allIDs)
	}
	return r.importCache.resolve(include, exclude, allIDs)
}

// estimateResponseTokens approximates the token cost of a load_domain
// response for the §4.5.5 budget check. The estimate stays
// dependency-free; it counts identifier and description characters
// divided by the typical 4-bytes-per-token ratio. The subtree term
// recurses into nested children so the budget pass's depth reduction
// measurably shrinks the estimate.
func estimateResponseTokens(subs []DomainDescriptor, notable []ArtifactDescriptor) int {
	bytes := subdomainBytes(subs)
	for _, n := range notable {
		bytes += len(n.ID) + len(n.Description) + len(n.Type) + 32
		for _, t := range n.Tags {
			bytes += len(t) + 4
		}
	}
	return bytes / 4
}

// subdomainBytes sums the descriptor bytes for a subdomain tree,
// recursing into the nested children so the estimate tracks the full
// rendered depth (§4.5.5 budget).
func subdomainBytes(subs []DomainDescriptor) int {
	bytes := 0
	for _, s := range subs {
		bytes += len(s.Path) + len(s.Name) + len(s.Description) + 16
		bytes += subdomainBytes(s.Subdomains)
	}
	return bytes
}

// renderedDepth returns the number of levels present in a rendered
// subdomain tree: 0 for an empty slice, 1 for a flat list of children
// with no nested subdomains, and so on. The §4.5.5 budget pass uses it to
// know how far the subtree can be compressed before only the immediate
// children remain.
func renderedDepth(subs []DomainDescriptor) int {
	max := 0
	for _, s := range subs {
		if d := 1 + renderedDepth(s.Subdomains); d > max {
			max = d
		}
	}
	return max
}

// truncateToDepth returns subs with nesting limited to d levels (the
// immediate children are level 1). Levels deeper than d have their child
// lists dropped. Used by the §4.5.5 budget pass to compress the rendered
// subtree depth without dropping the immediate children.
func truncateToDepth(subs []DomainDescriptor, d int) []DomainDescriptor {
	out := make([]DomainDescriptor, len(subs))
	for i, s := range subs {
		if d <= 1 {
			s.Subdomains = nil
		} else {
			s.Subdomains = truncateToDepth(s.Subdomains, d-1)
		}
		out[i] = s
	}
	return out
}

// §4.5.5 notable-selection source tags. featured marks an author-curated
// entry; signal marks every other entry (currently surfaced by domain
// enumeration ranking pending the §3.3 learn-from-usage signal source).
const (
	sourceFeatured = "featured"
	sourceSignal   = "signal"
)

// orderNotable surfaces featured IDs first (in author-supplied order), then
// the remaining notable artifacts, with any artifact matching a deprioritize
// glob ranked last (§4.5.5). Per §4.5.5 deduplication an artifact appearing in
// both featured and the rest keeps its featured position; featured always wins
// over deprioritize. Within the non-deprioritized "signal" tier the §3.3
// learn-from-usage ranking (usageRank, most-accessed first) orders the
// artifacts agents actually load ahead of the rest, which fall back to
// alphabetical ID order; this is the §12 "learn-from-usage reranking surfaces
// signal-based ordering" applied to the load_domain notable pool. Each entry
// is tagged with its §4.5.5 source: "featured" for a featured ID, "signal"
// otherwise.
func orderNotable(notable []ArtifactDescriptor, featured, deprioritize, usageRank []string) []ArtifactDescriptor {
	byID := map[string]ArtifactDescriptor{}
	for _, n := range notable {
		byID[n.ID] = n
	}
	out := make([]ArtifactDescriptor, 0, len(notable))
	used := map[string]bool{}
	for _, id := range featured {
		if d, ok := byID[id]; ok && !used[id] {
			d.Source = sourceFeatured
			out = append(out, d)
			used[id] = true
		}
	}
	// usagePos maps an artifact ID to its rank in the usage signal (lower is
	// more accessed); IDs absent from the signal sort after ranked ones.
	usagePos := make(map[string]int, len(usageRank))
	for i, id := range usageRank {
		if _, ok := usagePos[id]; !ok {
			usagePos[id] = i
		}
	}
	rest := make([]ArtifactDescriptor, 0, len(notable))
	low := make([]ArtifactDescriptor, 0)
	for _, n := range notable {
		if used[n.ID] {
			continue
		}
		n.Source = sourceSignal
		if len(deprioritize) > 0 && domainpkg.MatchAny(deprioritize, n.ID) {
			low = append(low, n)
			continue
		}
		rest = append(rest, n)
	}
	sort.Slice(rest, func(i, j int) bool { return lessByUsageThenID(rest[i].ID, rest[j].ID, usagePos) })
	sort.Slice(low, func(i, j int) bool { return low[i].ID < low[j].ID })
	out = append(out, rest...)
	return append(out, low...)
}

// lessByUsageThenID orders two artifact IDs by their §3.3 usage rank first
// (lower position = more accessed = earlier), with unranked IDs after ranked
// ones, then alphabetically. spec: §12.
func lessByUsageThenID(a, b string, usagePos map[string]int) bool {
	pa, oka := usagePos[a]
	pb, okb := usagePos[b]
	if oka != okb {
		return oka // a ranked, b not -> a first
	}
	if oka && pa != pb {
		return pa < pb
	}
	return a < b
}

// ----- SearchArtifacts ----------------------------------------------------

// SearchArtifactsOptions captures the §5 search_artifacts arguments.
type SearchArtifactsOptions struct {
	Query string
	Type  string
	Scope string
	Tags  []string
	TopK  int
	// SessionID carries the §7.6 session_id filter for session-consistent
	// retrieval. It is threaded through so search shares the load path's
	// session surface; latest resolution itself is applied at load time.
	SessionID string
	// IncludeDeprecated opts deprecated artifacts back into the
	// result set. Default search excludes them per §4.7.4.
	IncludeDeprecated bool
	// AsAdmin requests the §4.7.2 admin diagnostic override: the search
	// ignores per-layer visibility so an admin can enumerate artifacts in
	// layers their own identity cannot otherwise see. The caller must hold
	// the admin role; the override is itself audited via
	// admin.visibility_override.
	AsAdmin bool
	// AttestationOutcome, when set, matches only the artifacts whose latest
	// version the registry serves with that outcome: verified, failed, or
	// not_evaluated. Any other non-empty value is refused.
	//
	// Spec: §7.2 (Attestation outcome filter)
	AttestationOutcome string
}

// SearchResult is the common envelope for both search functions.
type SearchResult struct {
	Query        string
	TotalMatched int
	Results      []ArtifactDescriptor
	Domains      []DomainDescriptor
	// Degraded is true when vector search was configured but failed
	// (provider unreachable, embedder error) or unconfigured;
	// search returned BM25-only ranks. Consumers surface this so
	// callers know the result quality is lexical-only.
	Degraded bool
}

// SearchArtifacts runs the §5 search over manifests visible to id.
//
// When a vector store and embedder are configured (WithVectorSearch),
// the implementation runs BM25 + vector cosine in parallel and
// fuses the rankings via RRF (§4.7). Otherwise it falls back to
// BM25-only and sets SearchResult.Degraded=true.
func (r *Registry) SearchArtifacts(ctx context.Context, id layer.Identity, opts SearchArtifactsOptions) (*SearchResult, error) {
	// spec: §4.7.5 — log the read with the caller's resolved layer
	// composition and result size. Deferred so the size is captured on
	// the success path while the event still fires on every early return.
	ev := AuditEvent{
		Type:           "artifacts.searched",
		Caller:         callerOf(id),
		Context:        map[string]string{"query": opts.Query, "scope": opts.Scope, "type": opts.Type},
		ResolvedLayers: r.effectiveLayerComposition(ctx, id),
	}
	defer func() { r.emit(ctx, ev) }()
	// Spec: §4.7.6 — an over-long session_id is refused.
	if err := CheckSessionID(opts.SessionID); err != nil {
		return nil, err
	}
	if opts.TopK > 50 {
		return nil, fmt.Errorf("%w: top_k > 50", ErrInvalidArgument)
	}
	if opts.TopK <= 0 {
		opts.TopK = 10
	}
	if err := checkOutcomeFilter(opts.AttestationOutcome); err != nil {
		return nil, err
	}
	outcomes := r.outcomeReader(r.TenantFor(ctx))

	// spec: §4.7.2 — an admin diagnostic search overrides per-layer
	// visibility (audited inside the helper); otherwise it enumerates only
	// the caller's effective view. Spec: §4.6 (Same-ID copies) — each ID
	// contributes the rows of its serving layer alone.
	resolved, err := r.resolvedManifests(ctx, id, selection{asAdmin: opts.AsAdmin, target: opts.Query})
	if err != nil {
		return nil, err
	}
	visible := resolved.rows()
	// The §4.7.3 ranking signal filters edges by the whole view, which the
	// bridge filter below does not narrow.
	view := visible
	// §5: the MCP bridge's search matches no artifact whose latest version
	// is an mcp-server. The filter runs before ranking, so total_matched, the
	// page, the §8.1 results context, and the §8.7 search hits describe only
	// what the bridge receives.
	visible = bridgeView(ctx, visible)

	// spec: §4.7.6 — search ranks artifacts, so each canonical ID contributes
	// one document at its latest version. Without this collapse a stored
	// version history scores once per version: the returned list repeats the
	// same artifact, and total_matched counts versions the reranks below
	// (which key on the canonical ID) then dedupe away, so a caller reads a
	// remainder no filter can reach.
	//
	// The collapse runs before the filters, so each filter judges the version
	// `latest` resolves to, the one load_artifact serves for the same ID.
	// Filtering first let an older version stand in for an artifact whose
	// latest version a filter excludes: a direct-only latest surfaced its
	// indexed predecessor, and a tag the latest version dropped still matched
	// through the history.
	latest := dedupeLatest(visible)

	filtered := latest[:0:0]
	for _, m := range latest {
		if opts.Type != "" && m.Type != opts.Type {
			continue
		}
		if opts.Scope != "" && !inPrefix(m.ArtifactID, opts.Scope) {
			continue
		}
		if !tagsMatch(m.Tags, opts.Tags) {
			continue
		}
		// §4.7.4 lifecycle: deprecated artifacts are excluded from
		// default search results. Callers can opt in via
		// IncludeDeprecated when surfacing audit / migration views.
		if m.Deprecated && !opts.IncludeDeprecated {
			continue
		}
		// §4.3 / §4.5.3 search_visibility: a direct-only artifact does
		// not appear in search_artifacts results; it stays reachable
		// via load_artifact for a caller that knows its ID.
		if m.SearchVisibility == string(manifest.SearchVisibilityDirectOnly) {
			continue
		}
		// §7.2: the attestation outcome filter judges the outcome the
		// registry serves for the latest version, among the artifacts the
		// caller can see, before ranking and the top_k cut, so total_matched
		// counts only the artifacts that pass it.
		if opts.AttestationOutcome != "" {
			name, err := outcomes.outcomeName(ctx, m)
			if err != nil {
				return nil, err
			}
			if name != opts.AttestationOutcome {
				continue
			}
		}
		filtered = append(filtered, m)
	}

	// Lexical: BM25 over manifest text. Empty query returns matched
	// records with score 0 (alphabetical by id). The name and when_to_use
	// BM25 reads are resolved from the row bytes when the store does not
	// return them.
	if opts.Query != "" {
		for i := range filtered {
			filtered[i] = r.withProjectionFields(filtered[i])
		}
	}
	scored := scoreBM25(filtered, opts.Query)
	totalMatched := len(scored)

	// Vector: when configured + non-empty query, compute query
	// embedding, fetch top-K nearest by cosine, and RRF-fuse with the
	// BM25 ranks. Failures degrade to BM25-only without erroring. The
	// embedder may be nil when the backend self-embeds (§13.12).
	active := r.vectorSearchActive()
	degraded := !active
	if active && opts.Query != "" {
		vecRanks, vecErr := r.vectorRanks(ctx, opts.Query, filtered, visible, opts.TopK)
		if vecErr != nil {
			degraded = true
		} else if len(vecRanks) > 0 {
			lexIDs := scoredIDs(scored)
			fused := RRFFuse(lexIDs, vecRanks)
			scored = reorderScored(scored, latestByID(filtered), fused)
			// §5 total_matched reflects the true match count. Hybrid
			// retrieval matches an artifact when BM25 or the vector ranker
			// surfaces it, so the count is the size of the fused union, not
			// the BM25-only subset. reorderScored materializes every fused
			// ID (including vector-only hits with no query-term overlap), so
			// len(scored) is the union size here. The usage and dependency
			// reranks below only reorder this set, so the count is final.
			totalMatched = len(scored)
		}
	}

	// §12 learn-from-usage reranking: blend the access-frequency signal into
	// the ranked order so artifacts agents actually load rise above
	// equally-relevant but unused ones. Applied after lexical/vector fusion
	// and only for a non-empty query (an empty-query browse stays the
	// deterministic alphabetical listing of §4.7). The usage ranking is
	// restricted to the current result IDs so it reorders matches without
	// injecting non-matching artifacts.
	if opts.Query != "" && len(scored) > 1 {
		curIDs := scoredIDs(scored)
		refs := make([]usageRef, len(scored))
		for i, sc := range scored {
			refs[i] = usageRef{id: sc.rec.ArtifactID, layer: sc.rec.Layer}
		}
		if usageRank := r.usageRanking(ctx, refs); len(usageRank) > 0 {
			fused := RRFFuse(curIDs, usageRank)
			scored = reorderScored(scored, latestByID(filtered), fused)
		}
	}

	// §4.7.3 search ranking signal: frequently-depended-on artifacts surface
	// higher. Blend the reverse-dependency in-degree into the ranked order,
	// restricted to the current result IDs (like the usage rerank) so it
	// reorders matches without injecting non-matching artifacts. The
	// in-degree counts only the edges whose recording layer serves their
	// source in the view this search read. Empty-query browse keeps the
	// deterministic §4.7 listing.
	if opts.Query != "" && len(scored) > 1 {
		curIDs := scoredIDs(scored)
		if depRank := r.dependencyRanking(ctx, curIDs, view); len(depRank) > 0 {
			fused := RRFFuse(curIDs, depRank)
			scored = reorderScored(scored, latestByID(filtered), fused)
		}
	}

	res := &SearchResult{
		Query:        opts.Query,
		TotalMatched: totalMatched,
		Degraded:     degraded,
	}
	if len(scored) > opts.TopK {
		scored = scored[:opts.TopK]
	}
	res.Results = make([]ArtifactDescriptor, 0, len(scored))
	for _, sc := range scored {
		d := descriptorOf(sc.rec)
		d.Score = sc.score
		// spec: §4.7.4 — surface the sensitivity label in search results.
		d.Sensitivity = sc.rec.Sensitivity
		// spec: §7.2 — each result carries the served outcome of its version.
		if d.AttestationOutcome, err = outcomes.served(ctx, sc.rec); err != nil {
			return nil, err
		}
		res.Results = append(res.Results, d)
	}
	ev.ResultSize = len(res.Results)
	// Spec: §8.7 — a search whose X-Podium-Client purpose is preview counts
	// no search hit; its event carries the purpose in caller.client.
	r.recordSearchUsage(ctx, &ev, opts.Query != "" && !searchPreviewFrom(ctx), scored)
	return res, nil
}

// searchResultRef is one entry of the §8.1 artifacts.searched results member.
type searchResultRef struct {
	ArtifactID string `json:"artifact_id"`
	Layer      string `json:"layer"`
}

// recordSearchUsage records a search's returned artifacts in the audit
// event's results member and, when countHits is set, counts a §8.7 search hit
// for each of the first usageSearchHitDepth results. The caller clears
// countHits for an empty query, which lists the catalog rather than searching
// it, and for a preview search.
//
// Spec: §8.1, §8.7
func (r *Registry) recordSearchUsage(ctx context.Context, ev *AuditEvent, countHits bool, returned []scoredRecord) {
	if len(returned) == 0 {
		return
	}
	refs := make([]searchResultRef, len(returned))
	for i, sc := range returned {
		refs[i] = searchResultRef{ArtifactID: sc.rec.ArtifactID, Layer: sc.rec.Layer}
	}
	if b, err := json.Marshal(refs); err == nil {
		ev.Context["results"] = string(b)
	}
	if !countHits {
		return
	}
	tenant := r.TenantFor(ctx)
	for i, ref := range refs {
		if i == usageSearchHitDepth {
			break
		}
		r.usageCounts.recordSearchHit(ctx, tenant, ref.Layer, ref.ArtifactID)
	}
}

// vectorRanks embeds the query and returns the top-K nearest artifact IDs
// from the vector store, restricted to the candidate IDs so a leaked vector
// outside the caller's view never surfaces. servable is the listing the
// candidates came from, the rows of each ID's serving layer: a match is kept
// only when its (Layer, ArtifactID, Version) names such a row, so the vector
// of a row the §4.1 removed-type rule or the §4.6 no-inheritance rule
// retires, which the index still holds, never returns or ranks its ID, and
// neither does the vector of a copy that another of the caller's layers
// overrides. The vector of an older servable version of the serving copy
// still surfaces its ID.
//
// The query itself is restricted to the layers the candidates belong to, so
// the backend selects the nearest rows among the layers the caller can see,
// and a row of a hidden layer neither surfaces nor takes the place of a
// visible match in the window (§4.7).
//
// Spec: §4.1, §4.6, §4.7
func (r *Registry) vectorRanks(ctx context.Context, query string, candidates, servable []store.ManifestRecord, topK int) ([]string, error) {
	candidateIDs := map[string]bool{}
	var layers []string
	seenLayer := map[string]bool{}
	for _, c := range candidates {
		candidateIDs[c.ArtifactID] = true
		if !seenLayer[c.Layer] {
			seenLayer[c.Layer] = true
			layers = append(layers, c.Layer)
		}
	}
	type rowKey struct{ layer, id, version string }
	servableKeys := make(map[rowKey]bool, len(servable))
	for _, m := range servable {
		servableKeys[rowKey{m.Layer, m.ArtifactID, m.Version}] = true
	}
	return r.nearestKeys(ctx, query, vector.Layers(layers...), min(topK, len(candidateIDs)), func(m vector.Match) (string, bool) {
		// §3.2: domain projection vectors share this index under a
		// reserved version (DomainVectorVersion). Skip them so an
		// artifact search never returns a domain.
		if IsDomainVectorVersion(m.Version) {
			return "", false
		}
		return m.ArtifactID, candidateIDs[m.ArtifactID] && servableKeys[rowKey{m.Layer, m.ArtifactID, m.Version}]
	})
}

// scoredIDs flattens a BM25 score list to artifact IDs in rank order.
func scoredIDs(scored []scoredRecord) []string {
	out := make([]string, len(scored))
	for i, sc := range scored {
		out[i] = sc.rec.ArtifactID
	}
	return out
}

// reorderScored reorders the BM25 score slice to match the order of
// fused IDs. A fused ID that BM25 scored keeps its lexical score; a
// fused ID that only the vector ranker found (semantically related but
// with no query-term overlap, so absent from scored) is materialized
// from the candidate set with score 0. Without this, the embeddings
// half of hybrid retrieval could only reorder lexical hits and never
// surface a new candidate, defeating the point of fusing vectors in
// (§3.2 Layer 2). candidates maps each visible artifact ID to
// its latest record.
func reorderScored(scored []scoredRecord, candidates map[string]store.ManifestRecord, fused []string) []scoredRecord {
	byID := map[string]scoredRecord{}
	for _, sc := range scored {
		byID[sc.rec.ArtifactID] = sc
	}
	out := make([]scoredRecord, 0, len(fused))
	for _, id := range fused {
		if sc, ok := byID[id]; ok {
			out = append(out, sc)
			continue
		}
		if rec, ok := candidates[id]; ok {
			out = append(out, scoredRecord{rec: rec})
		}
	}
	return out
}

// ----- LoadArtifact -------------------------------------------------------

// LoadArtifactResult bundles the manifest body and resources for the
// requested artifact (§5).
type LoadArtifactResult struct {
	ID           string
	Type         string
	Version      string
	ContentHash  string
	ManifestBody string
	Frontmatter  []byte
	// SkillRaw is the verbatim SKILL.md for a type: skill artifact (§4.3.4),
	// surfaced so server-source delivery reproduces the authored skill file
	// byte-for-byte (§11 filesystem ↔ server equivalence). Empty for
	// non-skills.
	SkillRaw []byte
	Layer    string
	// Resources are the §4.4 bundled resources for the artifact,
	// resolved from the persisted manifest record (§7.2 data plane) and
	// bound to their bytes by §13.4 admission. A resource the record
	// holds inline carries its bytes at any size; an object-held one
	// carries a content-hash reference the HTTP layer presigns or reads.
	// Nil when the package bundles no resources.
	Resources   []store.ResourceRef
	Sensitivity string
	// Deprecated reports whether the resolved manifest was marked
	// deprecated at ingest. Per §4.7.4 the registry continues to
	// serve deprecated artifacts but surfaces a warning.
	Deprecated bool
	// ReplacedBy carries the §4.7.4 upgrade target when the artifact's
	// manifest names one, whether or not the artifact is deprecated. Empty
	// when not set.
	ReplacedBy string
	// DeprecationWarning is the human-readable warning the registry
	// emits when serving a deprecated artifact, per §4.7.4. Empty
	// when the artifact is live.
	DeprecationWarning string
	// ArtifactRevision is the resolved record's stored ingest time, written by
	// version.FormatArtifactRevision. It is the served record's own value
	// rather than a maximum over the caller's candidate versions, because such
	// a maximum depends on the caller's view and can disclose a version a load
	// scope withholds. The §4.7.10 delivery record frames it, and podium-mcp
	// compares it with its revision mark on a latest resolution. Every load
	// path sets it: content hash, session pin, latest, pinned version, and
	// revalidation.
	//
	// Spec: §4.7.10, §4.7.6.
	ArtifactRevision string
	// PackageDigest is the §4.7.6 package digest the registry stores for the
	// served version, empty when it stores none. The registry asserts it, and
	// it is no field of the §4.7.10 delivery record.
	//
	// Spec: §7.2, §13.4.
	PackageDigest string
	// ContentDigest is the content digest a version 3 §4.7.10 delivery
	// record frames: "sha384:" followed by the SHA-384 digest of the
	// admitted §4.7.6 serialization. ResourceDigests maps each bundled
	// resource's path to its resource content digest. §13.4 admission
	// computes both from the bytes it read for this load, and the registry
	// stores neither, so a revalidation result, which is answered without
	// admission and serves no record, carries neither.
	//
	// Spec: §4.7.10, §13.4.
	ContentDigest   string
	ResourceDigests map[string]string
	// AdmittedInline holds, keyed by path, the bodies §13.4 admission read
	// and bound for the object-held resources at or below
	// objectstore.InlineCutoff, which the HTTP layer delivers inline from
	// these bytes rather than from a second object read. A revalidation
	// result serves no body and carries none.
	//
	// Spec: §7.2 (data plane), §13.4.
	AdmittedInline map[string][]byte
	// Attestations and AttestationOutcome are the §7.2 attestation members:
	// the links of the served version and the outcome the registry serves
	// for it, nil for not_evaluated. The registry asserts both, and neither is
	// a field of the §4.7.10 delivery record.
	//
	// Spec: §7.2 (Attestation members)
	Attestations       []AttestationReference
	AttestationOutcome *ServedOutcome
	// Overrides is the §7.2 overrides member: the layers below the serving
	// layer in the caller's resolution order that hold a servable row of the
	// ID, highest first. It is nil when no layer is overridden and on every
	// load that names a layer.
	//
	// Spec: §4.6 (Same-ID copies), §7.2 (Other response members)
	Overrides []string
	// ProvenanceUnavailable marks a revalidation result whose attestation
	// members could not be read, which has no entity tag, so it is never
	// answered with 304.
	ProvenanceUnavailable bool
}

// LoadArtifactOptions captures §5 arguments. Empty Version means
// "latest" per §4.7.6.
type LoadArtifactOptions struct {
	Version string
	// Layer names the layer whose copy the load reads, a §4.6 layer-qualified
	// read: the version resolves over that layer's servable rows alone, and a
	// layer that does not exist, that the caller cannot see, or that holds no
	// servable row of the ID meeting the pin answers ErrNotFound alike. Empty
	// reads the copy of the caller's serving layer.
	Layer string
	// SessionID enables consistent latest resolution within a session
	// (§4.7.6). The first latest lookup within a session is recorded
	// and reused for all subsequent same-id lookups in the session. A load
	// that names a Layer neither reuses nor records the session's pin.
	SessionID string
	// AsAdmin requests the §4.7.2 admin diagnostic override: the read
	// ignores per-layer visibility so an admin can inspect an artifact in
	// a layer their own identity cannot otherwise see. The caller must hold
	// the admin role (resolvedManifests re-checks); the override is
	// itself audited via admin.visibility_override.
	AsAdmin bool
	// Revalidate, when set, is consulted after the §6.3.1 load-scope check
	// with a result built from the resolved row that carries its ID, version,
	// content hash, and layer and no content. When it returns true the load
	// is answered with that result and without §13.4 stored-row admission,
	// which is how a HEAD and a conditional GET whose validator matches are
	// answered. A nil Revalidate admits every load.
	Revalidate func(res *LoadArtifactResult) bool
}

// LoadArtifact returns the resolved row's manifest body and frontmatter as
// admitted under §13.4. Manifests do not inherit (§4.6), so there is no parent
// to fetch.
func (r *Registry) LoadArtifact(ctx context.Context, id layer.Identity, artifactID string, opts LoadArtifactOptions) (res *LoadArtifactResult, err error) {
	// spec: §4.7.5 — log the read with resolved layer composition and
	// result size. Deferred over a named return so a resolved artifact
	// records size 1 across every resolution path (latest, exact, hash,
	// session pin) while a not-found/denied call still logs at size 0.
	ev := AuditEvent{
		Type:           "artifact.loaded",
		Caller:         callerOf(id),
		Target:         artifactID,
		Context:        map[string]string{"version": opts.Version},
		ResolvedLayers: r.effectiveLayerComposition(ctx, id),
	}
	defer func() {
		// Spec: §8.1 (Usage in audit events) — a load that names a layer
		// records the named layer beside the serving one. The value is the
		// caller's own request, so it reads the same whether the layer
		// exists, is hidden, or serves the ID.
		if opts.Layer != "" {
			ev.Context["requested_layer"] = opts.Layer
		}
		if res != nil {
			ev.ResultSize = 1
			// §8.7 usage counts: a resolved load counts under the layer
			// that serves it, and the count is also the §3.3
			// learn-from-usage signal. Recorded only on success so denied
			// and not-found calls do not inflate it.
			r.usageCounts.recordLoad(ctx, r.TenantFor(ctx), res.Layer, res.ID)
		}
		// Spec: §13.8 (Metric content), §8.1 — every not-found answer is
		// observed and audited alike, whether the ID is missing, hidden,
		// out of scope, retired, or refused to the bridge: one
		// visibility.denied record with no field that tells the cases apart.
		// Emitting it only for an ID that exists would add a record, and so
		// move the audit delivery series and the audit volume, exactly when
		// a hidden ID exists.
		if errors.Is(err, ErrNotFound) {
			if r.notFoundObserver != nil {
				r.notFoundObserver()
			}
			r.emit(ctx, AuditEvent{Type: "visibility.denied", Caller: callerOf(id), Target: artifactID})
		}
		r.emit(ctx, ev)
	}()
	// Spec: §4.7.6 — an over-long session_id is refused before anything is
	// resolved or recorded.
	if err := CheckSessionID(opts.SessionID); err != nil {
		return nil, err
	}
	// Spec: §4.6 (What a caller learns about other layers), §4.7.6 — a pin
	// that is none of the pin forms is refused before anything is resolved,
	// so the refusal is the same whether the ID exists, is hidden, or is held
	// by the layer a qualified load names.
	pin, err := version.ParsePin(opts.Version)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidArgument, err)
	}
	// Spec: §4.7.6, §13.12 (Evaluation) — under cnsa2 a sha256: content pin
	// is refused before anything is resolved, unless content-pin is excepted.
	if err := refuseContentPin(pin); err != nil {
		return nil, err
	}
	copies, err := r.loadCopies(ctx, id, artifactID, opts)
	if err != nil {
		return nil, err
	}
	if len(copies.ids) == 0 {
		return nil, missingArtifact(artifactID)
	}
	// §6.3.1 fine-grained scopes: a load grant (with any "@version" pin)
	// must cover the resolved record, otherwise the load is outside the
	// caller's scope surface. assemble gates every successful resolution
	// path through this check and mirrors the visibility-denial response
	// so it does not leak that a version the caller may not load exists.
	scopes := layer.ParseScopes(id.Scopes)
	// newestDeprecated is the most recently ingested version of the layer the
	// load resolves in when it is deprecated and the load is a `latest`
	// lookup; assemble then warns on every other version it serves (§4.7.4).
	// Nil otherwise.
	var newestDeprecated *store.ManifestRecord
	// overrides is the §7.2 overrides member of the load: the layers below
	// the layer that serves it that hold a copy of the ID, nil for a load
	// that names a layer.
	var overrides []string
	lifecycle := func(res *LoadArtifactResult) *LoadArtifactResult {
		if newestDeprecated != nil && res.Version != newestDeprecated.Version {
			return withNewerDeprecation(res, *newestDeprecated)
		}
		return res
	}
	assemble := func(rec store.ManifestRecord) (*LoadArtifactResult, error) {
		// §5: the MCP bridge loads no mcp-server record. The check runs on
		// the resolved record, so a pin to an earlier version of another type
		// still loads, and the refusal reads as a load of an ID that does not
		// exist: the same registry.not_found message, a read event of result
		// size 0, and no §8.7 load count.
		if bridgeRefuses(ctx, rec) {
			return nil, missingArtifact(artifactID)
		}
		if scopes.Active() && !scopes.AllowsLoad(artifactID, rec.Version) {
			return nil, missingArtifact(artifactID)
		}
		// §8.2 manifest-declared redaction + §4.7.5 read-event context:
		// record the resolved version/content_hash/layer and carry the
		// manifest's audit_redact key set so the audit adapter masks any
		// named eligible key before the event lands in a sink. This is
		// the read-side counterpart of the ingest publish event, which
		// already redacts these same keys.
		readContext := map[string]string{
			"version":      rec.Version,
			"content_hash": rec.ContentHash,
			"layer":        rec.Layer,
		}
		if opts.Revalidate != nil {
			// The revalidation result carries the deprecation warning so the
			// callback can decline a 304 for a load that warns (§7.2), and
			// overrides, which the entity tag covers.
			unadmitted := lifecycle(r.revalidationResult(ctx, rec))
			unadmitted.Overrides = overrides
			if opts.Revalidate(unadmitted) {
				// Spec: §13.4 — a revalidation returns no content and is
				// answered from the resolved row without admission, so the
				// key set comes from the row's own directive.
				ev.Context = readContext
				ev.RedactKeys = r.revalidationRedactKeys(rec)
				return unadmitted, nil
			}
		}
		res, served, err := r.assembleResult(ctx, rec)
		if err == nil {
			res = lifecycle(res)
			res.Overrides = overrides
			ev.Context = readContext
			// The served record carries the admitted audit_redact key set:
			// admission derives it from the row's bytes.
			redactKeys := served.AuditRedact
			// Surface the author-named sensitive frontmatter fields (e.g.
			// bank_account, ssn) into the read-event context so the directive
			// has a concrete target. The audit emitter masks every RedactKeys
			// entry, so these values reach the sink only as [redacted].
			for k, v := range manifest.FrontmatterFields(served.Frontmatter, redactKeys) {
				if _, exists := ev.Context[k]; !exists {
					ev.Context[k] = v
				}
			}
			ev.RedactKeys = redactKeys
		}
		return res, err
	}
	// resolveIn prepares a load that layerID serves from rows, the layer's
	// copy of the ID: the overrides member and, for a `latest` lookup, the
	// deprecation of the layer's newest version.
	resolveIn := func(layerID string, rows []store.ManifestRecord) {
		overrides = copies.overrides(artifactID, layerID)
		if pin.Kind != version.PinLatest {
			return
		}
		if newestDeprecated = newestIfDeprecated(rows); newestDeprecated != nil {
			newestDeprecated.ReplacedBy = r.admittedReplacedBy(ctx, *newestDeprecated)
		}
	}

	// §4.7.6 session-consistent latest: the first latest lookup within a
	// session records the serving layer and the version it resolved, and a
	// later same-id lookup in the session serves that pair while its layer
	// is in the caller's view and its row is servable, even when another
	// layer of the view now serves the ID or a newer version was ingested.
	// The pin is keyed by tenant and caller as well; assemble applies the
	// scope and bridge checks to it as to any resolution.
	//
	// Spec: §4.7.6, §7.6.2 — a load that names a layer resolves within that
	// layer and neither reuses nor records the session's pin.
	sessionPin := r.sessionKeyFor(ctx, id, opts.SessionID, artifactID)
	sessionLatest := pin.Kind == version.PinLatest && opts.SessionID != "" && opts.Layer == ""
	if sessionLatest {
		if pinned, ok := r.lookupSessionPin(sessionPin); ok {
			if rows, ok := copies.copyIn(artifactID, pinned.layer); ok {
				if rec, ok := rowOfVersion(rows, pinned.version); ok {
					resolveIn(pinned.layer, rows)
					return assemble(rec)
				}
			}
		}
	}

	// Spec: §4.6 (Same-ID copies), §4.7.6 (Resolution within one layer) —
	// the version resolves over the serving layer's rows alone, so a pin
	// that layer cannot meet is not found whatever another layer holds.
	serving := copies.copies[artifactID][0]
	resolveIn(serving.layer, serving.rows)
	if pin.Kind == version.PinContentHash {
		// Spec: §4.7.6 — the pin's digits compare in lowercase, as every
		// stored content_hash is written.
		if c, ok := contentPinMatch(serving.rows, pin.ContentHash()); ok {
			return assemble(c)
		}
		if opts.Layer != "" {
			return nil, missingArtifact(artifactID)
		}
		return nil, fmt.Errorf("%w: no version with content hash %s", ErrNotFound, pin.ContentHash())
	}
	if pin.Kind == version.PinContentDigest {
		c, ok, err := r.contentDigestPinMatch(ctx, serving.rows, pin.ContentDigest())
		switch {
		case err != nil:
			return nil, err
		case ok:
			return assemble(c)
		case opts.Layer != "":
			return nil, missingArtifact(artifactID)
		}
		return nil, fmt.Errorf("%w: no version with content digest %s", ErrNotFound, pin.ContentDigest())
	}
	versions := make([]string, 0, len(serving.rows))
	for _, c := range serving.rows {
		versions = append(versions, c.Version)
	}
	var resolved string
	if pin.Kind == version.PinLatest {
		// §4.7.6 — `latest` is the most recently ingested non-deprecated
		// version of the serving layer, ordered by ingest time with ties
		// broken by higher semver, so a backported fix ingested after a newer
		// major line still wins. Every version of the layer is a candidate
		// when each is deprecated, so callers still get bytes (with the
		// deprecation warning).
		cands := make([]version.Candidate, 0, len(serving.rows))
		for _, c := range serving.rows {
			if !c.Deprecated {
				cands = append(cands, version.Candidate{Version: c.Version, IngestedAt: c.IngestedAt})
			}
		}
		if len(cands) == 0 {
			for _, c := range serving.rows {
				cands = append(cands, version.Candidate{Version: c.Version, IngestedAt: c.IngestedAt})
			}
		}
		resolved, err = version.ResolveLatest(cands)
	} else {
		resolved, err = version.Resolve(pin, versions)
	}
	if err != nil {
		if opts.Layer != "" {
			return nil, missingArtifact(artifactID)
		}
		return nil, fmt.Errorf("%w: %v", ErrNotFound, err)
	}
	rec, _ := rowOfVersion(serving.rows, resolved)
	// §5: a load the bridge filter refuses resolves nothing, as a load of an
	// ID that does not exist, so it leaves no session pin; a later ingest of
	// another type is then the session's latest.
	if sessionLatest && !bridgeRefuses(ctx, rec) {
		r.recordSessionPin(sessionPin, sessionCopy{layer: rec.Layer, version: rec.Version})
	}
	return assemble(rec)
}

// missingArtifact is the answer of a load of an ID that does not exist, which
// every load that must not tell its case apart gives: a hidden or out-of-scope
// ID, a record refused to the bridge, and each layer-qualified load that
// resolves nothing. A qualified load of a layer that does not exist, is not
// visible, or is soft-deleted reads as a missing ID, so a visible layer that
// holds the ID and no version meeting the pin answers with the same message;
// a message that named the pin would tell those cases apart.
//
// Spec: §4.6 (Layer-qualified reads)
func missingArtifact(artifactID string) error {
	return fmt.Errorf("%w: artifact %s", ErrNotFound, artifactID)
}

// rowOfVersion returns the row of rows, one layer's copy of an ID, that holds
// ver. A layer holds each version of an ID once.
func rowOfVersion(rows []store.ManifestRecord, ver string) (store.ManifestRecord, bool) {
	for _, m := range rows {
		if m.Version == ver {
			return m, true
		}
	}
	return store.ManifestRecord{}, false
}

// loadCopies returns the copies of artifactID that a load resolves over,
// narrowed by the caller's read scope. A load that names no layer reads the
// caller's resolved view of the ID: every visible layer's copy, or every
// layer's under the §4.7.2 admin diagnostic override, in the caller's
// resolution order. A load that names a layer reads that layer's copy alone,
// which overrides no layer.
//
// Spec: §4.6 (Same-ID copies, Layer-qualified reads), §4.7.2
func (r *Registry) loadCopies(ctx context.Context, id layer.Identity, artifactID string, opts LoadArtifactOptions) (resolution, error) {
	if opts.Layer == "" {
		// spec: §4.7.2 — an admin diagnostic load overrides per-layer
		// visibility (the override is itself audited inside the helper);
		// otherwise the read sees only the caller's effective view.
		return r.resolvedManifests(ctx, id, selection{artifactID: artifactID, asAdmin: opts.AsAdmin, target: artifactID})
	}
	rows, err := r.layerCandidates(ctx, id, artifactID, opts.Layer, opts.AsAdmin)
	if err != nil || len(rows) == 0 {
		return resolution{}, err
	}
	return resolution{
		ids:    []string{artifactID},
		copies: map[string][]layerCopy{artifactID: {{layer: opts.Layer, rows: rows}}},
	}, nil
}

// layerCandidates returns the servable rows of artifactID in layerID for a
// layer-qualified load, narrowed by the caller's read scope. It reads the key
// range of layerID only after it has found the layer in the caller's view, so
// a layer that does not exist and a layer the caller cannot see both return
// no row and read no row, and the load answers both as a missing ID. Under the
// §4.7.2 admin diagnostic override every layer is in the view, and the
// override is audited before any row is read. The caller chose the copy, so
// no other layer's rows take part.
//
// Spec: §4.6 (Layer-qualified reads), §4.7.2
func (r *Registry) layerCandidates(ctx context.Context, id layer.Identity, artifactID, layerID string, asAdmin bool) ([]store.ManifestRecord, error) {
	if asAdmin {
		if err := r.authorizeVisibilityOverride(ctx, id, artifactID); err != nil {
			return nil, err
		}
	} else if !r.layerInView(ctx, id, layerID) {
		return nil, nil
	}
	rows, err := r.store.ListManifestsInLayers(ctx, r.TenantFor(ctx), []string{layerID}, artifactID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return applyReadScope(r.servableRows(ctx, rows), layer.ParseScopes(id.Scopes)), nil
}

// layerInView reports whether layerID is a layer of the caller's view. A §4.6
// bypass view, and a registry whose store keeps no layer rows, admit every
// layer, as callerView does; otherwise the layer must be one of the caller's
// effective layers.
//
// Spec: §4.6
func (r *Registry) layerInView(ctx context.Context, id layer.Identity, layerID string) bool {
	resolved := r.resolveLayers(ctx)
	if id.IsPublic || r.unfiltered(resolved) {
		return true
	}
	for _, l := range layer.EffectiveLayersWith(resolved, id, r.groupsFor(ctx)) {
		if l.ID == layerID {
			return true
		}
	}
	return false
}

// lookupSessionPin returns the layer and version the caller's session
// previously resolved to for the artifact k names, if any.
func (r *Registry) lookupSessionPin(k sessionKey) (sessionCopy, bool) {
	return r.sessions.lookup(k)
}

// recordSessionPin remembers the layer and version the caller's session
// resolved to so later calls see the same answer (§4.7.6).
func (r *Registry) recordSessionPin(k sessionKey, c sessionCopy) {
	r.sessions.record(k, c)
}

// assembleResult turns one manifest record into a LoadArtifactResult. It
// admits the record first (§13.4) and serves the admitted row: manifests do
// not inherit (§4.6), so no other row contributes to the result. It also
// returns the record the caller was served. The §8.2 read emitter needs the
// served frontmatter and the served audit_redact directive, and
// LoadArtifactResult is a client-facing type that carries neither the
// directive nor any internal field, so the record travels beside the result
// rather than widening the wire contract.
func (r *Registry) assembleResult(ctx context.Context, rec store.ManifestRecord) (*LoadArtifactResult, store.ManifestRecord, error) {
	served, digests, err := r.admit(ctx, rec)
	if err != nil {
		return nil, store.ManifestRecord{}, err
	}
	// Spec: §4.3.4, §4.7.10 — a plain skill is served the synthesized
	// ARTIFACT.md.
	if served.Frontmatter, err = servedFrontmatter(served); err != nil {
		return nil, store.ManifestRecord{}, err
	}
	res := withDeprecationWarning(resultFromRecord(served))
	// Spec: §4.7.10 — the SHA-384 values of the admitted bytes, which a
	// version 3 record frames.
	res.ContentDigest, res.ResourceDigests = digests.content, digests.resources
	res.AdmittedInline = digests.inline
	// Spec: §4.7.10 — the revision is the resolved row's ingest time.
	res.ArtifactRevision = version.FormatArtifactRevision(rec.IngestedAt)
	// Spec: §7.2 (Attestation members) — the provenance of the served
	// version, outside the delivery record.
	if err := r.attachProvenance(ctx, res, rec); err != nil {
		return nil, store.ManifestRecord{}, err
	}
	return res, served, nil
}

// admittedReplacedBy returns the upgrade target of a deprecated row.
//
// Spec: §4.7.4, §13.4 — no store keeps replaced_by; admission derives it from
// the row's bytes, §4.3.4 SKILL.md metadata included. The upgrade target
// reaches agents, so it is read from the admitted row alone, and a row
// admission refuses warns with no target.
func (r *Registry) admittedReplacedBy(ctx context.Context, rec store.ManifestRecord) string {
	admitted, _, err := r.admit(ctx, rec)
	if err != nil {
		return ""
	}
	return admitted.ReplacedBy
}

// revalidationResult is the result a revalidation is answered with: the
// resolved row's coordinates, validator, and §4.7.4 lifecycle signal, and no
// content. The row is not admitted for the result, except that a deprecated
// row is admitted for its upgrade target, so the warning carries the same
// text a full load returns.
//
// Spec: §7.2 (Deprecation members), §4.7.4, §13.4
func (r *Registry) revalidationResult(ctx context.Context, rec store.ManifestRecord) *LoadArtifactResult {
	if rec.Deprecated {
		rec.ReplacedBy = r.admittedReplacedBy(ctx, rec)
	}
	res := withDeprecationWarning(&LoadArtifactResult{
		ID:          rec.ArtifactID,
		Version:     rec.Version,
		ContentHash: rec.ContentHash,
		Layer:       rec.Layer,
		Deprecated:  rec.Deprecated,
		ReplacedBy:  rec.ReplacedBy,
		// Spec: §4.7.10 — a revalidation answers the same delivery record.
		ArtifactRevision: version.FormatArtifactRevision(rec.IngestedAt),
	})
	// Spec: §7.2 — the entity tag covers the attestation members, so a
	// revalidation reads them as a full load does. A read failure leaves the
	// result with no validator, and the full load reports the failure.
	if err := r.attachProvenance(ctx, res, rec); err != nil {
		res.ProvenanceUnavailable = true
	}
	return res
}

// parsedArtifact decodes a record's stored frontmatter into a
// manifest.Artifact. A record whose frontmatter is empty or does not parse
// yields its stored columns instead, including every field setManifestFields
// serves, so revalidationRedactKeys reads the same values admission leaves on
// such a row. On an admitted plain-skill row
// those columns already hold the values its SKILL.md states, because
// withAdmittedFields derived them from the admitted bytes.
//
// Spec: §13.4 — a plain-skill row is served from its admitted SKILL.md, and
// any other row whose manifest is empty or does not parse is served with its
// stored values.
func parsedArtifact(rec store.ManifestRecord) *manifest.Artifact {
	if a, err := manifest.ParseArtifact(rec.Frontmatter); err == nil && a != nil {
		return a
	}
	return &manifest.Artifact{
		Type:        manifest.ArtifactType(rec.Type),
		Version:     rec.Version,
		Description: rec.Description,
		Tags:        append([]string(nil), rec.Tags...),
		Sensitivity: manifest.Sensitivity(rec.Sensitivity),
		Deprecated:  rec.Deprecated,
		ReplacedBy:  rec.ReplacedBy,
		AuditRedact: append([]string(nil), rec.AuditRedact...),
	}
}

// callerOf renders the caller identity per §8.1. Public-mode (or
// anonymous) calls record "system:public" so SIEM filters can scope
// without parsing identity strings.
func callerOf(id layer.Identity) string {
	if id.IsPublic || !id.IsAuthenticated {
		return "system:public"
	}
	if id.Sub != "" {
		return id.Sub
	}
	return "system:public"
}

func resultFromRecord(rec store.ManifestRecord) *LoadArtifactResult {
	return &LoadArtifactResult{
		ID:           rec.ArtifactID,
		Type:         rec.Type,
		Version:      rec.Version,
		ContentHash:  rec.ContentHash,
		ManifestBody: string(rec.Body),
		Frontmatter:  rec.Frontmatter,
		SkillRaw:     rec.SkillRaw,
		Layer:        rec.Layer,
		Sensitivity:  rec.Sensitivity,
		Resources:    rec.Resources,
		Deprecated:   rec.Deprecated,
		ReplacedBy:   rec.ReplacedBy,
		// Spec: §7.2 — the stored digest, which frames the fields admission
		// resolved from the same bytes (§13.4).
		PackageDigest: rec.PackageDigest,
	}
}

// CanonicalManifestDoc returns the document whose body the §6.6 presigned
// manifest-body channel delivers when it exceeds the inline cutoff: the
// verbatim SKILL.md for a skill (§4.3.4), the ARTIFACT.md bytes otherwise.
func CanonicalManifestDoc(typ string, frontmatter, skillRaw []byte) []byte {
	if typ == string(manifest.TypeSkill) {
		return skillRaw
	}
	return frontmatter
}

// ManifestBodyKey is the object-store key for a presigned manifest body:
// the bare sha256 hex of the canonical document bytes. It mirrors the
// content-hash keying the §7.2 data plane uses for bundled resources, so an
// /objects/{key} fetch verifies and deduplicates identical bodies the same
// way.
func ManifestBodyKey(doc []byte) string {
	sum := sha256.Sum256(doc)
	return hex.EncodeToString(sum[:])
}

// ResolveResourceOwner returns the ID of a visible artifact that owns the
// object whose content hash is key (the bare hex digest, no "sha256:" prefix),
// and ok=false when the caller can see no such artifact. The §7.2 data-plane
// /objects/{key} route uses it to re-check visibility on every fetch so a
// caller who has lost access to every owner can no longer follow a
// previously-issued URL. Bytes are deduplicated by content hash across
// artifacts (§4.4), so any one visible owner authorizes the read.
//
// An artifact owns each resource it bundles and the §6.6 presigned manifest
// document it serves: the stored SKILL.md for a skill and the stored
// ARTIFACT.md otherwise. The candidates are the caller's servable rows, so a
// row the §4.1 removed-type rule or the §4.6 no-inheritance rule retires owns
// nothing. The candidates include the rows of a copy that another of the
// caller's layers overrides in a load without a layer (§4.6 Same-ID copies),
// because the caller loads that copy, and is handed its URLs, by naming its
// layer. Only documents above the inline cutoff are stored externally, so the
// hash is computed for those alone.
//
// asAdmin applies the §4.7.2 admin diagnostic override that the read which
// handed out the URL used: the caller must hold the admin role, the override
// is audited before any row is read, and the candidates are the tenant's
// servable rows of every layer, narrowed by the read scope, as an as_admin
// load reads them. A caller without the role owns nothing through it.
//
// Spec: §13.12 filesystem backend, §4.1, §4.6, §4.7.2.
func (r *Registry) ResolveResourceOwner(ctx context.Context, id layer.Identity, key string, asAdmin bool) (string, bool) {
	visible, err := r.ownerCandidates(ctx, id, key, asAdmin)
	if err != nil {
		return "", false
	}
	want := "sha256:" + key
	for _, m := range visible {
		for _, ref := range m.Resources {
			if ref.ContentHash == want {
				return m.ArtifactID, true
			}
		}
	}
	for _, m := range visible {
		doc := CanonicalManifestDoc(m.Type, m.Frontmatter, m.SkillRaw)
		if len(doc) <= objectstore.InlineCutoff || ManifestBodyKey(doc) != key {
			continue
		}
		return m.ArtifactID, true
	}
	return "", false
}

// ownerCandidates returns the rows ResolveResourceOwner searches for an owner
// of key: the caller's view, or under the admin override every servable row
// of the tenant within the caller's read scope.
func (r *Registry) ownerCandidates(ctx context.Context, id layer.Identity, key string, asAdmin bool) ([]store.ManifestRecord, error) {
	if !asAdmin {
		view, err := r.callerView(ctx, id)
		return view.rows, err
	}
	if err := r.authorizeVisibilityOverride(ctx, id, "sha256:"+key); err != nil {
		return nil, err
	}
	return r.overrideRows(ctx, id)
}

// newestIfDeprecated returns the most recently ingested of rows, one layer's
// copy of an ID, ties broken by the higher semver as `latest` breaks them,
// when that version is deprecated, and nil otherwise.
//
// Spec: §4.7.4, §4.7.6
func newestIfDeprecated(rows []store.ManifestRecord) *store.ManifestRecord {
	cands := make([]version.Candidate, 0, len(rows))
	for _, m := range rows {
		cands = append(cands, version.Candidate{Version: m.Version, IngestedAt: m.IngestedAt})
	}
	newest, err := version.ResolveLatest(cands)
	if err != nil {
		return nil
	}
	rec, ok := rowOfVersion(rows, newest)
	if !ok || !rec.Deprecated {
		return nil
	}
	return &rec
}

// withNewerDeprecation adds the §4.7.4 warning a `latest` load returns when
// it serves a version other than the newest visible one because that one is
// deprecated. The warning names the deprecated version and its replaced_by,
// and the result takes that upgrade target when the served version names
// none. A served version that is itself deprecated keeps its own warning.
//
// Spec: §4.7.4
func withNewerDeprecation(r *LoadArtifactResult, newest store.ManifestRecord) *LoadArtifactResult {
	if r == nil || r.Deprecated {
		return r
	}
	msg := "version " + newest.Version + " of " + newest.ArtifactID + " is deprecated"
	if newest.ReplacedBy != "" {
		msg += "; replaced_by " + newest.ReplacedBy
	}
	r.DeprecationWarning = msg + "; this load serves version " + r.Version
	if r.ReplacedBy == "" {
		r.ReplacedBy = newest.ReplacedBy
	}
	return r
}

// withDeprecationWarning fills in DeprecationWarning when the
// artifact is deprecated. Lifted out of resultFromRecord so
// callers can wrap their own constructed results.
func withDeprecationWarning(r *LoadArtifactResult) *LoadArtifactResult {
	if r == nil || !r.Deprecated {
		return r
	}
	if r.ReplacedBy != "" {
		r.DeprecationWarning = "artifact is deprecated; replaced_by " + r.ReplacedBy
	} else {
		r.DeprecationWarning = "artifact is deprecated"
	}
	return r
}

// ----- Visibility ---------------------------------------------------------

// callerView is what one read of the caller's view holds: rows, the servable
// rows of every layer in the view, overridden copies included, narrowed by
// the read scope; layers, the view's layers, which resolution orders;
// servable, every servable row of the tenant; and inView, which reports
// whether a layer is in the view.
type callerView struct {
	rows     []store.ManifestRecord
	layers   []layer.Layer
	servable []store.ManifestRecord
	inView   func(layerID string) bool
}

// callerView reads the caller's view from one listing of the tenant's rows. A
// §4.6 bypass view, and a registry whose store keeps no layer rows, hold
// every layer.
//
// Spec: §4.6, §6.3.1
func (r *Registry) callerView(ctx context.Context, id layer.Identity) (callerView, error) {
	all, err := r.store.ListManifests(ctx, r.TenantFor(ctx))
	if err != nil {
		return callerView{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	v := callerView{servable: r.servableRows(ctx, all)}
	// §6.3.1 fine-grained scopes intersect with layer visibility; the
	// smaller surface wins. A public-mode caller bypasses layer filtering
	// but a presented scope still narrows the read surface.
	scopes := layer.ParseScopes(id.Scopes)
	// spec: §4.6 — resolve the caller's layer list (admin + runtime-registered)
	// per request rather than from a static boot-time slice.
	resolved := r.resolveLayers(ctx)
	if id.IsPublic || r.unfiltered(resolved) {
		v.layers, v.inView = resolved, func(string) bool { return true }
		v.rows = applyReadScope(v.servable, scopes)
		return v, nil
	}
	v.layers = layer.EffectiveLayersWith(resolved, id, r.groupsFor(ctx))
	allowed := map[string]bool{}
	for _, l := range v.layers {
		allowed[l.ID] = true
	}
	v.inView = func(layerID string) bool { return allowed[layerID] }
	out := make([]store.ManifestRecord, 0, len(v.servable))
	for _, m := range v.servable {
		if allowed[m.Layer] {
			out = append(out, m)
		}
	}
	v.rows = applyReadScope(out, scopes)
	return v, nil
}

// authorizeVisibilityOverride admits a §4.7.2 admin diagnostic read of target
// and records admin.visibility_override before the read touches any row. A
// caller without the admin role is refused with the AdminAuthorize error.
//
// Spec: §4.7.2
func (r *Registry) authorizeVisibilityOverride(ctx context.Context, id layer.Identity, target string) error {
	if err := r.AdminAuthorize(ctx, id); err != nil {
		return err
	}
	r.emit(ctx, AuditEvent{
		Type:    "admin.visibility_override",
		Caller:  callerOf(id),
		Target:  target,
		Context: map[string]string{"override": "visibility"},
	})
	return nil
}

// applyReadScope narrows a visible-manifest set to the records the
// caller's OAuth read surface permits (§6.3.1). An inactive scope set is
// the identity transform.
func applyReadScope(in []store.ManifestRecord, scopes layer.ScopeSet) []store.ManifestRecord {
	if !scopes.Active() {
		return in
	}
	out := make([]store.ManifestRecord, 0, len(in))
	for _, m := range in {
		if scopes.AllowsRead(m.ArtifactID) {
			out = append(out, m)
		}
	}
	return out
}

// ----- helpers ------------------------------------------------------------

func descriptorOf(m store.ManifestRecord) ArtifactDescriptor {
	return ArtifactDescriptor{
		ID:          m.ArtifactID,
		Type:        m.Type,
		Version:     m.Version,
		Description: m.Description,
		Tags:        append([]string(nil), m.Tags...),
		// Spec: §5 — each search result and notable entry names the layer
		// of the row it describes.
		Layer: m.Layer,
		// spec: §5 / §7.6.1 — search_artifacts results carry the artifact's
		// frontmatter block for the read-CLI/SDK JSON schema ({..., frontmatter}).
		// Only the frontmatter metadata travels; the served bytes are the full
		// ARTIFACT.md source, so the prose body is split off and dropped here
		// because the body stays at the registry until load_artifact.
		Frontmatter: descriptorFrontmatter(m),
	}
}

// descriptorFrontmatter returns the frontmatter block of the document a load
// of m serves, so a plain skill's descriptor carries its synthesized block as
// a both-files skill's carries its authored one (§7.6.1). Search is served
// without admission (§13.4), and plainSkillRow reads no unhashed column, so
// the descriptor applies the predicate a load applies. A synthesis error
// yields the empty block and stays in the server log.
//
// Spec: §4.3.4, §7.6.1
func descriptorFrontmatter(m store.ManifestRecord) string {
	doc, err := servedFrontmatter(m)
	if err != nil {
		log.Printf("search: descriptor of %s: %v", m.ArtifactID, err)
		return ""
	}
	return frontmatterBlock(doc)
}

// frontmatterBlock returns the ---fenced--- YAML frontmatter header of a stored
// ARTIFACT.md source, dropping the prose manifest body. spec: §5 — a search
// descriptor carries the frontmatter metadata while the body stays at the
// registry until load_artifact. Returns "" when the source has no parseable
// frontmatter.
func frontmatterBlock(src []byte) string {
	fm, _, err := manifest.SplitFrontmatter(src)
	if err != nil {
		return ""
	}
	return "---\n" + string(fm) + "\n---\n"
}

func inPrefix(id, prefix string) bool {
	if prefix == "" {
		return true
	}
	if !strings.HasPrefix(id, prefix) {
		return false
	}
	if len(id) == len(prefix) {
		return true
	}
	return id[len(prefix)] == '/'
}

func stripPrefix(id, prefix string) string {
	if prefix == "" {
		return id
	}
	rest := strings.TrimPrefix(id, prefix)
	return strings.TrimPrefix(rest, "/")
}

func parentPath(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[:i]
	}
	return ""
}

func joinPath(parts ...string) string {
	out := []string{}
	for _, p := range parts {
		if p == "" {
			continue
		}
		out = append(out, p)
	}
	return strings.Join(out, "/")
}

func lastSegment(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

func tagsMatch(have, want []string) bool {
	if len(want) == 0 {
		return true
	}
	set := map[string]bool{}
	for _, t := range have {
		set[t] = true
	}
	for _, w := range want {
		if !set[w] {
			return false
		}
	}
	return true
}

// ----- BM25-style scoring -------------------------------------------------

type scoredRecord struct {
	rec   store.ManifestRecord
	score float64
}

// scoreBM25 ranks records by the shared bm25Rank implementation over
// manifest text (id segments, description, tags, body). Empty query
// returns records sorted alphabetically by ID with score 0.
func scoreBM25(records []store.ManifestRecord, query string) []scoredRecord {
	if query == "" {
		out := make([]scoredRecord, len(records))
		for i, r := range records {
			out[i] = scoredRecord{rec: r}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].rec.ArtifactID < out[j].rec.ArtifactID })
		return out
	}
	docs := make([][]string, len(records))
	tiebreak := make([]string, len(records))
	for i, r := range records {
		docs[i] = tokensFor(r)
		tiebreak[i] = r.ArtifactID
	}
	ranked := bm25Rank(docs, tiebreak, query)
	out := make([]scoredRecord, 0, len(ranked))
	for _, ri := range ranked {
		out = append(out, scoredRecord{rec: records[ri.idx], score: ri.score})
	}
	return out
}

// scoredIndex is one document's BM25 score keyed by its position in the
// input slice. Callers map idx back to their own record type.
type scoredIndex struct {
	idx   int
	score float64
}

// bm25Rank scores each tokenized document against the query with Okapi
// BM25 weighting (k1=1.5, b=0.75), the shared lexical ranker behind both
// search_artifacts and search_domains (§4.7 hybrid retrieval). It returns
// only documents with a positive score, ordered by descending score then
// ascending tiebreak (the caller's stable identifier, e.g. artifact ID or
// domain path). An empty query or empty corpus returns nil.
func bm25Rank(docs [][]string, tiebreak []string, query string) []scoredIndex {
	queryTerms := filterStopwords(tokenize(strings.ToLower(query)))
	if len(docs) == 0 || len(queryTerms) == 0 {
		return nil
	}
	totalLen := 0
	for _, doc := range docs {
		totalLen += len(doc)
	}
	avgLen := float64(totalLen) / float64(max1(len(docs)))

	df := map[string]int{}
	for _, doc := range docs {
		seen := map[string]bool{}
		for _, term := range doc {
			if seen[term] {
				continue
			}
			seen[term] = true
			df[term]++
		}
	}

	const (
		k1 = 1.5
		b  = 0.75
	)
	n := float64(len(docs))
	out := make([]scoredIndex, 0, len(docs))
	for i, doc := range docs {
		score := 0.0
		tf := termFreqs(doc)
		for _, qt := range queryTerms {
			f := float64(tf[qt])
			if f == 0 {
				continue
			}
			idf := 0.0
			if df[qt] > 0 {
				idf = logf((n-float64(df[qt])+0.5)/(float64(df[qt])+0.5) + 1)
			}
			dl := float64(len(doc))
			norm := f * (k1 + 1) / (f + k1*(1-b+b*dl/avgLen))
			score += idf * norm
		}
		if score > 0 {
			out = append(out, scoredIndex{idx: i, score: score})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		return tiebreak[out[i].idx] < tiebreak[out[j].idx]
	})
	return out
}

// tokensFor lowercases and tokenizes the searchable text of a manifest.
// The lexical projection mirrors the §4.7 embedding projection
// (projection.Artifact): the artifact id path segments plus the
// frontmatter fields name, description, when_to_use, and tags. The prose
// body is deliberately excluded. §4.7 states "The prose body is not
// embedded ... it is noisy for retrieval"; including it in the lexical
// half let boilerplate body text (for example the scaffold template) seed
// spurious BM25 matches on common words, manufacturing lexical ties that
// override the vector ranking. Keeping both halves of hybrid retrieval on
// the same projection makes BM25 and vector recall agree on what an
// artifact's searchable text is.
func tokensFor(r store.ManifestRecord) []string {
	var b strings.Builder
	b.WriteString(r.ArtifactID)
	b.WriteByte(' ')
	b.WriteString(r.Name)
	b.WriteByte(' ')
	b.WriteString(r.Description)
	b.WriteByte(' ')
	b.WriteString(strings.Join(r.WhenToUse, " "))
	b.WriteByte(' ')
	b.WriteString(strings.Join(r.Tags, " "))
	return tokenize(strings.ToLower(b.String()))
}

func tokenize(s string) []string {
	out := []string{}
	cur := strings.Builder{}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(r)
			continue
		}
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func termFreqs(tokens []string) map[string]int {
	m := map[string]int{}
	for _, t := range tokens {
		m[t]++
	}
	return m
}

// bm25Stopwords is the set of high-frequency English function words the
// lexical ranker ignores when scoring a query. Without it, a paraphrased
// query that shares only a function word with an artifact (for example the
// "the" common to "close the books for the month" and "Reconcile the
// general ledger at period end") produces a spurious BM25 match. That
// match then competes with, and under RRF can override, the vector
// ranking that §4.7 hybrid retrieval relies on to surface the
// semantically-closest artifact for a query with no salient keyword
// overlap. Salient content terms are unaffected; only ubiquitous
// connectives are dropped.
var bm25Stopwords = map[string]bool{
	"a": true, "an": true, "and": true, "are": true, "as": true, "at": true,
	"be": true, "but": true, "by": true, "do": true, "for": true, "from": true,
	"how": true, "i": true, "in": true, "into": true, "is": true, "it": true,
	"its": true, "of": true, "on": true, "or": true, "that": true, "the": true,
	"their": true, "then": true, "there": true, "these": true, "they": true,
	"this": true, "to": true, "was": true, "what": true, "when": true,
	"where": true, "which": true, "who": true, "will": true, "with": true,
	"you": true, "your": true,
}

// filterStopwords drops bm25Stopwords from a token slice. It returns the
// input slice filtered in place to avoid an allocation on the common path.
func filterStopwords(tokens []string) []string {
	out := tokens[:0]
	for _, t := range tokens {
		if bm25Stopwords[t] {
			continue
		}
		out = append(out, t)
	}
	return out
}

func max1(n int) int {
	if n < 1 {
		return 1
	}
	return n
}

// logf is a small natural-log wrapper so tests can override later if
// they need deterministic scoring.
func logf(x float64) float64 {
	if x <= 0 {
		return 0
	}
	// Series for ln(x): use Newton via float64 — math.Log is the
	// production path; we wrap here so the BM25 implementation stays
	// dependency-free at the package boundary.
	return naturalLog(x)
}

func naturalLog(x float64) float64 {
	// Simple wrapper over math.Log; abstracted so callers can read the
	// dependency surface without diving into stdlib.
	return logImpl(x)
}

// contentPinMatch returns the candidate a sha256: pin selects: the most
// recently ingested candidate that carries hash, and the higher version on a
// tie. Rows of two layers can carry one hash under two registry-assigned
// versions, because the duplicate-content check reads only the ingesting
// layer's rows, so the pick does not depend on the listing's order.
//
// Spec: §4.7.6
func contentPinMatch(candidates []store.ManifestRecord, hash string) (store.ManifestRecord, bool) {
	var best store.ManifestRecord
	found := false
	for _, c := range candidates {
		if c.ContentHash != hash {
			continue
		}
		if !found || c.IngestedAt.After(best.IngestedAt) || (c.IngestedAt.Equal(best.IngestedAt) && higherVersion(c.Version, best.Version)) {
			best, found = c, true
		}
	}
	return best, found
}

// contentDigestPinMatch returns the candidate a sha384: pin selects: the
// candidate whose §4.7.10 content digest, computed by stored-row admission
// from bytes that pass it, equals digest. The registry stores no content
// digest, so the search admits candidates, most recently ingested first and
// the higher version on a tie, and stops at the first match; one layer holds
// no two versions of an ID with one content hash, so it holds no two with one
// content digest either. A candidate that fails admission is skipped and
// logged. When no candidate matches, the error is the admission error of the
// most recently ingested candidate that failed, or nil when none failed, so a
// tampered version is reported rather than read as not found.
//
// Spec: §4.7.6
func (r *Registry) contentDigestPinMatch(ctx context.Context, candidates []store.ManifestRecord, digest string) (store.ManifestRecord, bool, error) {
	ordered := slices.Clone(candidates)
	slices.SortStableFunc(ordered, func(a, b store.ManifestRecord) int {
		if c := b.IngestedAt.Compare(a.IngestedAt); c != 0 {
			return c
		}
		if higherVersion(a.Version, b.Version) {
			return -1
		}
		// One layer holds each version of an ID once, so two candidates of
		// one ingest time differ in version and the order is total.
		return 1
	})
	var firstFailure error
	for _, c := range ordered {
		_, digests, err := r.admit(ctx, c)
		if err != nil {
			log.Printf("content pin: skipped %s@%s in layer %q, which failed admission: %q", c.ArtifactID, c.Version, c.Layer, err.Error())
			if firstFailure == nil {
				firstFailure = err
			}
			continue
		}
		if digests.content == digest {
			return c, true, nil
		}
	}
	return store.ManifestRecord{}, false, firstFailure
}

// higherVersion reports whether a orders above b by semver precedence, with
// a version that does not parse ordering below every one that does.
func higherVersion(a, b string) bool {
	_, errA := version.Compare(a, a)
	_, errB := version.Compare(b, b)
	switch {
	case errA != nil:
		return false
	case errB != nil:
		return true
	}
	cmp, _ := version.Compare(a, b)
	return cmp > 0
}
