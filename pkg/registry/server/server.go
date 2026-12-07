// Package server exposes the registry HTTP/JSON API (spec §5, §6.10).
// The handlers translate HTTP requests into pkg/registry/core calls;
// all spec-defined logic (visibility, version resolution, search, etc.)
// lives in core, matching the §2.2 shared-library-code architecture.
package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/lint"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/objectstore"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/version"
	"github.com/lennylabs/podium/pkg/webhook"
)

// Server is a thin HTTP wrapper over a core.Registry.
type Server struct {
	core       *core.Registry
	publicMode bool
	// floorInstances reports the Sigstore instances a tenant floor entry
	// may name, and floorChanged re-evaluates a tenant's layers after its
	// floor changed (§4.7.11). Nil knows public-good alone and runs none.
	floorInstances layer.TrustInstances
	floorChanged   func(ctx context.Context, tenantID, caller string)
	// unauthenticatedReembed records that the deployment authenticates no
	// caller, which the boot path decides from its own configuration
	// (§4.7). handleReembed and handleOverlapRebuild are the only readers:
	// no caller can hold the per-tenant admin role there, so both endpoints
	// admit the request and the local operator owns the pass (§4.7,
	// §7.3.1). requireAdmin must not consult this
	// field, because that would reopen /v1/admin/grants,
	// /v1/admin/show-effective, the /v1/webhooks receiver CRUD, and the
	// as_admin override to anonymous callers. The zero value gates the
	// endpoint, so a Server built without WithUnauthenticatedReembed fails
	// closed.
	unauthenticatedReembed bool
	// operatorToken is PODIUM_OPERATOR_TOKEN, which admits a re-embed or
	// overlap rebuild pass in public mode (§13.10). authorizeOperatorPass is
	// its only reader.
	operatorToken string
	// usageRetentionDays is PODIUM_USAGE_RETENTION_DAYS, the largest §8.7
	// usage report window. Zero takes DefaultUsageRetentionDays.
	usageRetentionDays int
	// maxBody is PODIUM_REQUEST_MAX_BODY_BYTES, the largest request body a
	// handler reads (§7.2.1). The zero value is DefaultMaxRequestBodyBytes.
	maxBody   bodyLimit
	resolveID func(*http.Request) layer.Identity
	// idVerifier verifies the per-request caller token and maps it to an
	// Identity (§6.3.2 injected-session-token). When set, the meta-tool
	// routes verify on every call: a verification failure rejects the
	// request with the §6.10 auth.* envelope before the handler runs, and
	// a success carries the Identity to the handler via the request
	// context. Nil leaves the server on the resolveID path (anonymous
	// public by default), preserving standalone / public-mode behavior.
	idVerifier func(*http.Request) (layer.Identity, error)
	// tenantRouter resolves a multi-tenant request's tenant from the caller's
	// organization value (§6.3.1). When set, the registry runs in multi-tenant
	// mode: it is bound to a no-data tenant, and every request resolves its
	// tenant from the authenticated identity. Nil leaves the server
	// single-tenant, so every request resolves against the bound tenant. It
	// returns the tenant record it read, whose Quota the §4.7.8 charges and
	// the quota read resolve against.
	tenantRouter func(ctx context.Context, orgValue string) (store.Tenant, bool)
	// multiTenant records that the registry runs in §6.3.1 multi-tenant mode.
	// WithTenantRouter sets it. withAuditMetaMiddleware is its only reader: it
	// selects the §8.1 tenant-label rule, so an unrouted request records no
	// tenant instead of the podium:unrouted binding.
	multiTenant bool
	// rejectUnknownTenant selects the response when the organization resolves
	// to no provisioned tenant: true (verified providers) rejects with
	// auth.tenant_unknown; false (trusted-headers) leaves the caller in no
	// tenant, which yields an empty view.
	rejectUnknownTenant bool
	// events is the §7.6 in-process pub/sub for /v1/events.
	events *eventBus
	// objectStore is the §7.2 data-plane backend. load_artifact reads
	// small resources from it (when not inline) and presigns large ones;
	// the /objects/{key} route streams the bytes for the filesystem
	// backend. Nil when no object store is configured, in which case the
	// resources ingest left inline on the record still serve.
	objectStore   objectstore.Provider
	objectBaseURL string
	presignTTL    time.Duration
	// deliverySigner is the registry-managed key that signs every served
	// §4.7.10 delivery hash on the single-load and the batch paths. Nil
	// serves an empty delivery signature.
	deliverySigner sign.Provider
	// webhooks is the §7.3.2 outbound delivery worker. When set,
	// PublishEvent fans the event out to every matching receiver.
	webhooks *webhook.Worker
	// scim is the §6.3.1 SCIM 2.0 receiver. When set, the registry
	// mounts /scim/v2/ to accept user/group push from an IdP.
	scim *scim.Handler
	// quota is the §4.7.8 rate limiter. When non-nil, search /
	// load_artifact handlers consult it before doing real work.
	quota *QuotaLimiter
	// mode reports the §13.2.1 ready / read_only state. /healthz
	// and /readyz consult it. Optional; nil leaves both endpoints
	// reporting "ready".
	mode *ModeTracker
	// readiness holds the §13.9 dependency probes /readyz runs at
	// request time (metadata store, object storage). A failing probe
	// downgrades /readyz to not_ready (503). Empty leaves /readyz
	// reporting ready / read_only from the mode tracker alone.
	readiness []ReadinessCheck
	// draining reports the §13.12 drain delay that precedes a shutdown.
	// While it reports true, /readyz answers not_ready (503) whatever the
	// readiness probes report. Nil never drains.
	draining func() bool
	// lag reports the §13.2.1 observed replication lag in seconds for
	// /readyz and the X-Podium-Read-Only-Lag-Seconds header. Nil
	// reports 0 (the genuine value for a standalone deployment with
	// no read replica).
	lag LagReporter
	// auditSink records §8.1 events that originate at the HTTP boundary
	// (admin.granted). Read events flow through the core emitter; sharing
	// the same sink keeps both on one §8.6 hash chain. It is the §8.3
	// registry stream, which fans each record out to every destination its
	// list names. Nil is a no-op.
	auditSink audit.Sink
	// latency, when set, receives one §7.1 timing observation per served
	// request (operation name, status, elapsed) so a deployment can compare
	// observed latency against the SLO budgets. Nil disables timing with
	// zero per-request overhead. Wired by serverboot to a structured access
	// log; pluggable for a histogram exporter.
	latency LatencyObserver
}

// readyProbeTimeout bounds the §13.9 dependency probes so a hung
// metadata-store or object-store call can never block the /readyz
// handler past this deadline.
const readyProbeTimeout = 2 * time.Second

// ReadinessCheck probes one dependency for §13.9 readiness. It returns
// nil when the dependency is reachable and a non-nil error describing
// the outage otherwise. Checks must honor ctx cancellation so /readyz
// stays bounded.
type ReadinessCheck func(ctx context.Context) error

// WithDraining installs the §13.12 drain state /readyz consults. While
// draining reports true, /readyz answers not_ready with 503 so a load balancer
// takes the registry out of rotation before it stops accepting connections.
//
// Spec: §13.9, §13.12 (PODIUM_SHUTDOWN_DRAIN_DELAY)
func WithDraining(draining func() bool) Option {
	return func(s *Server) { s.draining = draining }
}

// LagReporter returns the §13.2.1 observed replication lag in seconds.
// A standalone deployment with no replica reports 0; a standard
// deployment wires a reporter backed by the replica's replay
// timestamp.
type LagReporter func(ctx context.Context) int

// WithMode installs the §13.2.1 mode tracker so /healthz and
// /readyz reflect the read-only / ready state.
func WithMode(m *ModeTracker) Option {
	return func(s *Server) { s.mode = m }
}

// WithReadinessChecks installs the §13.9 dependency probes consulted by
// /readyz. Each check pings one dependency (the metadata store, object
// storage); any failing check makes /readyz report not_ready and answer
// 503 so a load balancer pulls the registry out of rotation.
func WithReadinessChecks(checks ...ReadinessCheck) Option {
	return func(s *Server) { s.readiness = append(s.readiness, checks...) }
}

// WithLagReporter installs the §13.2.1 replication-lag source threaded
// into the /readyz body and the X-Podium-Read-Only-Lag-Seconds header.
func WithLagReporter(fn LagReporter) Option {
	return func(s *Server) { s.lag = fn }
}

// WithQuotaLimiter installs the §4.7.8 rate limiter for search
// QPS and materialize rate. Zero limits inside the limiter
// disable the check per dimension.
func WithQuotaLimiter(q *QuotaLimiter) Option {
	return func(s *Server) { s.quota = q }
}

// Option mutates the Server during construction.
type Option func(*Server)

// WithPublicMode runs the server in §13.10 public mode: the visibility
// evaluator short-circuits to "every layer visible," identity is
// recorded as system:public, and ingest of medium / high sensitivity
// is rejected (the server doesn't ingest; the bootstrap configures
// that).
func WithPublicMode() Option { return func(s *Server) { s.publicMode = true } }

// WithUnauthenticatedReembed records that the deployment authenticates no
// caller, so POST /v1/admin/reembed admits the request (§4.7), and POST
// /v1/admin/overlap/rebuild admits it on the same terms (§7.3.1). Only
// handleReembed and handleOverlapRebuild read the flag. requireAdmin must not
// consult it: the carve-out is specific to those endpoints, and generalizing
// it would reopen /v1/admin/grants, /v1/admin/show-effective, the
// /v1/webhooks receiver CRUD, and the as_admin override to anonymous callers.
// The boot path is the authority on whether the deployment authenticates
// anyone, so the server never re-derives it from the installed identity
// verifier: a registry can name an identity provider this build installs no
// verifier for, and it still gates the endpoint.
func WithUnauthenticatedReembed() Option {
	return func(s *Server) { s.unauthenticatedReembed = true }
}

// DefaultUsageRetentionDays is the §13.12 default of
// PODIUM_USAGE_RETENTION_DAYS.
const DefaultUsageRetentionDays = 365

// WithUsageRetentionDays sets the §8.7 retention, the largest window the
// usage report accepts.
func WithUsageRetentionDays(days int) Option {
	return func(s *Server) { s.usageRetentionDays = days }
}

// WithMaxRequestBodyBytes sets PODIUM_REQUEST_MAX_BODY_BYTES, the largest
// request body a handler reads. A value that is not positive keeps
// DefaultMaxRequestBodyBytes. The SCIM receiver keeps its own limit.
//
// Spec: §7.2.1 (Request body limit), §13.12
func WithMaxRequestBodyBytes(n int64) Option {
	return func(s *Server) { s.maxBody = bodyLimit(n) }
}

// WithIdentityResolver swaps the default anonymous-public resolver for
// one that maps an HTTP request to an Identity (e.g., decoded JWT).
func WithIdentityResolver(fn func(*http.Request) layer.Identity) Option {
	return func(s *Server) { s.resolveID = fn }
}

// WithIdentityVerifier installs the §6.3.2 per-request token verifier used
// when the registry runs the injected-session-token provider. The function
// extracts and verifies the bearer token and returns the caller Identity,
// or an error (identity.ErrUntrustedRuntime / identity.ErrTokenExpired)
// that the meta-tool routes surface as the §6.10 auth.* envelope. Setting
// it makes the registry verify the signature on every meta-tool call;
// without it the server stays on the anonymous resolveID path.
func WithIdentityVerifier(fn func(*http.Request) (layer.Identity, error)) Option {
	return func(s *Server) { s.idVerifier = fn }
}

// WithTenantRouter puts the registry in §6.3.1 multi-tenant mode. Per request,
// resolve maps the caller's organization value to a provisioned tenant, and the
// registry scopes the request to it. rejectUnknown selects the response when
// the organization resolves to no tenant: true rejects a verified caller with
// auth.tenant_unknown; false (trusted-headers) leaves the caller in no tenant.
// The registry must be bound to a no-data tenant (so an unrouted request sees an
// empty view), which the server-boot path does in multi-tenant mode. resolve
// returns the tenant record it read; the request carries its Quota so the
// §4.7.8 charges resolve the tenant's limits without reading the record again.
func WithTenantRouter(resolve func(ctx context.Context, orgValue string) (store.Tenant, bool), rejectUnknown bool) Option {
	return func(s *Server) {
		s.tenantRouter = resolve
		s.rejectUnknownTenant = rejectUnknown
		s.multiTenant = true
	}
}

// WithObjectStore configures the §4.1 large-resource path. Resources
// larger than objectstore.InlineCutoff at ingest are uploaded to
// store and surfaced in load_artifact responses as URLs the consumer
// follows. baseURL is the prefix the registry will serve large
// resources under (filesystem backend uses <baseURL>/objects/<key>;
// S3 backend ignores baseURL and returns its own presigned URLs).
// ttl <= 0 falls back to objectstore.DefaultPresignTTL.
func WithObjectStore(store objectstore.Provider, baseURL string, ttl time.Duration) Option {
	return func(s *Server) {
		s.objectStore = store
		s.objectBaseURL = baseURL
		if ttl <= 0 {
			ttl = objectstore.DefaultPresignTTL
		}
		s.presignTTL = ttl
		// Attach the same baseURL to a Filesystem provider so its
		// Presign returns absolute URLs without the caller wiring
		// it twice.
		if fs, ok := store.(*objectstore.Filesystem); ok && fs.BaseURL == "" {
			fs.BaseURL = baseURL
		}
	}
}

// WithSCIM mounts the §6.3.1 SCIM 2.0 receiver at /scim/v2/. The
// IdP pushes Users + Groups through this endpoint; the visibility
// evaluator resolves `groups:` filters via scim.Store.MembersOf.
func WithSCIM(h *scim.Handler) Option {
	return func(s *Server) { s.scim = h }
}

// WithWebhooks attaches a §7.3.2 outbound webhook worker. Every
// call to PublishEvent fans the event out to every matching
// receiver in the configured store. Without this option, change
// events still flow to /v1/events subscribers but no outbound
// HTTP POSTs are issued.
func WithWebhooks(w *webhook.Worker) Option {
	return func(s *Server) { s.webhooks = w }
}

// WithAudit installs the §8.3 audit sink used to record HTTP-boundary
// events (admin.granted). The same sink backs the core read-event emitter
// so both streams stay on one §8.6 hash chain.
func WithAudit(sink audit.Sink) Option {
	return func(s *Server) { s.auditSink = sink }
}

// New returns a Server backed by the given core.Registry.
func New(r *core.Registry, opts ...Option) *Server {
	s := &Server{core: r, events: newEventBus()}
	for _, opt := range opts {
		opt(s)
	}
	if s.resolveID == nil {
		// Default: anonymous identity. Public-mode bypass is applied
		// at the core level via Identity.IsPublic.
		s.resolveID = func(*http.Request) layer.Identity {
			return layer.Identity{IsPublic: true}
		}
	}
	return s
}

// NewFromFilesystem opens the filesystem registry at path, ingests
// every layer into a fresh in-memory store, and returns a Server
// wrapping the resulting core.Registry. Bundled resources persist at
// ingest (§7.2 data plane): when an object store is configured via
// WithObjectStore, each resource uploads keyed by its content hash and
// resources above the §4.2 cutoff serve via presigned URL; otherwise
// they stay inline on the manifest record. This is the standalone
// bootstrap helper used by tests and the standalone server.
// A filesystem-source registry configures no identity provider by
// definition (§13.10), so it authenticates no caller and the re-embed
// endpoint is ungated here. The option runs before the caller's options,
// which may still override the other server settings; the flag itself is
// set-only and no option clears it, so a filesystem-source server is
// always ungated for re-embed.
func NewFromFilesystem(path string, opts ...Option) (*Server, error) {
	opts = append([]Option{WithUnauthenticatedReembed()}, opts...)
	reg, err := filesystem.Open(path)
	if err != nil {
		return nil, err
	}
	st := store.NewMemory()
	const tenant = "default"
	if err := st.CreateTenant(context.Background(), store.Tenant{ID: tenant, Name: tenant}); err != nil {
		return nil, err
	}
	// Discover the configured object store ahead of ingest so the
	// data-plane upload runs in the ingest pipeline (the same path the
	// standalone server's bootstrapLayerPath uses). Applying the options
	// to a throwaway server reads objectStore without duplicating the
	// option wiring; New applies them again to the real server.
	probe := &Server{}
	for _, opt := range opts {
		opt(probe)
	}
	var resourcePut ingest.ResourcePutFunc
	if probe.objectStore != nil {
		resourcePut = probe.objectStore.Put
	}
	// §13.10/§13.2.2 public-mode sensitivity ceiling: when the server runs in
	// public mode, reject medium and high artifacts at ingest. Read from the
	// applied options so the standalone bootstrap and tests share one floor.
	var rejectAtOrAbove manifest.Sensitivity
	if probe.publicMode {
		rejectAtOrAbove = manifest.SensitivityMedium
	}
	layers := make([]layer.Layer, 0, len(reg.Layers))
	for i, l := range reg.Layers {
		layerFS := newDirFS(l.Path)
		if _, err := ingest.Ingest(context.Background(), st, ingest.Request{
			TenantID:        tenant,
			LayerID:         l.ID,
			Files:           layerFS,
			RejectAtOrAbove: rejectAtOrAbove,
			// §4.4: validate prose URL references with an HTTP HEAD by
			// default; PODIUM_INGEST_OFFLINE=true skips the network probe.
			Linter:      lint.NewIngestLinter(os.Getenv("PODIUM_INGEST_OFFLINE") == "true"),
			ResourcePut: resourcePut,
		}); err != nil {
			return nil, err
		}
		layers = append(layers, layer.Layer{
			ID:         l.ID,
			Precedence: i + 1,
			Visibility: bootstrapVisibility(l),
		})
	}

	// Spec: §13.4 — admission reads the object-held bodies this ingest wrote,
	// because ingest dropped the inline copy of every resource above the
	// cutoff. A filesystem-source registry signs nothing, so it admits on the
	// content hash alone.
	registry := core.New(st, tenant, layers).WithAdmission(nil, probe.objectStore, objectstore.DefaultReadTimeout)
	// §3.3 learn-from-usage: the filesystem server reranks search and
	// load_domain by loads like the booted registry. It runs no flush loop,
	// so its loads stay in the counter's buffer, which the ranking reads.
	registry = registry.WithUsageCounts(core.NewUsageCounter(nil)).
		WithUsageRanking(core.NewUsageRanking(nil, time.Minute, DefaultUsageRetentionDays))
	return New(registry, opts...), nil
}

// bootstrapVisibility resolves the runtime visibility of a filesystem-source
// layer. A layer that declares a non-empty visibility via its .layer-config
// file (§4.6) uses that declaration; a layer that declares nothing (no file,
// or a present file whose visibility block is empty) defaults to public, the
// §13.10 standalone bootstrap default. This lets a fixture or migrated
// directory express every visibility mode through the filesystem load path
// while preserving the all-public default for layers that say nothing. The
// empty-block fallback matches bootstrapLayerPath, so the server-source and
// store-backed bootstrap paths agree.
func bootstrapVisibility(l filesystem.Layer) layer.Visibility {
	v := layer.Visibility{
		Public:       l.Visibility.Public,
		Organization: l.Visibility.Organization,
		Groups:       l.Visibility.Groups,
		Users:        l.Visibility.Users,
	}
	if v.Public || v.Organization || len(v.Groups) > 0 || len(v.Users) > 0 {
		return v
	}
	return layer.Visibility{Public: true}
}

// Handler returns an http.Handler with every meta-tool route registered.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/readyz", s.handleReady)
	mux.HandleFunc("/v1/load_domain", s.handleLoadDomain)
	mux.HandleFunc("/v1/search_domains", s.handleSearchDomains)
	mux.HandleFunc("/v1/search_artifacts", s.handleSearchArtifacts)
	mux.HandleFunc("/v1/catalog", s.handleCatalog)
	mux.HandleFunc("/v1/domain_artifacts", s.handleDomainListing)
	mux.HandleFunc("/v1/load_artifact", s.handleLoadArtifact)
	mux.HandleFunc("/v1/artifacts:batchLoad", s.handleBatchLoad)
	mux.HandleFunc("GET /v1/attestations/{digest}", s.handleAttestation)
	mux.HandleFunc("/v1/attestation_coverage", s.handleAttestationCoverage)
	mux.HandleFunc("/v1/artifact_versions", s.handleArtifactVersions)
	mux.HandleFunc("/v1/sync/manifest", s.handleSyncManifest)
	mux.HandleFunc("/v1/dependents", s.handleDependents)
	mux.HandleFunc("/v1/scope/preview", s.handleScopePreview)
	mux.HandleFunc("/v1/domain/analyze", s.handleDomainAnalyze)
	mux.HandleFunc("/v1/overlap", s.handleOverlap)
	mux.HandleFunc("/v1/usage", s.handleUsage)
	mux.HandleFunc("/v1/admin/reembed", s.handleReembed)
	mux.HandleFunc("/v1/admin/overlap/rebuild", s.handleOverlapRebuild)
	mux.HandleFunc("/v1/admin/grants", s.handleAdminGrants)
	mux.HandleFunc("/v1/admin/show-effective", s.handleAdminShowEffective)
	mux.HandleFunc("GET /v1/admin/tenants", s.handleTenantList)
	mux.HandleFunc("POST /v1/admin/tenants", s.handleTenantCreate)
	mux.HandleFunc("PATCH /v1/admin/tenants/{id}", s.handleTenantUpdate)
	mux.HandleFunc("DELETE /v1/admin/tenants/{id}", s.handleTenantDeactivate)
	mux.HandleFunc("/v1/quota", s.handleQuota)
	mux.HandleFunc("/v1/events", s.handleEvents)
	if s.webhooks != nil {
		mux.HandleFunc("/v1/webhooks", s.handleWebhooksList)
		mux.HandleFunc("/v1/webhooks/", s.handleWebhookOne)
	}
	if s.scim != nil {
		mux.Handle("/scim/v2/", s.scim)
	}
	if s.objectStore != nil {
		mux.HandleFunc("/objects/", s.handleObjectsRoute)
	}
	// §7.1: time the full request (outermost so the measured duration spans
	// identity verification, audit, and the handler) and report it to the
	// latency observer, keyed by operation name, for SLO comparison. Then
	// §6.3.2: verify the caller token on every meta-tool call (a rejected
	// request never reaches the audit emitter or a handler), then §8.1:
	// attach per-request audit metadata (trace id + structured caller
	// identity) to every request context so read events emitted by the core
	// and the HTTP write handlers carry it. §7.2: every response, a refusal
	// included, is marked private to the caller's cache first.
	return PrivateCaching(s.withLatencyObserver(s.withIdentityVerification(s.withTenantRouting(s.withAuditMetaMiddleware(s.withReadOnlyHeaders(mux))))))
}

// withTenantRouting resolves a multi-tenant request's tenant from the caller's
// organization (§6.3.1) and scopes the downstream handlers to it. It runs after
// withIdentityVerification, so the verified identity is on the context. An
// authenticated caller whose organization resolves to a provisioned tenant is
// scoped to that tenant; an organization that resolves to none is rejected with
// auth.tenant_unknown under a verified provider, or left in no tenant under
// trusted-headers (an empty view via the registry's bound no-data tenant). When
// no tenant router is installed the registry is single-tenant and this is a
// pass-through.
//
// Spec: §6.3.1, §7.3.1
func (s *Server) withTenantRouting(next http.Handler) http.Handler {
	if s.tenantRouter == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !pathRequiresIdentity(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		// Tenant-management endpoints (§4.7.1 Operator role) are operator-
		// authorized and cross-org, so they bypass per-request tenant routing:
		// a fresh registry's operator reaches requireOperator even when the
		// caller's org_id names no provisioned tenant.
		if strings.HasPrefix(r.URL.Path, "/v1/admin/tenants") {
			next.ServeHTTP(w, r)
			return
		}
		id := s.identity(r)
		ctx, reject := s.routeTenant(r, id)
		if reject {
			writeTenantUnknown(w, id.OrgID)
			return
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// routeTenant is the single §6.3.1 tenant-selection rule shared by the
// meta-tool chain and the layer routes. An authenticated caller whose
// organization resolves to a provisioned tenant gets a context scoped to that
// tenant. An organization that resolves to none is rejected (reject=true) when
// the provider verifies the organization claim, and otherwise leaves the
// request unrouted. Every other request keeps r.Context() unchanged. The
// caller must check that a tenant router is installed.
//
// Spec: §6.3.1, §7.3.1
func (s *Server) routeTenant(r *http.Request, id layer.Identity) (ctx context.Context, reject bool) {
	if !id.IsAuthenticated || id.OrgID == "" {
		return r.Context(), false
	}
	// The tenant's quota rides on the context with its ID, so the limiter
	// and the quota read make no second read of the record routing read.
	// Spec: §4.7.8, §6.3.1
	if t, ok := s.tenantRouter(r.Context(), id.OrgID); ok {
		return contextWithRoutedTenant(r.Context(), t), false
	}
	return r.Context(), s.rejectUnknownTenant
}

// writeTenantUnknown writes the §6.10 auth.tenant_unknown envelope for a
// verified caller whose organization names no provisioned tenant.
func writeTenantUnknown(w http.ResponseWriter, orgID string) {
	writeErrorDetails(w, http.StatusUnauthorized, "auth.tenant_unknown",
		"Verified token names organization '"+orgID+"' which is not a provisioned tenant.",
		map[string]any{"token_org_id": orgID})
}

// TenantRouted scopes a handler mounted outside Handler (the §7.3.1 layer
// routes) to the request's §6.3.1 tenant. With no tenant router installed the
// registry is single-tenant and next is returned unchanged. Otherwise the
// caller is resolved through the installed identity verifier, routed with the
// same rule as the meta-tool chain, and refused with auth.tenant_unknown when
// a verified organization names no provisioned tenant.
//
// It does not reuse withIdentityVerification, because that middleware refuses
// a failed credential with auth.untrusted_runtime or auth.token_expired before
// the handler runs, while §7.3.1 fixes 403 auth.forbidden for a failed
// credential on the layer writes. A verification error, or no installed
// verifier, therefore yields the zero Identity: the request stays unrouted and
// the endpoint refuses the credential itself.
//
// Spec: §6.3.1, §7.3.1
func (s *Server) TenantRouted(next http.Handler) http.Handler {
	return s.tenantRouted(next, true)
}

// TenantRoutedNoReject behaves as TenantRouted except that it never refuses a
// request: an organization that resolves to no tenant leaves the request
// unrouted. It serves the posture read, which §7.3.4 says refuses no request,
// so that read reports manage_any_layer false where the layer endpoints answer
// 401 auth.tenant_unknown.
//
// Spec: §7.3.4, §6.3.1
func (s *Server) TenantRoutedNoReject(next http.Handler) http.Handler {
	return s.tenantRouted(next, false)
}

// tenantRouted implements TenantRouted and TenantRoutedNoReject; refuse
// selects whether a rejected organization answers auth.tenant_unknown.
func (s *Server) tenantRouted(next http.Handler, refuse bool) http.Handler {
	if s.tenantRouter == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := s.verifiedCallerOrZero(r)
		ctx, reject := s.routeTenant(r, id)
		if reject {
			if refuse {
				writeTenantUnknown(w, id.OrgID)
				return
			}
			ctx = r.Context()
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// verifiedCallerOrZero returns the identity the installed verifier resolves
// for r, or the zero Identity when no verifier is installed or verification
// fails, so the request stays unrouted rather than adopting an unverified
// organization claim.
func (s *Server) verifiedCallerOrZero(r *http.Request) layer.Identity {
	if s.idVerifier == nil {
		return layer.Identity{}
	}
	id, err := s.idVerifier(r)
	if err != nil {
		return layer.Identity{}
	}
	return id
}

// withReadOnlyHeaders wraps the route mux so every response
// carries the §13.2.1 read-only signal headers when the mode
// tracker is flipped. Applied uniformly: callers don't need to
// remember to set them on each handler.
func (s *Server) withReadOnlyHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.mode != nil && s.mode.Get() == ModeReadOnly {
			w.Header().Set("X-Podium-Read-Only", "true")
			// Observed replication lag at response time (§13.2.1).
			// A standalone deployment with no replica reports 0;
			// the field stays a numeric string so clients parse it
			// uniformly.
			lag := s.replicationLagSeconds(r.Context())
			w.Header().Set("X-Podium-Read-Only-Lag-Seconds", strconv.Itoa(lag))
		}
		next.ServeHTTP(w, r)
	})
}

// ----- Response shapes ------------------------------------------------------

// HealthResponse describes /healthz output (§13.9). The endpoint is a
// liveness signal: it reports the mode string (§13.2.1 read_only,
// §13.2.2 public, or ready) and conveys liveness through the 200 status
// alone. Readiness lives on /readyz; /healthz carries no readiness
// boolean.
type HealthResponse struct {
	Mode string `json:"mode"`
}

// LoadDomainResponse describes /v1/load_domain output (§5).
type LoadDomainResponse struct {
	Path        string               `json:"path"`
	Description string               `json:"description,omitempty"`
	Keywords    []string             `json:"keywords,omitempty"`
	Subdomains  []DomainDescriptor   `json:"subdomains"`
	Notable     []ArtifactDescriptor `json:"notable"`
	Note        string               `json:"note,omitempty"`
}

// DomainDescriptor is one subdomain entry. Subdomains carries the
// nested child tree when load_domain expands more than one level
// (§4.5.5 depth); it is omitted for leaf entries and at the deepest
// rendered level.
type DomainDescriptor struct {
	Path        string `json:"path"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Keywords and Score populate the §3.2 Layer 1 search_domains
	// descriptor (path, name, description, keywords, score). Both are
	// omitted for load_domain subdomain entries, which carry
	// path/name/description (and the nested subtree) only.
	Keywords   []string           `json:"keywords,omitempty"`
	Score      float64            `json:"score,omitempty"`
	Subdomains []DomainDescriptor `json:"subdomains,omitempty"`
}

// ArtifactDescriptor is one artifact entry.
type ArtifactDescriptor struct {
	ID          string   `json:"id"`
	Type        string   `json:"type"`
	Version     string   `json:"version,omitempty"`
	Description string   `json:"description,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Score       float64  `json:"score,omitempty"`
	// Sensitivity is the artifact's own declared classification label,
	// surfaced in search_artifacts results (§4.7.4). Omitted when the
	// artifact declares no sensitivity.
	Sensitivity string `json:"sensitivity,omitempty"`
	// FoldedFrom is the relative subpath a notable artifact was lifted
	// from when fold_below_artifacts collapsed its sparse subdomain
	// into this domain's leaf set (§4.5.5 folding mechanics). Empty for
	// a direct child of the requested domain.
	FoldedFrom string `json:"folded_from,omitempty"`
	// Source tags a load_domain notable entry with its §4.5.5
	// notable-selection source: "featured" for an author-curated entry,
	// "signal" otherwise. Omitted on search results, which carry no
	// notable source.
	Source string `json:"source,omitempty"`
	// Frontmatter carries the artifact's frontmatter on search_artifacts
	// results per the §7.6.1 read-CLI JSON schema. Omitted on load_domain
	// notable entries, which carry Summary instead.
	Frontmatter string `json:"frontmatter,omitempty"`
	// Summary carries the artifact's short summary on load_domain notable
	// entries per the §7.6.1 schema. Omitted on search results, which carry
	// Frontmatter instead.
	Summary string `json:"summary,omitempty"`
	// Layer names the caller's serving layer of the artifact on a
	// search_artifacts result and a load_domain notable entry, absent when
	// the row records no layer.
	//
	// Spec: §5, §4.6 (Same-ID copies)
	Layer string `json:"layer,omitempty"`
	// AttestationOutcome is the §7.2 attestation_outcome member of the
	// version the entry names, on search results and load_domain notable
	// entries. Omitted for not_evaluated.
	AttestationOutcome *core.ServedOutcome `json:"attestation_outcome,omitempty"`
}

// SearchResponse is the common envelope for both search endpoints.
type SearchResponse struct {
	Query        string               `json:"query,omitempty"`
	TotalMatched int                  `json:"total_matched"`
	Results      []ArtifactDescriptor `json:"results,omitempty"`
	Domains      []DomainDescriptor   `json:"domains,omitempty"`
}

// LoadArtifactResponse is /v1/load_artifact output. A resource the registry
// holds inline on the manifest record is returned inline at any size, and so
// is an object-held resource at or below the §4.1 256 KB inline cutoff. An
// object-held resource above the cutoff is returned in LargeResources as a
// follow-the-URL reference the consumer fetches separately (§7.2).
type LoadArtifactResponse struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	Version     string `json:"version"`
	ContentHash string `json:"content_hash"`
	// ContentDigest is the §4.7.10 content digest a version 3 record frames,
	// absent on a response that carries a version 2 record (§7.2 Record
	// fields).
	ContentDigest string `json:"content_digest,omitempty"`
	ManifestBody  string `json:"manifest_body"`
	Frontmatter   string `json:"frontmatter"`
	// SkillRaw is the verbatim SKILL.md for a type: skill artifact (§4.3.4),
	// so a server-source consumer materializes the authored skill file
	// byte-for-byte instead of reconstructing it from ARTIFACT.md frontmatter
	// plus body (§11 filesystem ↔ server equivalence). Empty for non-skills.
	SkillRaw string `json:"skill_raw,omitempty"`
	Layer    string `json:"layer,omitempty"`
	// Overrides lists the layers below the serving layer in the caller's
	// resolution order that hold a copy of the ID, highest first. It is
	// absent when no layer is overridden and on every response to a request
	// that names a layer.
	//
	// Spec: §4.6 (Same-ID copies), §7.2 (Other response members)
	Overrides      []string                     `json:"overrides,omitempty"`
	Sensitivity    string                       `json:"sensitivity,omitempty"`
	Resources      map[string]string            `json:"resources,omitempty"`
	ResourcesB64   bool                         `json:"resources_base64,omitempty"`
	LargeResources map[string]LargeResourceLink `json:"large_resources,omitempty"`
	// ManifestBodyURL delivers the canonical manifest document (the
	// ARTIFACT.md bytes, or the verbatim SKILL.md for a skill) via a
	// presigned object-store URL when that document exceeds the §4.2 inline
	// cutoff, keeping the §7.2 control-plane response small (§6.6). When set,
	// the inline ManifestBody and the canonical-document field (Frontmatter,
	// or SkillRaw for a skill) are empty; the MCP server fetches the URL in
	// §6.6 step 1 and reconstitutes them. Nil when the body is below the
	// cutoff or no object store is configured (delivered inline).
	ManifestBodyURL *LargeResourceLink `json:"manifest_body_url,omitempty"`
	// Deprecated, ReplacedBy, and DeprecationWarning surface the
	// §4.7.4 lifecycle signal so consumers see the warning
	// alongside the served bytes and can route callers to the
	// upgrade target when set.
	Deprecated         bool   `json:"deprecated,omitempty"`
	ReplacedBy         string `json:"replaced_by,omitempty"`
	DeprecationWarning string `json:"deprecation_warning,omitempty"`
	// DeliveryRecord is 3 on a response that carries a version 3 delivery
	// record and absent on one that carries version 2 (§7.2 Delivery record
	// version).
	DeliveryRecord int `json:"delivery_record,omitempty"`
	// DeliveryHash is the §4.7.10 digest over the record this response
	// delivers. It is present on every response.
	DeliveryHash string `json:"delivery_hash"`
	// DeliverySignature is the registry-managed signature over DeliveryHash,
	// absent when the registry runs without a signing key (§4.7.10).
	DeliverySignature string `json:"delivery_signature,omitempty"`
	// ArtifactRevision is the §4.7.10 ingest time of the served version in
	// the §7.2.1 timestamp layout. It is present on every response because
	// DeliveryHash frames it, and the §7.2 entity tag covers it.
	ArtifactRevision string `json:"artifact_revision"`
	// PackageDigest is the §4.7.6 package digest the registry stores for the
	// served version, absent when it stores none. It is a member the §4.7.10
	// procedure does not read, and a batch entry does not carry it (§7.6.2).
	PackageDigest string `json:"package_digest,omitempty"`
	// Attestations and AttestationOutcome are the §7.2 attestation members,
	// outside the delivery record: the links of the served version, absent
	// when it has none, and the served outcome, absent for not_evaluated.
	Attestations       []core.AttestationReference `json:"attestations,omitempty"`
	AttestationOutcome *core.ServedOutcome         `json:"attestation_outcome,omitempty"`
}

// LargeResourceLink describes one resource whose payload exceeded
// the inline cutoff. The presigned URL's auth model is backend-specific:
// the S3 backend embeds an AWS Signature V4 in the URL; the
// filesystem backend's URL points at the registry's authenticated
// /objects/{content_hash} route. ContentHash, and on a response that carries
// a version 3 record ContentDigest, let the consumer verify the bytes after
// fetching. The field is named presigned_url to match the §7.6.2 batch-load
// wire example, so both load paths use one name for the same reference.
type LargeResourceLink struct {
	URL         string `json:"presigned_url"`
	ContentHash string `json:"content_hash"`
	// ContentDigest is the §4.7.10 resource content digest of the linked
	// bytes, absent on a response that carries a version 2 record (§7.2
	// Record fields).
	ContentDigest string `json:"content_digest,omitempty"`
	Size          int64  `json:"size"`
	ContentType   string `json:"content_type,omitempty"`
}

// ErrorResponse is the JSON envelope for §6.10 structured errors. The
// field order mirrors the spec example: code, message, details,
// retryable, suggested_action. Details carries machine-readable context
// for codes whose spec example includes it (for example runtime_iss for
// auth.untrusted_runtime); it is omitted when empty. TraceID is set on the
// envelope of a failure inside the registry, whose underlying error is
// logged under the same trace ID rather than returned (§6.10 "Internal
// failures"); it is omitted on every other envelope.
type ErrorResponse struct {
	Code            string         `json:"code"`
	Message         string         `json:"message"`
	Details         map[string]any `json:"details,omitempty"`
	Retryable       bool           `json:"retryable"`
	SuggestedAction string         `json:"suggested_action,omitempty"`
	TraceID         string         `json:"trace_id,omitempty"`
}

// ----- Handlers -------------------------------------------------------------

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, HealthResponse{Mode: s.modeBanner()})
}

// modeBanner returns the canonical mode string per §13.2.1:
// "ready" by default, "read_only" when the ModeTracker has flipped,
// "public" when the §13.10 public mode is engaged. Public-mode
// short-circuits read-only so a public-mode standalone with no
// metadata store still reports its serving mode clearly.
func (s *Server) modeBanner() string {
	if s.publicMode {
		return "public"
	}
	if s.mode != nil && s.mode.Get() == ModeReadOnly {
		return "read_only"
	}
	return "ready"
}

// ReadyResponse describes /readyz output (§13.9).
type ReadyResponse struct {
	Mode               string `json:"mode"`
	ReplicationLagSecs int    `json:"replication_lag_seconds"`
}

// handleReady answers /readyz per §13.9. The status code follows
// load-balancer conventions: ready / read_only return 200 (the
// registry stays in rotation), not_ready returns 503. The body
// always carries the observed replication lag in seconds (0 for a
// standalone deployment with no replica).
func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), readyProbeTimeout)
	defer cancel()
	// §13.9: a draining registry is not_ready whatever its probes report, so
	// it runs none, and answers at once even while a dependency hangs.
	var mode string
	if s.draining != nil && s.draining() {
		mode = ModeNotReady.String()
	} else {
		mode = s.readyMode(ctx)
	}
	resp := ReadyResponse{Mode: mode, ReplicationLagSecs: s.replicationLagSeconds(ctx)}
	status := http.StatusOK
	if mode == "not_ready" {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, resp)
}

// readyMode computes the §13.9 /readyz state, which the spec restricts
// to ready, read_only, or not_ready (public mode is a /healthz signal,
// not a readiness state, so it is intentionally absent here). The
// precedence is: not_ready when any §13.9 dependency probe fails (a hard
// outage takes the registry out of rotation), then read_only when the
// §13.2.1 tracker has flipped (degraded but still serving reads), then
// ready.
func (s *Server) readyMode(ctx context.Context) string {
	for _, check := range s.readiness {
		if check == nil {
			continue
		}
		if err := check(ctx); err != nil {
			return ModeNotReady.String()
		}
	}
	if s.mode != nil && s.mode.Get() == ModeReadOnly {
		return ModeReadOnly.String()
	}
	return ModeReady.String()
}

// replicationLagSeconds returns the §13.2.1 observed replication lag.
// Nil reporter (or a negative reading) reports 0, the genuine value for
// a standalone deployment with no read replica.
func (s *Server) replicationLagSeconds(ctx context.Context) int {
	if s.lag == nil {
		return 0
	}
	if n := s.lag(ctx); n > 0 {
		return n
	}
	return 0
}

// varyByClient marks a response whose content depends on the §7.2.2 client
// name: the §5 filter leaves mcp-server artifacts out of the MCP bridge's
// search_artifacts, load_domain, and load_artifact, so a shared cache must not
// serve one client's answer to another.
//
// Spec: §5, §7.2.2
func varyByClient(w http.ResponseWriter) {
	w.Header().Add("Vary", audit.ClientHeader)
}

func (s *Server) handleLoadDomain(w http.ResponseWriter, r *http.Request) {
	varyByClient(w)
	q := r.URL.Query()
	res, err := s.core.LoadDomain(r.Context(), s.identity(r), q.Get("path"),
		core.LoadDomainOptions{Depth: atoiOr(q.Get("depth"), 0)})
	if err != nil {
		s.writeCoreError(w, r, err)
		return
	}
	resp := LoadDomainResponse{
		Path:        res.Path,
		Description: res.Description,
		Keywords:    res.Keywords,
		Note:        res.Note,
	}
	for _, d := range res.Subdomains {
		resp.Subdomains = append(resp.Subdomains, domainDescriptorOf(d))
	}
	for _, a := range res.Notable {
		resp.Notable = append(resp.Notable, descriptorOf(a))
	}
	if resp.Subdomains == nil {
		resp.Subdomains = []DomainDescriptor{}
	}
	if resp.Notable == nil {
		resp.Notable = []ArtifactDescriptor{}
	}
	writeJSON(w, http.StatusOK, resp)
}

// CatalogResponse is GET /v1/catalog output (§4.5.2 merged-view glob
// resolution for the client-side load_domain merge). ids carries the
// flat visible-ID list; artifacts carries the lean per-artifact descriptor a
// consumer needs to render a registry artifact pulled in by a workspace-local
// DOMAIN.md include: without a load_artifact round-trip. No manifest body
// rides along.
type CatalogResponse struct {
	Ids       []string       `json:"ids"`
	Artifacts []CatalogEntry `json:"artifacts"`
}

// CatalogEntry is one /v1/catalog artifact: id, type, and short summary.
type CatalogEntry struct {
	ID      string `json:"id"`
	Type    string `json:"type,omitempty"`
	Summary string `json:"summary,omitempty"`
	// Layer is the caller's serving layer of the artifact, absent for a row
	// an earlier release stored with no layer (§7.3.6 Catalog read).
	Layer string `json:"layer,omitempty"`
}

// handleCatalog serves §4.5.2 GET /v1/catalog?scope=<path>, returning the
// visible artifact catalog under the scope prefix (IDs plus lean descriptors),
// visibility-filtered per caller. The client-side load_domain merge resolves a
// workspace-local DOMAIN.md's globs over this set unioned with the overlay.
func (s *Server) handleCatalog(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
		return
	}
	entries, err := s.core.Catalog(r.Context(), s.identity(r), r.URL.Query().Get("scope"))
	if err != nil {
		s.writeCoreError(w, r, err)
		return
	}
	resp := CatalogResponse{
		Ids:       make([]string, 0, len(entries)),
		Artifacts: make([]CatalogEntry, 0, len(entries)),
	}
	for _, e := range entries {
		resp.Ids = append(resp.Ids, e.ID)
		resp.Artifacts = append(resp.Artifacts, CatalogEntry{ID: e.ID, Type: e.Type, Summary: e.Summary, Layer: e.Layer})
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleSearchDomains(w http.ResponseWriter, r *http.Request) {
	// Charge the request's tenant under the record routing carried; an
	// unrouted request carries none and is charged at the deployment defaults.
	// Spec: §4.7.8, §6.3.1
	if !s.quota.AllowSearch(s.core.TenantFor(r.Context()), tenantQuotaFrom(r.Context())) {
		writeQuotaError(w, "quota.search_qps_exceeded", "tenant search QPS budget exhausted")
		return
	}
	q := r.URL.Query()
	res, err := s.core.SearchDomains(r.Context(), s.identity(r), core.SearchDomainsOptions{
		Query: q.Get("query"),
		Scope: q.Get("scope"),
		TopK:  atoiOr(q.Get("top_k"), 10),
	})
	if err != nil {
		s.writeCoreError(w, r, err)
		return
	}
	resp := SearchResponse{Query: res.Query, TotalMatched: res.TotalMatched}
	for _, d := range res.Domains {
		resp.Domains = append(resp.Domains, DomainDescriptor{
			Path: d.Path, Name: d.Name, Description: d.Description,
			Keywords: d.Keywords, Score: d.Score,
		})
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleSearchArtifacts(w http.ResponseWriter, r *http.Request) {
	varyByClient(w)
	if !s.quota.AllowSearch(s.core.TenantFor(r.Context()), tenantQuotaFrom(r.Context())) {
		writeQuotaError(w, "quota.search_qps_exceeded", "tenant search QPS budget exhausted")
		return
	}
	q := r.URL.Query()
	tags := []string{}
	if t := q.Get("tags"); t != "" {
		tags = splitCSV(t)
	}
	// spec: §4.7.2 — as_admin=1 requests the admin diagnostic visibility
	// override on search, gated the same way as load_artifact.
	asAdmin := isTrue(q.Get("as_admin"))
	if asAdmin {
		if err := s.requireAdmin(r); err != nil {
			writeError(w, http.StatusForbidden, "auth.forbidden", err.Error())
			return
		}
	}
	res, err := s.core.SearchArtifacts(r.Context(), s.identity(r), core.SearchArtifactsOptions{
		Query: q.Get("query"),
		Type:  q.Get("type"),
		Scope: q.Get("scope"),
		Tags:  tags,
		TopK:  atoiOr(q.Get("top_k"), 10),
		// spec: §7.6 — search_artifacts accepts session_id.
		SessionID: q.Get("session_id"),
		AsAdmin:   asAdmin,
		// spec: §7.2 — the attestation outcome filter.
		AttestationOutcome: q.Get("attestation_outcome"),
	})
	if err != nil {
		s.writeCoreError(w, r, err)
		return
	}
	resp := SearchResponse{Query: res.Query, TotalMatched: res.TotalMatched}
	for _, a := range res.Results {
		// spec: §5 / §7.6.1 — search_artifacts returns descriptors carrying the
		// artifact's frontmatter (the §7.6.1 {id, type, version, score,
		// frontmatter} read-CLI/SDK schema). Only the manifest body stays at the
		// registry until load_artifact; the descriptor has no body field, so
		// nothing about the body rides along. The MCP bridge drops frontmatter
		// for the lean agent-facing surface (§3.2/§5).
		resp.Results = append(resp.Results, descriptorOf(a))
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDependents(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", "id is required")
		return
	}
	edges, err := s.core.DependentsOf(r.Context(), s.identity(r), id)
	if err != nil {
		s.writeCoreError(w, r, err)
		return
	}
	out := []map[string]string{}
	for _, e := range edges {
		out = append(out, map[string]string{
			"from": e.From, "to": e.To, "kind": e.Kind,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"edges": out})
}

// handleReembed runs the §4.7 reembed flow over the tenant. POST
// /v1/admin/reembed?artifact=<id>&version=<v>&only_missing=true to
// scope to one artifact or limit to artifacts without a current
// embedding. The pass is authorized by the per-tenant admin role
// (§4.7.2) and is a §13.2.1 write endpoint, so a caller without the role
// is rejected with auth.forbidden and a read-only registry rejects the
// request with registry.read_only. A deployment that authenticates no
// caller sets WithUnauthenticatedReembed, which skips the role check, and a
// public-mode registry requires the operator token instead (§13.10).
func (s *Server) handleReembed(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
		return
	}
	// A store failure inside requireAdmin is reported as 403 auth.forbidden,
	// mirroring handleAdminGrants and handleAdminShowEffective: an
	// authorization the registry cannot evaluate denies rather than admits.
	if err := s.authorizeOperatorPass(r); err != nil {
		writeError(w, http.StatusForbidden, "auth.forbidden", err.Error())
		return
	}
	if rejectIfReadOnly(w, s.mode) {
		return
	}
	q := r.URL.Query()
	if id := q.Get("artifact"); id != "" {
		ver := q.Get("version")
		if ver == "" {
			writeError(w, http.StatusBadRequest, "registry.invalid_argument",
				"version is required when artifact is set")
			return
		}
		if err := s.core.ReembedOne(r.Context(), id, ver); err != nil {
			writeReembedError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"reembedded": map[string]string{"id": id, "version": ver},
		})
		return
	}
	opts := core.ReembedOptions{OnlyIfMissing: q.Get("only_missing") == "true"}
	// spec: §4.7 `--since <timestamp>` — RFC3339 cutoff on IngestedAt.
	if since := q.Get("since"); since != "" {
		ts, perr := time.Parse(time.RFC3339, since)
		if perr != nil {
			writeError(w, http.StatusBadRequest, "registry.invalid_argument",
				"since must be an RFC3339 timestamp: "+perr.Error())
			return
		}
		opts.Since = ts
	}
	res, err := s.core.Reembed(r.Context(), opts)
	if err != nil {
		writeReembedError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, publicReembedResult(r, res))
}

// reembedResponse is the wire form of a re-embed pass: the result, with each
// failure's reason replaced by its fixed text, and the trace ID the failures'
// errors are logged under, present when the pass has a failure.
type reembedResponse struct {
	*core.ReembedResult
	TraceID string `json:"trace_id,omitempty"`
}

// publicReembedResult replaces each failure's reason, which holds the
// embedding provider's, the vector backend's, or the metadata store's error,
// with the fixed text ingest uses for the same failure, ReasonDomainEmbedFailed
// for a DOMAIN.md row and ReasonEmbedFailed for an artifact, and logs the
// error under the request's trace ID.
//
// Spec: §6.10 (Internal failures), §4.7
func publicReembedResult(r *http.Request, res *core.ReembedResult) reembedResponse {
	out := reembedResponse{ReembedResult: res}
	for i, f := range res.Failed {
		public := ingest.ReasonEmbedFailed
		if core.IsDomainVectorVersion(f.Version) {
			public = ingest.ReasonDomainEmbedFailed
		}
		res.Failed[i].Reason = publicReason(r, &out.TraceID, f.ArtifactID+"@"+f.Version, f.Reason, public)
	}
	return out
}

// writeReembedError answers a failed re-embed. A registry with no vector
// search configured fails every re-embed until the operator changes the
// configuration, so it gets its own non-retryable code; any other failure
// is a dependency failure the caller may retry.
//
// Spec: §4.7, §6.10
func writeReembedError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, core.ErrReembedUnavailable) {
		writeError(w, http.StatusNotFound, "registry.reembed_unavailable", err.Error())
		return
	}
	writeUnavailable(w, r, err)
}

// handleDomainAnalyze serves §4.5.5 GET /v1/domain/analyze?path=<>
// returning the per-subtree analysis report.
func (s *Server) handleDomainAnalyze(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
		return
	}
	path := r.URL.Query().Get("path")
	report, err := s.core.AnalyzeDomain(r.Context(), s.identity(r), path)
	if err != nil {
		s.writeCoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

// handleScopePreview serves §3.5 GET /v1/scope/preview. It rejects
// non-GET methods like the sibling read endpoints and maps the
// §3.5 tenant gate (expose_scope_preview: false) to 403
// config.scope_preview_disabled.
func (s *Server) handleScopePreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
		return
	}
	preview, err := s.core.PreviewScope(r.Context(), s.identity(r))
	if err != nil {
		if errors.Is(err, core.ErrScopePreviewDisabled) {
			writeError(w, http.StatusForbidden, "config.scope_preview_disabled",
				"scope preview is disabled for this tenant")
			return
		}
		s.writeCoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, preview)
}

// DeprecationWarningHeader carries the §4.7.4 deprecation warning on a HEAD
// revalidation of a load that returns one (§7.2).
const DeprecationWarningHeader = "X-Podium-Deprecation-Warning"

// The §7.2 load_artifact headers. DeliveryRecordHeader is the request header
// that selects the delivery record version; the others report, on a HEAD, the
// serving layer and the served version's ingest time beside
// X-Podium-Content-Hash and X-Podium-Version.
const (
	DeliveryRecordHeader   = "X-Podium-Delivery-Record"
	LayerHeader            = "X-Podium-Layer"
	ArtifactRevisionHeader = "X-Podium-Artifact-Revision"
)

func (s *Server) handleLoadArtifact(w http.ResponseWriter, r *http.Request) {
	varyByClient(w)
	// §6.5: GET materializes; HEAD revalidates the MCP resolution cache by
	// returning the resolved content hash in a header without a body.
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "registry.method_not_allowed", "method not allowed: "+r.Method)
		return
	}
	if !s.allowMaterialize(r.Context()) {
		writeQuotaError(w, "quota.materialize_rate_exceeded", materializeQuotaMessage)
		return
	}
	q := r.URL.Query()
	id := q.Get("id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", "id is required")
		return
	}
	// Spec: §7.2 (Load request) — id is a bare canonical ID, so a client
	// sends a layer-qualified reference as its parts rather than in id.
	if strings.Contains(id, "@") {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument",
			"id must be a bare canonical ID: send the layer in layer and the version in version")
		return
	}
	// spec: §4.7.2 — as_admin=1 requests the admin diagnostic visibility
	// override. Gate it at the handler so a non-admin caller gets a 403
	// auth.forbidden rather than a silent normal-visibility load; core
	// re-checks the grant before bypassing visibility.
	asAdmin := isTrue(q.Get("as_admin"))
	if asAdmin {
		if err := s.requireAdmin(r); err != nil {
			writeError(w, http.StatusForbidden, "auth.forbidden", err.Error())
			return
		}
	}
	recordVersion := version.RequestedRecordVersionLines(r.Header.Values(DeliveryRecordHeader))
	ifNoneMatch := r.Header.Get("If-None-Match")
	res, err := s.core.LoadArtifact(r.Context(), s.identity(r), id, core.LoadArtifactOptions{
		Version: q.Get("version"),
		// Spec: §7.2 (Load request) — a non-empty layer reads that layer's
		// copy; an empty one is treated as absent.
		Layer:   q.Get("layer"),
		AsAdmin: asAdmin,
		// Spec: §13.4 — a HEAD, and a GET the ETag branch below answers 304,
		// return no content and are answered from the resolved row without
		// stored-row admission. A GET carrying If-None-Match: * matches before
		// the validator is read, so it takes the admitted result.
		Revalidate: func(res *core.LoadArtifactResult) bool {
			if r.Method == http.MethodHead {
				return true
			}
			etag := validatorFor(res, recordVersion)
			return etag != "" && strings.TrimSpace(ifNoneMatch) != "*" && ifNoneMatchHit(ifNoneMatch, etag) &&
				res.DeprecationWarning == ""
		},
		// §5 load_artifact "Optional session_id"; §4.7.6 — within a
		// session the first `latest` lookup pins, so a later same-id
		// lookup resolves to the same version even after a newer ingest.
		// The batch-load path already honors this; wiring it here lets
		// the single-artifact GET (the MCP bridge's load_artifact) carry
		// the same session consistency.
		SessionID: q.Get("session_id"),
	})
	if err != nil {
		s.writeCoreError(w, r, err)
		return
	}
	// Spec: §7.2 (Response caching) — the entity tag names the served copy
	// and the record version the request asked for. A request that carries a
	// matching If-None-Match is served 304 Not Modified with no body, letting
	// the MCP client read its content-addressed cache instead of
	// re-downloading the manifest body and re-presigning resources. The check
	// runs for GET and HEAD alike and before any resource presigning so a
	// revalidated hit avoids that work.
	// Spec: §7.2 (Deprecation members) — a load that carries a §4.7.4 warning
	// is answered in full even when the validator matches. The warning can
	// change while the content hash does not, when a newer version is
	// deprecated, and a 304 would let the consumer serve its cached record
	// without it.
	if etag := validatorFor(res, recordVersion); etag != "" {
		w.Header().Set("ETag", etag)
		if ifNoneMatchHit(ifNoneMatch, etag) && res.DeprecationWarning == "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	// §6.5 HEAD revalidation: report the resolved content hash (and version)
	// in headers so the MCP cache confirms an unchanged artifact without
	// downloading the manifest body or presigning resources.
	if r.Method == http.MethodHead {
		w.Header().Set("X-Podium-Content-Hash", res.ContentHash)
		if res.Version != "" {
			w.Header().Set("X-Podium-Version", res.Version)
		}
		// Spec: §7.2 (Load request) — the serving layer, absent for a row
		// that records none, and the served version's ingest time.
		if res.Layer != "" {
			w.Header().Set(LayerHeader, res.Layer)
		}
		w.Header().Set(ArtifactRevisionHeader, res.ArtifactRevision)
		// Spec: §7.2, §6.5 — the warning tells a revalidating consumer that
		// its cached record does not carry the lifecycle signal of this load.
		if res.DeprecationWarning != "" {
			w.Header().Set(DeprecationWarningHeader, res.DeprecationWarning)
		}
		w.WriteHeader(http.StatusOK)
		return
	}
	resp := LoadArtifactResponse{
		ID:                 res.ID,
		Type:               res.Type,
		Version:            res.Version,
		ContentHash:        res.ContentHash,
		ManifestBody:       res.ManifestBody,
		Frontmatter:        string(res.Frontmatter),
		SkillRaw:           string(res.SkillRaw),
		Layer:              res.Layer,
		Overrides:          res.Overrides,
		Sensitivity:        res.Sensitivity,
		Deprecated:         res.Deprecated,
		ReplacedBy:         res.ReplacedBy,
		DeprecationWarning: res.DeprecationWarning,
		ArtifactRevision:   res.ArtifactRevision,
		PackageDigest:      res.PackageDigest,
		Attestations:       res.Attestations,
		AttestationOutcome: res.AttestationOutcome,
	}
	// Spec: §7.2 (Delivery record version) — a version 3 response says so.
	if recordVersion == version.DeliveryRecordV3 {
		resp.DeliveryRecord = recordVersion
	}
	// Spec: §7.2 (Record fields) — only a version 3 response serves the
	// digests its record frames.
	contentDigest, resourceDigests := servedDigests(res, recordVersion)
	resp.ContentDigest = contentDigest
	// Spec: §4.7.10 — attest the record before the manifest-body channel
	// clears the inline document, because the record frames the served
	// document whichever channel carries it.
	deliveryHash, deliverySig, err := s.attestDelivery(r.Context(), res, recordVersion)
	if err != nil {
		writeUnavailable(w, r, err)
		return
	}
	resp.DeliveryHash, resp.DeliverySignature = deliveryHash, deliverySig
	// §7.2 data plane: each resource's source follows where admission read
	// its bytes (see attachResources).
	if err := s.attachResources(r.Context(), &resp, res.Resources, resourceDigests, res.AdmittedInline); err != nil {
		writeUnavailable(w, r, err)
		return
	}
	// §6.6/§7.2: when the canonical manifest body exceeds the inline cutoff,
	// deliver it via a presigned URL instead of inline so the control-plane
	// response stays small.
	if err := s.attachManifestBody(r.Context(), &resp, res); err != nil {
		writeUnavailable(w, r, err)
		return
	}
	if asAdmin {
		markAdminObjectLinks(&resp)
	}
	writeJSON(w, http.StatusOK, resp)
}

// validatorFor returns the entity tag of a load_artifact response that serves
// res with a delivery record of recordVersion, on a full response, a HEAD,
// and a 304 alike: the content hash followed by `+` and the fingerprint of the
// per-copy members. The Revalidate predicate and the ETag branch both read it,
// so the §13.4 admission bypass is taken for a GET only when the ETag branch
// answers 304. A change to the validator lands in both decisions at once. A
// revalidation whose attestation members could not be read, and a result with
// no content hash, have no tag.
//
// Spec: §7.2 (Response caching), §13.4
func validatorFor(res *core.LoadArtifactResult, recordVersion int) string {
	if res.ProvenanceUnavailable || res.ContentHash == "" {
		return ""
	}
	return `"` + res.ContentHash + "+" + responseFingerprint(res, recordVersion) + `"`
}

// fingerprintMembers is the object whose JSON encoding the entity tag's
// fingerprint digests: the members in the order §7.2 fixes, each as the
// response serves it and null when the response omits it.
type fingerprintMembers struct {
	DeliveryRecord     int                         `json:"delivery_record"`
	Layer              *string                     `json:"layer"`
	ArtifactRevision   *string                     `json:"artifact_revision"`
	Overrides          []string                    `json:"overrides"`
	Attestations       []core.AttestationReference `json:"attestations"`
	AttestationOutcome *core.ServedOutcome         `json:"attestation_outcome"`
}

// responseFingerprint is the first 32 hexadecimal digits of the SHA-256 digest
// of the per-copy members of a response that serves res with a delivery record
// of recordVersion. Two copies that share a content hash differ in the layer
// or the ingest time, so their tags differ; a record cached as version 2 and
// revalidated by a request for version 3 differs in delivery_record.
//
// Spec: §7.2 (Response caching)
func responseFingerprint(res *core.LoadArtifactResult, recordVersion int) string {
	m := fingerprintMembers{
		DeliveryRecord:     recordVersion,
		Layer:              presentString(res.Layer),
		ArtifactRevision:   presentString(res.ArtifactRevision),
		AttestationOutcome: res.AttestationOutcome,
	}
	if len(res.Overrides) > 0 {
		m.Overrides = res.Overrides
	}
	if len(res.Attestations) > 0 {
		m.Attestations = res.Attestations
	}
	// The members are strings, a number, and plain structs of strings and
	// integers, which encoding/json always encodes, so Marshal returns no
	// error.
	b, _ := json.Marshal(m)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

// presentString returns nil for a member the response omits and a pointer to
// v otherwise, so the fingerprint encodes an omitted member as null.
func presentString(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

// ifNoneMatchHit reports whether an If-None-Match request header matches the
// artifact's ETag. It accepts the wildcard `*`, a comma-separated list of
// entity tags, and weak validators (`W/"..."`), comparing on the opaque tag
// value per RFC 7232. The MCP client sends the single content-hash ETag it
// cached, so the common case is one entry.
func ifNoneMatchHit(ifNoneMatch, etag string) bool {
	if ifNoneMatch == "" {
		return false
	}
	if strings.TrimSpace(ifNoneMatch) == "*" {
		return true
	}
	want := strings.TrimPrefix(etag, "W/")
	for _, candidate := range strings.Split(ifNoneMatch, ",") {
		c := strings.TrimSpace(candidate)
		c = strings.TrimPrefix(c, "W/")
		if c == want {
			return true
		}
	}
	return false
}

// attachResources places each §4.4 bundled resource of an admitted load
// result in the §7.2 inline set or the large set. The source follows the
// admitted ref's Inline, which records where §13.4 admission read the body:
//
//   - Inline set, at any size: served from those bytes. A ref whose Inline is
//     set is never presigned, because admission bound the key to the inline
//     bytes and read no object under it.
//   - Inline nil and above objectstore.InlineCutoff: a presigned link to the
//     object admission read.
//   - Inline nil and at or below the cutoff: the body admission read and
//     bound (admitted, keyed by path). The object is not read again, so a
//     body that changed in object storage after the check is never served
//     beside a record that frames the admitted digests.
//
// A server with no object store answers a presigned ref with an error, and a
// small object-held ref that admission did not read is refused rather than
// read unchecked. digests holds the resource content digests a version 3
// record frames, keyed by path, and is nil for a version 2 record; each link
// carries its path's value as content_digest.
//
// Spec: §4.1, §7.2, §13.4.
func (s *Server) attachResources(ctx context.Context, resp *LoadArtifactResponse, refs []store.ResourceRef, digests map[string]string, admitted map[string][]byte) error {
	for _, ref := range refs {
		if ref.Inline == nil && ref.Size > objectstore.InlineCutoff {
			link, err := s.presignResource(ctx, ref)
			if err != nil {
				return err
			}
			link.ContentDigest = digests[ref.Path]
			if resp.LargeResources == nil {
				resp.LargeResources = map[string]LargeResourceLink{}
			}
			resp.LargeResources[ref.Path] = link
			continue
		}
		body, err := inlineBytes(ref, admitted)
		if err != nil {
			return err
		}
		if resp.Resources == nil {
			resp.Resources = map[string]string{}
		}
		resp.Resources[ref.Path] = string(body)
	}
	encodeBinaryInlineResources(resp)
	return nil
}

// encodeBinaryInlineResources base64-encodes the inline resource set and
// sets resources_base64 when any inline payload is not valid UTF-8
// (§4.1). encoding/json replaces invalid UTF-8 bytes in a Go
// string with the U+FFFD replacement character, which silently corrupts a
// binary bundled resource on the wire. The resources_base64 flag is
// response-wide, so one binary resource forces the whole inline set to
// base64; the consumer decode path is all-or-nothing to match.
func encodeBinaryInlineResources(resp *LoadArtifactResponse) {
	for _, v := range resp.Resources {
		if utf8.ValidString(v) {
			continue
		}
		for k, b := range resp.Resources {
			resp.Resources[k] = base64.StdEncoding.EncodeToString([]byte(b))
		}
		resp.ResourcesB64 = true
		return
	}
}

// attachManifestBody realizes the §6.6 presigned manifest-body channel.
// When the canonical manifest document (the verbatim SKILL.md for a skill,
// the ARTIFACT.md bytes otherwise) exceeds objectstore.InlineCutoff and an
// object store is configured, it uploads the document keyed by its sha256
// (idempotent, deduplicated by content), presigns it, and returns the
// reference in ManifestBodyURL while clearing the inline ManifestBody and
// the canonical-document field. Below the cutoff, or without an object
// store (the §13.11 standalone-without-storage mode), the body stays inline.
//
// Every manifest above the cutoff takes the channel. The §4.7.10 delivery hash
// frames the served document itself, so the bytes the URL delivers are the
// bytes the consumer hashes. A response that carries a version 3 record also
// serves the document's SHA-384 digest as the link's content_digest, computed
// from the in-memory document like its content_hash.
func (s *Server) attachManifestBody(ctx context.Context, resp *LoadArtifactResponse, res *core.LoadArtifactResult) error {
	if s.objectStore == nil {
		return nil
	}
	doc := core.CanonicalManifestDoc(res.Type, res.Frontmatter, res.SkillRaw)
	if len(doc) <= objectstore.InlineCutoff {
		return nil
	}
	key := core.ManifestBodyKey(doc)
	// Idempotent, content-addressed upload: skip the Put when the object is
	// already present so the hot path costs a Stat rather than a re-upload.
	if _, err := s.objectStore.Stat(ctx, key); errors.Is(err, objectstore.ErrNotFound) {
		if err := s.objectStore.Put(ctx, key, doc, "text/markdown"); err != nil {
			return fmt.Errorf("upload manifest body: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("stat manifest body: %w", err)
	}
	url, err := s.objectStore.Presign(ctx, key, s.presignTTL)
	if err != nil {
		return fmt.Errorf("presign manifest body: %w", err)
	}
	resp.ManifestBodyURL = &LargeResourceLink{
		URL:         url,
		ContentHash: "sha256:" + key,
		Size:        int64(len(doc)),
		ContentType: "text/markdown",
	}
	// Spec: §7.2 (Record fields) — the link of a version 3 response carries
	// the linked bytes' resource content digest.
	if resp.DeliveryRecord == version.DeliveryRecordV3 {
		resp.ManifestBodyURL.ContentDigest = version.ResourceContentDigest(doc)
	}
	// §6.6: clear the inline copies so the large body does not also travel
	// inline. ManifestBody is a substring of the canonical document the URL
	// now carries, so leaving either inline would defeat the cutoff.
	resp.ManifestBody = ""
	if res.Type == string(manifest.TypeSkill) {
		resp.SkillRaw = ""
	} else {
		resp.Frontmatter = ""
	}
	return nil
}

// presignResource builds a §7.2 large-resource link, presigning the
// object-store key (the bare content hash) for the consumer to fetch.
func (s *Server) presignResource(ctx context.Context, ref store.ResourceRef) (LargeResourceLink, error) {
	if s.objectStore == nil {
		return LargeResourceLink{}, fmt.Errorf("no object store configured for large resource %s", ref.Path)
	}
	url, err := s.objectStore.Presign(ctx, resourceKey(ref), s.presignTTL)
	if err != nil {
		return LargeResourceLink{}, fmt.Errorf("presign large resource %s: %w", ref.Path, err)
	}
	return LargeResourceLink{
		URL:         url,
		ContentHash: ref.ContentHash,
		Size:        ref.Size,
		ContentType: ref.ContentType,
	}, nil
}

// inlineBytes returns a small resource's bytes for inline delivery: the
// copy ingest stored on the record when present, otherwise the body §13.4
// admission read from object storage and bound to the ref. A ref with
// neither fails the load, which keeps the registry from serving bytes it did
// not check.
//
// Spec: §7.2 (data plane), §13.4
func inlineBytes(ref store.ResourceRef, admitted map[string][]byte) ([]byte, error) {
	if ref.Inline != nil {
		return ref.Inline, nil
	}
	if body, ok := admitted[ref.Path]; ok {
		return body, nil
	}
	return nil, fmt.Errorf("resource %s: admission read no body to serve inline", ref.Path)
}

// resourceKey is the object-store key for a resource: the content hash
// with the "sha256:" prefix stripped, which is what makes identical
// bytes deduplicate across artifact versions (§4.4).
func resourceKey(ref store.ResourceRef) string {
	return strings.TrimPrefix(ref.ContentHash, "sha256:")
}

// handleObjectsRoute serves bytes for the filesystem objectstore via
// /objects/{key}. The §13.10 spec clarifies this route's auth model:
// the URL bears no embedded signature; the consumer sends the same
// session token it used for /v1/load_artifact. Visibility is
// re-checked here so a caller cannot follow a previously-issued URL
// after losing access to the artifact.
func (s *Server) handleObjectsRoute(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
		return
	}
	const prefix = "/objects/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		writeError(w, http.StatusNotFound, "registry.not_found", "no such object")
		return
	}
	key := r.URL.Path[len(prefix):]
	if key == "" || strings.Contains(key, "..") {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", "invalid object key")
		return
	}
	if s.objectStore == nil {
		writeError(w, http.StatusNotFound, "registry.not_found", "no such object")
		return
	}

	// Spec: §13.12 (Filesystem backend), §4.7.2 — a link that a read under
	// the admin diagnostic override handed out carries the override. It is
	// gated as the read gates it, so a caller without the admin role gets
	// 403 auth.forbidden, and a link without it is checked against the
	// caller's own view whatever role the caller holds.
	asAdmin := isTrue(r.URL.Query().Get(adminOverrideParam))
	if asAdmin {
		if err := s.requireAdmin(r); err != nil {
			writeError(w, http.StatusForbidden, "auth.forbidden", err.Error())
			return
		}
	}
	// Re-check visibility on every fetch: the caller must currently see
	// an artifact that bundles these bytes (§4.4 deduplicates by content
	// hash, so any one visible owner authorizes the read). A caller who
	// has lost access can no longer follow a previously-issued URL.
	if _, ok := s.core.ResolveResourceOwner(r.Context(), s.identity(r), key, asAdmin); !ok {
		writeError(w, http.StatusNotFound, "registry.not_found", "no such object")
		return
	}
	// Spec: §7.2 (Response caching) — after the visibility check, a
	// revalidation whose tag names this content is answered 304 with no
	// body, so a browser that holds the bytes re-reads none of them.
	if writeContentTag(w, r, `"sha256:`+key+`"`) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	// HEAD reports size without reading the body (§7.2: the control plane
	// never streams large bytes it does not have to).
	if r.Method == http.MethodHead {
		info, err := s.objectStore.Stat(r.Context(), key)
		if err != nil {
			s.writeObjectStoreError(w, r, err)
			return
		}
		s.writeObjectHeaders(w, key, info)
		w.WriteHeader(http.StatusOK)
		return
	}

	// GET streams the bytes straight to the client instead of buffering
	// the whole resource in memory (§7.2).
	reader, info, err := s.objectStore.GetStream(r.Context(), key)
	if err != nil {
		s.writeObjectStoreError(w, r, err)
		return
	}
	defer func() { _ = reader.Close() }()
	s.writeObjectHeaders(w, key, info)
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, reader)
}

// writeObjectHeaders sets the §7.2 data-plane response headers: the
// content type (from the stored metadata, falling back to a generic
// type), the content length, and the X-Content-Hash the consumer
// verifies against.
func (s *Server) writeObjectHeaders(w http.ResponseWriter, key string, info objectstore.ObjectInfo) {
	contentType := info.ContentType
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size, 10))
	w.Header().Set("X-Content-Hash", "sha256:"+key)
	// Spec: §7.2 (Response caching), §13.12 — the route re-checks visibility
	// on every fetch, so the response is private and revalidated: a shared
	// cache would otherwise serve the bytes to a caller this route refuses,
	// and the caller's own cache to a caller who has since lost access. The
	// public header stays on the S3 backend, whose presigned URL any holder
	// can follow anyway.
	w.Header().Set("Cache-Control", privateRevalidateCacheControl)
}

// writeObjectStoreError maps an object-store read error to the §6.10
// envelope: a missing key is a 404, anything else a 500 that carries no text
// of the object store's error.
//
// Spec: §6.10 (Internal failures), §7.2
func (s *Server) writeObjectStoreError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, objectstore.ErrNotFound) {
		writeError(w, http.StatusNotFound, "registry.not_found", "object not found")
		return
	}
	writeUnavailable(w, r, err)
}

// ----- Helpers --------------------------------------------------------------

func (s *Server) identity(r *http.Request) layer.Identity {
	// §6.3.2: when a verifier is installed, the identity-verification
	// middleware has already verified the token and stored the caller
	// Identity on the context. Use it so handlers and the audit emitter
	// agree on one verified identity per request.
	if id, ok := verifiedIdentityFrom(r.Context()); ok {
		return id
	}
	id := s.resolveID(r)
	if s.publicMode {
		id.IsPublic = true
	}
	return id
}

// writeCoreError maps a core error to its §6.10 envelope. The 4xx arms carry
// the core error's text, which describes the request; the 5xx arms report a
// failure inside the registry with the code's fixed message and the request's
// trace ID, and log the error itself.
//
// Spec: §6.10 (Internal failures), §13.4
func (s *Server) writeCoreError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, core.ErrForbidden):
		// spec: §4.7.2 / §6.10 — an admin-gated operation (e.g. the
		// diagnostic visibility override) invoked without the admin role.
		writeError(w, http.StatusForbidden, "auth.forbidden", err.Error())
	case errors.Is(err, core.ErrInvalidArgument):
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
	case errors.Is(err, core.ErrDomainNotFound):
		writeError(w, http.StatusNotFound, "domain.not_found", err.Error())
	case errors.Is(err, core.ErrNotFound):
		writeError(w, http.StatusNotFound, "registry.not_found", err.Error())
	case errors.Is(err, core.ErrContentHashMismatch),
		errors.Is(err, core.ErrStoredSignatureMissing),
		errors.Is(err, core.ErrStoredSignatureInvalid):
		// Spec: §13.4 — a stored row that fails admission is refused with the
		// code its sentinel names. The condition is in the stored row, so the
		// same request fails identically until an operator repairs it.
		writeInternalError(w, r, http.StatusInternalServerError, admissionCode(err), err)
	default:
		writeUnavailable(w, r, err)
	}
}

func descriptorOf(a core.ArtifactDescriptor) ArtifactDescriptor {
	return ArtifactDescriptor{
		ID:          a.ID,
		Type:        a.Type,
		Version:     a.Version,
		Description: a.Description,
		Tags:        append([]string(nil), a.Tags...),
		Score:       a.Score,
		Sensitivity: a.Sensitivity,
		FoldedFrom:  a.FoldedFrom,
		Source:      a.Source,
		// spec: §7.6.1 — Frontmatter on search results, Summary on
		// notable entries; each is omitempty so it appears only where set.
		Frontmatter: a.Frontmatter,
		Summary:     a.Summary,
		Layer:       a.Layer,
		// spec: §7.2 — the served attestation outcome of the listed version.
		AttestationOutcome: a.AttestationOutcome,
	}
}

// domainDescriptorOf converts a core subdomain descriptor to the wire
// form, recursing so the §4.5.5 nested depth tree is preserved.
func domainDescriptorOf(d core.DomainDescriptor) DomainDescriptor {
	out := DomainDescriptor{Path: d.Path, Name: d.Name, Description: d.Description}
	for _, c := range d.Subdomains {
		out.Subdomains = append(out.Subdomains, domainDescriptorOf(c))
	}
	return out
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(body)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeErrorDetails(w, status, code, msg, nil)
}

// writeErrorDetails emits the §6.10 envelope with machine-readable
// details. The retryable flag and suggested_action are filled from the
// per-code registry (see enrichEnvelope) so every emission path reports
// them consistently.
func writeErrorDetails(w http.ResponseWriter, status int, code, msg string, details map[string]any) {
	e := ErrorResponse{Code: code, Message: msg, Details: details}
	enrichEnvelope(&e)
	writeJSON(w, status, e)
}

func atoiOr(s string, def int) int {
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return n
}

// isTrue reports whether a query-string flag is set to an affirmative
// value. The §4.7.2 as_admin override accepts both "1" (the documented
// form) and "true" for symmetry with the other boolean query flags.
func isTrue(s string) bool {
	return s == "1" || s == "true"
}

func splitCSV(s string) []string {
	out := []string{}
	cur := ""
	for i := 0; i < len(s); i++ {
		if s[i] == ',' {
			if cur != "" {
				out = append(out, cur)
			}
			cur = ""
			continue
		}
		cur += string(s[i])
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}
