package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/internal/repourl"
	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/layer/layerid"
	"github.com/lennylabs/podium/pkg/layer/source"
	"github.com/lennylabs/podium/pkg/layer/webhook"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/spi"
	"github.com/lennylabs/podium/pkg/store"
)

// DefaultMaxUserLayers is the §7.3.1 / §1.4 default cap on
// user-defined layers per identity: "Default cap: 3 user-defined
// layers per identity, configurable per tenant." A non-zero per-tenant
// store.Quota.MaxUserLayers overrides it, and a zero tenant value selects
// the WithMaxUserLayers deployment default when that is non-zero, else
// this value (§4.7.8).
const DefaultMaxUserLayers = 3

// LayerEndpoint serves the §7.3.1 layer-management HTTP surface:
//
//	POST   /v1/layers          register a layer
//	GET    /v1/layers          list registered layers
//	DELETE /v1/layers?id=ID    unregister a layer
//	POST   /v1/layers/reorder  re-sequence the layer list
//
// Phase 10 plumbs admin authorization for admin-defined layers via
// the same AdminAuthorize check the core uses. User-defined layers
// (UserDefined=true) are registered by any authenticated caller and
// implicitly visible only to the registrant.
type LayerEndpoint struct {
	store store.Store
	// vectorReset deletes a layer ID's vectors after a registration over a
	// row the store did not hold live (§8.4); nil deletes nothing.
	vectorReset LayerVectorResetFunc
	// recovery bounds restore to the §8.4 recovery window.
	recovery recoveryWindow
	// tenantID is the tenant a single-tenant endpoint serves. A multi-tenant
	// endpoint never reads it, because the tenant there is the one §6.3.1
	// routes each request to; tenant is its only reader.
	tenantID string
	// multiTenant makes the endpoint resolve its tenant from the request
	// context. WithTenantRouting sets it and nothing clears it.
	multiTenant bool
	// publicMode marks a registry started in public mode. There the admin
	// callback is the operator token check (§7.3.1), so the endpoint refuses
	// a write that fails it before reading the body, and the layer list stays
	// whole for every caller rather than following the callback.
	// WithPublicMode sets it and nothing clears it.
	publicMode bool
	// unappliedVisibility marks a registry that applies no layer visibility
	// because it verifies no caller: public mode, or no request-time
	// identity verifier (§4.6, No-identity bypass). The write responses then
	// warn about a layer whose declaration the registry does not apply.
	// WithUnappliedVisibility sets it and nothing clears it.
	unappliedVisibility bool
	// operatorToken is the §13.12 PODIUM_OPERATOR_TOKEN a public-mode write
	// must carry; WithPublicMode sets it, and empty refuses every write.
	operatorToken string
	mode          *ModeTracker
	// authAdmin returns nil when the caller is permitted to mutate
	// admin-defined layers. Tests inject a no-op; production wires
	// the registry's AdminAuthorize.
	authAdmin func(*http.Request) error
	// identify resolves the caller identity. It backs the §4.6 rule
	// that a user-defined layer's owner is the authenticated
	// registrant, and the §7.3.1 layer read, which refuses a
	// credential that failed verification. A verification failure is
	// returned rather than swallowed; the paths that raise no
	// authentication error of their own read it through caller.
	// Defaults to an anonymous caller.
	identify func(*http.Request) (layer.Identity, error)
	// directory expands a layer's `groups:` filter into member subjects for
	// the §4.6 predicate the layer read and the write refusals evaluate,
	// against the directory of the tenant the request is routed to (§4.7.1,
	// §6.3.1). serverboot wires the SCIM directory here, the same one the
	// registry reads. Nil leaves group membership to the caller's own JWT
	// claims.
	directory layer.DirectoryResolver
	// clock is the time source of the reingest answer's queued_at. Nil uses
	// the wall clock; WithClock sets it so a test can fix the instant.
	clock clock.Clock
	// webhookMAC hashes every inbound webhook body under the placeholder
	// secret (§7.3.1 Inbound webhook refusals). It is placeholderMAC; a test
	// wraps it to count the work a delivery does.
	webhookMAC func(body []byte)
	// maxBody is PODIUM_REQUEST_MAX_BODY_BYTES, the largest request body
	// the layer, erase, and webhook routes read (§7.2.1). The zero value is
	// DefaultMaxRequestBodyBytes.
	maxBody bodyLimit
	// defaultLayerVisibility is the fallback applied at register
	// time when an admin-defined layer arrives with no explicit
	// visibility. One of "public" | "organization" | "private".
	defaultLayerVisibility string
	// maxUserLayers is the §4.7.8 deployment default for the per-identity
	// user-defined-layer cap. It applies to a tenant whose max_user_layers
	// is zero. Zero selects DefaultMaxUserLayers, and a negative value
	// disables the cap for zero-valued tenants. See effectiveLayerCap.
	maxUserLayers int
	// auditSink records §8.1 layer.config_changed (admin-defined) and
	// layer.user_registered (personal) events on register, unregister, and
	// reorder. It is the §8.3 registry stream, whose destination list can
	// name a file, HTTP and OTLP receivers, and stdout. Nil is a no-op.
	auditSink audit.Sink
	// publishEvent fans a §7.5.4 layer.config_changed onto the registry event
	// bus so a `podium sync --watch` subscriber re-resolves its profile. It
	// is distinct from auditSink, which records the §8.1 event for an
	// operator rather than waking a client. Nil is a no-op, which is the
	// deployment that wires no event bus.
	publishEvent ingest.EventEmitter
	// eraseStream is the §8.3 registry stream, set only when its list names
	// a file destination. The §8.5 erasure pass rewrites that file's hash
	// chain in place (audit.EraseUser) and forwards the closing user.erased
	// to the stream's other destinations. It is nil for a stream with no
	// file destination, where each receiving system owns erasure of the
	// records it holds. spec: §8.3, §8.5.
	eraseStream *audit.Stream
	// reingestRunner runs the §7.3.1 ingest pipeline for a resolved layer
	// (the manual reingest and inbound-webhook triggers). serverboot wires
	// it with the source-provider resolver, linter, event publisher, audit
	// emitter, and freeze windows. Nil leaves the endpoint in record-intent
	// mode (the queue-only response) for harnesses that do not wire ingest.
	reingestRunner ReingestRunner
	// trustPolicyChanged runs the §4.7.11 re-evaluation of a layer whose
	// trust policy a register or an update changed. Nil runs none, and the
	// layer's next ingest cycle re-evaluates it.
	trustPolicyChanged func(ctx context.Context, cfg store.LayerConfig, caller string)
	// publicBaseURL is the deployment's externally reachable base URL
	// (PODIUM_PUBLIC_URL, else http://<bind>). register advertises an absolute
	// webhook URL built from it so the §14.10 CLI prints a URL a developer can
	// paste into a Git host. Empty falls back to the relative path. spec: §14.10.
	publicBaseURL string
	// notify delivers a §9.1 operational notification when the manual reingest or
	// inbound-webhook trigger fails to ingest a layer (spec §9: "Delivery for
	// ingest-failure and operational notifications"). serverboot wires it to the
	// configured PODIUM_NOTIFICATION_PROVIDER. Nil leaves the failure path
	// notification-free (the de facto standalone default unless a provider is set).
	notify NotificationFunc
	// afterErase runs after an erasure rewrites the file-backed audit chain.
	// serverboot wires the §8.6 re-anchor so the rewritten head is anchored
	// immediately rather than at the next periodic tick. Nil skips it.
	afterErase func(context.Context)
	// trustInstances reports the Sigstore instances the registry configures,
	// which the §4.7.11 policy rules read. Nil knows public-good alone.
	trustInstances layer.TrustInstances
	// trustDefault is PODIUM_LAYER_TRUST_DEFAULT, which the no-requirement
	// rule reads at the endpoints. Empty is none.
	trustDefault string
	// trustFloors returns the §4.7.11 trust floor of a tenant, which a
	// registration and an update that carries a trust member meet. Nil sets
	// no floor.
	trustFloors layer.TrustFloors
	// declaredLayer reports whether a layer is declared in registry.yaml,
	// whose declaration alone sets its trust policy. Nil declares none.
	declaredLayer func(tenantID, id string) bool
	// sourceProvider resolves the source provider of a layer's source type,
	// whose lineage declaration decides whether a mark reset takes
	// to_commit. Nil resolves the built-in providers.
	sourceProvider func(sourceType string) (source.Provider, error)
}

// NotificationFunc delivers one §9.1 operational notification. It mirrors
// core.NotificationFunc so serverboot can wire the same provider into both the
// registry and the layer endpoint without this package importing core. The
// registry keeps running on a delivery outage; the failure response is written
// regardless of whether the notification succeeds.
type NotificationFunc func(ctx context.Context, severity, title, body string, tags map[string]string)

// BreakGlass carries a §4.7.2 break-glass override supplied on the manual
// reingest path (`podium layer reingest <id> --break-glass --justification
// <text>`). The ingest pipeline requires a non-empty justification and two
// distinct approvers before a freeze window is bypassed.
type BreakGlass struct {
	Justification string
	Approvers     []string
}

// ReingestRunner runs the §7.3.1 ingest pipeline for one layer and returns
// the result summary. bg is non-nil when the caller passed a break-glass
// override on the manual reingest path. A nil runner leaves the endpoint in
// record-intent mode.
type ReingestRunner func(ctx context.Context, cfg store.LayerConfig, bg *BreakGlass) (*ingest.Result, error)

// WithReingestRunner installs the ingest-pipeline driver the manual reingest
// and inbound-webhook handlers invoke. Without it, those handlers only record
// the intent (the queue-only response).
func (e *LayerEndpoint) WithReingestRunner(fn ReingestRunner) *LayerEndpoint {
	e.reingestRunner = fn
	return e
}

// WithNotifier installs the §9.1 operational-notification sink fired when a
// reingest fails. serverboot passes the configured NotificationProvider so an
// operator is alerted on an ingest-failure (spec §9). Without it the failure
// path writes the error envelope but sends no notification.
func (e *LayerEndpoint) WithNotifier(fn NotificationFunc) *LayerEndpoint {
	e.notify = fn
	return e
}

// WithDefaultVisibility installs the §4.6 fallback visibility for
// admin-defined layers that arrive at register time without
// explicit visibility settings.
func (e *LayerEndpoint) WithDefaultVisibility(v string) *LayerEndpoint {
	e.defaultLayerVisibility = v
	return e
}

// WithPublicBaseURL installs the deployment's externally reachable base URL so
// register advertises an absolute webhook URL (§14.10 step 3). serverboot
// passes the resolved public URL (PODIUM_PUBLIC_URL, else http://<bind>). An
// empty value leaves the webhook URL relative.
func (e *LayerEndpoint) WithPublicBaseURL(u string) *LayerEndpoint {
	e.publicBaseURL = u
	return e
}

// webhookURL returns the inbound Git-provider webhook endpoint for a git
// layer. When the deployment's public base URL is configured it returns an
// absolute URL a developer can paste into a Git host's webhook configuration;
// otherwise it falls back to the relative path.
//
// On a multi-tenant endpoint the path carries the layer's tenant ID before the
// layer ID, because a delivery carries no caller organization from which
// §6.3.1 could select the tenant. The caller passes the layer record's
// tenant, which is the store key rather than the tenant name. A single-tenant
// endpoint keeps the one-segment path.
//
// Each segment is percent-escaped as a single path segment. The §4.6 layer ID
// rule admits only characters a path segment carries as written, so the
// escape leaves a layer ID as it is; it stays for the tenant ID, which no such
// rule bounds, so a pasted URL always reaches the route.
//
// Spec: §7.3.1, §14.10 step 3 — "The CLI prints the webhook URL it would expect."
func (e *LayerEndpoint) webhookURL(tenantID, layerID string) string {
	path := "/v1/ingest/webhook/" + url.PathEscape(layerID)
	if e.multiTenant {
		path = "/v1/ingest/webhook/" + url.PathEscape(tenantID) + "/" + url.PathEscape(layerID)
	}
	if e.publicBaseURL == "" {
		return path
	}
	return strings.TrimRight(e.publicBaseURL, "/") + path
}

// NewLayerEndpoint returns an endpoint backed by the given store +
// tenant + read-only mode tracker.
func NewLayerEndpoint(s store.Store, tenantID string, mode *ModeTracker) *LayerEndpoint {
	return &LayerEndpoint{
		store: s, tenantID: tenantID, mode: mode,
		authAdmin:  func(*http.Request) error { return nil },
		identify:   func(*http.Request) (layer.Identity, error) { return layer.Identity{IsPublic: true}, nil },
		webhookMAC: placeholderMAC,
	}
}

// WithMaxRequestBodyBytes sets PODIUM_REQUEST_MAX_BODY_BYTES, the largest
// request body the endpoint reads. A value that is not positive keeps
// DefaultMaxRequestBodyBytes.
//
// Spec: §7.2.1 (Request body limit), §13.12
func (e *LayerEndpoint) WithMaxRequestBodyBytes(n int64) *LayerEndpoint {
	e.maxBody = bodyLimit(n)
	return e
}

// WithClock sets the time source of the reingest answer's queued_at. Nil
// restores the wall clock.
func (e *LayerEndpoint) WithClock(c clock.Clock) *LayerEndpoint {
	e.clock = c
	return e
}

// now returns the endpoint's current time in UTC.
func (e *LayerEndpoint) now() time.Time {
	if e.clock == nil {
		return time.Now().UTC()
	}
	return e.clock.Now().UTC()
}

// WithAdminAuth installs the admin-authorization callback. A callback error
// that wraps core.ErrUnavailable, a check the store could not answer, still
// denies, and reaches the caller as errAdminUnevaluable: the handlers write
// the refusal's text to the client, and the store error can name the
// database host or a schema. The store error is logged.
//
// Spec: §6.10 (Internal failures), §7.3.1
func (e *LayerEndpoint) WithAdminAuth(fn func(*http.Request) error) *LayerEndpoint {
	e.authAdmin = func(r *http.Request) error {
		err := fn(r)
		if errors.Is(err, core.ErrUnavailable) {
			log.Printf("layer admin authorization: %s", strconv.Quote(err.Error()))
			return errAdminUnevaluable
		}
		return err
	}
	return e
}

// WithPublicMode marks the endpoint as serving a registry in public mode,
// whose layer writes and erasure require token in X-Podium-Operator-Token.
// The endpoint checks the token itself rather than through the admin
// callback, so an endpoint built without WithAdminAuth, whose default
// callback admits everyone, still refuses a write without it. An empty token
// refuses every write.
//
// Spec: §7.3.1 (Operator token in public mode)
func (e *LayerEndpoint) WithPublicMode(token string) *LayerEndpoint {
	e.publicMode = true
	e.operatorToken = token
	return e
}

// refuseWithoutOperatorToken refuses a layer write or an erasure request on a
// public-mode registry when the admin callback, the operator token check
// there, does not admit it, and reports whether it refused. Each write
// handler calls it after the read-only and no-data tenant refusals and before
// it reads the body or any stored layer, so a caller without the token learns
// nothing about the stored layers and no other refusal precedes this one.
//
// Spec: §7.3.1 (Operator token in public mode), §8.5
func (e *LayerEndpoint) refuseWithoutOperatorToken(w http.ResponseWriter, r *http.Request) bool {
	if !e.publicMode {
		return false
	}
	if err := CheckOperatorToken(r, e.operatorToken); err != nil {
		writeError(w, http.StatusForbidden, "auth.forbidden", err.Error())
		return true
	}
	return false
}

// WithTenantRouting marks the endpoint as serving a multi-tenant registry. The
// registry routes each request to a tenant by §6.3.1 and attaches it with
// core.ContextWithTenant, and the endpoint acts in that tenant alone. A request
// carrying no routed tenant is unrouted: list returns no layers, every write
// is refused, and erasure acts in the routed tenant and refuses an unrouted
// request.
//
// Spec: §6.3.1, §7.3.1 (Tenant selection), §8.5
func (e *LayerEndpoint) WithTenantRouting() *LayerEndpoint {
	e.multiTenant = true
	return e
}

// tenant resolves the tenant a request acts in. A single-tenant endpoint
// always serves its bound tenant. A multi-tenant endpoint serves the tenant
// the request was routed to and reports false when there is none. It never
// falls back to the bound tenant there, because the bound tenant is a
// provisioned tenant, and the fallback would hand a caller whose organization
// names no tenant that tenant's layers.
//
// Spec: §7.3.1 (Tenant selection)
func (e *LayerEndpoint) tenant(ctx context.Context) (string, bool) {
	if !e.multiTenant {
		return e.tenantID, true
	}
	return core.TenantFromContext(ctx)
}

// requireTenant resolves the request's tenant for a layer write and refuses an
// unrouted request with 403 auth.forbidden. Callers run it before the admin
// callback, because on a registry started in public mode or with no identity
// provider that callback admits every caller, and no store refuses a write
// under a tenant that was never provisioned.
//
// Spec: §7.3.1 (Tenant selection)
func (e *LayerEndpoint) requireTenant(w http.ResponseWriter, r *http.Request) (string, bool) {
	tenantID, ok := e.tenant(r.Context())
	if !ok {
		writeError(w, http.StatusForbidden, "auth.forbidden", "request resolves to no tenant")
	}
	return tenantID, ok
}

// WithIdentityResolver installs the caller-identity resolver used to
// derive a user-defined layer's owner from the authenticated registrant and
// to resolve the §7.3.1 layer read. A resolver that reports a verification
// failure returns it, so the list read can refuse that credential with the
// §6.10 envelope the failure already carries.
func (e *LayerEndpoint) WithIdentityResolver(fn func(*http.Request) (layer.Identity, error)) *LayerEndpoint {
	e.identify = fn
	return e
}

// WithGroupResolver installs the §4.6 group expander the layer read evaluates
// its `groups:` filters through, against the directory of the tenant the read
// serves. serverboot passes the same SCIM expander it gives the registry, so
// a group-scoped layer resolves identically on the layer list and in the
// composed view. Without it, group membership is read from the caller's own
// claims alone.
//
// Spec: §4.7.1, §6.3.1
func (e *LayerEndpoint) WithGroupResolver(fn layer.DirectoryResolver) *LayerEndpoint {
	e.directory = fn
	return e
}

// readableBy narrows a stored layer list to what the caller may read under
// the §7.3.1 layer read rule. It is the read counterpart of
// authorizeLayerWrite and takes its admin arm from the same authAdmin
// callback, so one deployment condition decides both reads and writes.
//
// A caller the callback admits reads the tenant's whole list. That is the
// §4.7.2 tenant admin, and it is also every caller on a registry started
// with no identity provider configured, because the callback serverboot
// installs admits unconditionally there. That second case is what keeps the
// standalone layer panel populated for a caller with no subject. On a
// registry in public mode the callback is the operator token check, so the
// endpoint's publicMode flag returns the whole list instead.
//
// Any other caller must resolve a verified subject. The guard runs before
// layer.VisibleWith and is load-bearing rather than defensive: a deployment
// that installs no request-time verifier resolves layer.Identity{IsPublic:
// true}, and VisibleWith short-circuits to visible for that identity, so
// evaluating the predicate first would hand the whole tenant to a caller a
// refusing admin callback just turned away. That is the deployment setting
// PODIUM_IDENTITY_PROVIDER=external. A credential that failed
// verification never reaches here: the caller was refused before this helper
// ran.
//
// An authAdmin error of any kind, including the store failure
// core.AdminAuthorize reports as ErrUnavailable, takes the non-admin path.
// The read narrows rather than failing, which discloses less rather than
// more, and the kinds are not discriminated.
//
// The result is always non-nil so an empty read marshals as [] rather than
// null.
//
// Each element of the result is a LayerObject built by wireLayer, so its Repo
// carries no URL credential. The type keeps it out of PutLayerConfig, which
// takes a store.LayerConfig: writing it back would store [redacted] for a
// fail-closed value and would drop the credential of an unsplit one.
//
// Spec: §4.6, §7.3.1
func (e *LayerEndpoint) readableBy(r *http.Request, tenantID string, caller layer.Identity, configs []store.LayerConfig) []LayerObject {
	out := make([]LayerObject, 0, len(configs))
	whole := e.readsWholeList(r)
	for _, c := range configs {
		if e.listedTo(r, tenantID, whole, caller, c) {
			out = append(out, wireLayer(c))
		}
	}
	return out
}

// readsWholeList reports whether the request reads the tenant's whole layer
// list under §7.3.1 Layer read visibility: on a public-mode registry, whose
// admin callback is the operator token check that decides writes and must not
// narrow the read, and for a caller the admin callback admits.
//
// Spec: §7.3.1 (Layer read visibility)
func (e *LayerEndpoint) readsWholeList(r *http.Request) bool {
	return e.publicMode || e.authAdmin(r) == nil
}

// callerSees reports whether a caller who does not read the whole list sees
// cfg: it must resolve a verified subject, and the layer must be visible to it
// under §4.6, with its `groups:` filter expanded against the directory of
// tenantID, the tenant the request is routed to.
//
// Spec: §4.6, §4.7.1, §6.3.1, §7.3.1 (Layer read visibility)
func (e *LayerEndpoint) callerSees(ctx context.Context, tenantID string, caller layer.Identity, cfg store.LayerConfig) bool {
	if !caller.IsAuthenticated || caller.Sub == "" {
		return false
	}
	// VisibleWith takes a layer.Layer and reads its Visibility field.
	// Precedence is unused on this read, so it stays at its zero value.
	l := layer.Layer{ID: cfg.ID, Visibility: core.VisibilityOf(cfg), UserDefined: cfg.UserDefined}
	return layer.VisibleWith(l, caller, e.directory.For(ctx, tenantID))
}

// placeholderGroup names the one group of placeholderLayer. A visibility
// entry with a control character is refused at registration, so no stored
// layer names it, and both identity providers drop a group value that holds
// one, so no caller holds it; evaluateMissing also clears the caller's groups.
const placeholderGroup = "\x00podium-placeholder"

// placeholderLayer is the layer a write that names no stored layer evaluates
// the withheld-layer rule against, so a missing ID costs the lookups a
// withheld layer with a group entry costs: the admin check and one group
// resolution. The result is discarded; a missing ID is always answered 404.
//
// Spec: §7.3.1 (Write refusals for a layer the caller cannot see)
func placeholderLayer(id string) store.LayerConfig {
	return store.LayerConfig{ID: id, Groups: []string{placeholderGroup}}
}

// hiddenFromWriter reports whether the §7.3.1 list read withholds cfg from the
// caller of a write. A write refuses such a layer as it refuses an ID that names
// no layer, so a 403 that only an existing layer can earn does not tell the
// caller that a layer it cannot list exists.
//
// Spec: §7.3.1 (Write refusals for a layer the caller cannot see)
func (e *LayerEndpoint) hiddenFromWriter(r *http.Request, tenantID string, cfg store.LayerConfig) bool {
	return !e.listedTo(r, tenantID, e.readsWholeList(r), e.caller(r), cfg)
}

// evaluateMissing runs the withheld-layer rule for an ID that names no layer
// against placeholderLayer and discards the result, so the missing ID costs
// the admin check and one group resolution. The caller's own groups are left
// out: a caller whose identity held the placeholder group would otherwise
// match it without the group resolution a withheld layer costs.
//
// Spec: §7.3.1 (Write refusals for a layer the caller cannot see)
func (e *LayerEndpoint) evaluateMissing(r *http.Request, tenantID, id string) {
	if e.readsWholeList(r) {
		return
	}
	caller := e.caller(r)
	caller.Groups = nil
	_ = e.callerSees(r.Context(), tenantID, caller, placeholderLayer(id))
}

// reportedRepo returns the repo a response reports for cfg. It redacts the
// registered bytes exactly once: the registered value for a layer the store
// split, and Repo for every other config. source.RedactRepo is not
// idempotent, so it is never applied to a Repo the store already redacted.
//
// Spec: §7.3.1 (Repository credentials)
func reportedRepo(cfg store.LayerConfig) string {
	return source.RedactRepo(cfg.CloneRepo())
}

// LayerObject is the §7.3.1 layer object a response carries: the config with
// Repo in its reported form, and repo_credential, which no store field holds
// because it is read from the registered value. It is carried only where
// credentialApplies admits the credential members on an update, so its
// presence is that predicate as a client reads it. store.LayerConfig declares
// no MarshalJSON; one added later would be promoted here and drop
// repo_credential.
//
// Spec: §7.3.1 (Setting, replacing, and removing a repository credential)
type LayerObject struct {
	store.LayerConfig
	RepoCredential *bool `json:"repo_credential,omitempty"`
	// InvalidID is true on a layer whose ID breaks the §4.6 layer ID rule,
	// which a release before the rule stored, and omitted on every other.
	InvalidID bool `json:"invalid_id,omitempty"`
}

// wireLayer returns the layer object a response carries for cfg. The caller
// keeps its own cfg for the store, the audit event, and the ingest runner.
//
// The registered value is read through CloneRepo rather than
// RegisteredRepo.Present, because a handler-built or memory-store config can
// hold the registered value whole in Repo, and an ssh:// login name splits
// too. The member's presence is decided by credentialApplies rather than by a
// predicate of its own, because the web edit dialog renders its credential
// controls on that presence, so the member and the update refusal read one
// expression.
//
// Spec: §7.3.1 (Repository credentials), §7.3.1 (The layer object)
func wireLayer(cfg store.LayerConfig) LayerObject {
	registered := cfg.CloneRepo()
	cfg.Repo = reportedRepo(cfg)
	obj := LayerObject{LayerConfig: cfg, InvalidID: !layerid.Valid(cfg.ID)}
	if credentialApplies(cfg.SourceType, registered) {
		stored := repourl.CarriesURLCredential(registered)
		obj.RepoCredential = &stored
	}
	return obj
}

// verifiedCaller resolves the caller and refuses the request when the
// configured request-time verifier reports a verification failure, writing
// the §6.10 envelope that failure already maps to and reporting false. It is
// the guard form the file already uses for rejectIfReadOnly, and it runs
// ahead of the admin arm: the endpoint's constructor default admits every
// caller, so an admin arm evaluated first would serve a caller whose
// credential the registry just failed to verify.
//
// A provider that resolves an absent credential, or an unreachable issuer
// key set, as an anonymous caller rather than as a failure returns no error
// here, so such a request is not refused and reads what readableBy admits it.
//
// Spec: §6.3.2, §6.3.3, §6.10, §7.3.1
func (e *LayerEndpoint) verifiedCaller(w http.ResponseWriter, r *http.Request) (layer.Identity, bool) {
	id, err := e.identify(r)
	if err != nil {
		writeIdentityError(w, err)
		return layer.Identity{}, false
	}
	return id, true
}

// caller resolves the caller for a path that raises no authentication error
// of its own: the write gates, the register handler, the erase handler, and
// the audit emitters. A verification failure resolves the anonymous-public
// caller, which is the disposition those paths take today and which every
// write gate refuses, so this swallow alters no write outcome. It is the
// swallow that lived in serverboot's layerIdentityResolver before the error
// moved to the endpoint.
func (e *LayerEndpoint) caller(r *http.Request) layer.Identity {
	if id, err := e.identify(r); err == nil {
		return id
	}
	return layer.Identity{IsPublic: true}
}

// authorizeLayerWrite implements the §7.3.1 layer-write authorization rule
// for a write against a stored layer. On a user-defined layer the operation
// is authorized to the layer's stored Owner or to a tenant admin. On an
// admin-defined layer it is authorized to a tenant admin alone, whatever the
// stored Owner names: that field is assigned from the request body on
// register and patchable on update, so it names no verified subject. A caller
// authorized by neither arm, including one that resolves no subject at all,
// gets the returned error, which every caller turns into 403 auth.forbidden.
//
// The owner comparison reads the caller through the same identity resolver
// the register handler derives a user-defined layer's owner from, so the
// subject compared here is the subject stored there.
//
// Spec: §7.3.1
func (e *LayerEndpoint) authorizeLayerWrite(r *http.Request, cfg store.LayerConfig) error {
	if cfg.UserDefined {
		if caller := e.caller(r); caller.IsAuthenticated && caller.Sub != "" && caller.Sub == cfg.Owner {
			return nil
		}
	}
	return e.authAdmin(r)
}

// lookupLayerForWrite reports whether id names a layer that exists in the
// tenant for the §7.3.1 layer-write authorization rule, and returns it. A
// layer that is soft-deleted and still inside its §8.4 recovery window
// exists for that rule, so the lookup covers both the live set and the
// tenant's tombstoned layers.
//
// IMPLEMENTOR'S CHOICE (proposal 0013, "The layer-ownership defect"): the
// store call sequence is GetLayerConfig first, and the ListDeletedLayerConfigs
// scan only when that answers store.ErrNotFound. That is the discrimination
// unregister and reingest already run, extended with restore's scan arm, and
// it keeps the common live-layer registration to one store call. A failed
// call on either read is returned as an error rather than collapsed into
// "no such layer", because a store failure establishes neither that the ID is
// unused nor who owns the layer that holds it; update's collapse of every
// GetLayerConfig failure into 404 is safe there only because not-found
// refuses on update and admits on register.
//
// Spec: §7.3.1, §8.4
func (e *LayerEndpoint) lookupLayerForWrite(ctx context.Context, tenantID, id string) (store.LayerConfig, bool, error) {
	cfg, err := e.store.GetLayerConfig(ctx, tenantID, id)
	if err == nil {
		return cfg, true, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return store.LayerConfig{}, false, fmt.Errorf("layers: look up %s: %w", id, err)
	}
	deleted, err := e.store.ListDeletedLayerConfigs(ctx, tenantID)
	if err != nil {
		return store.LayerConfig{}, false, fmt.Errorf("layers: scan tombstoned layers for %s: %w", id, err)
	}
	for _, l := range deleted {
		if l.ID == id {
			return l, true, nil
		}
	}
	return store.LayerConfig{}, false, nil
}

// writableLayer reads the live layer id names for a write that acts on a stored
// layer, and writes the refusal when there is none to act on: 404
// registry.not_found with one message for an ID that names no live layer and
// for a layer the list read withholds from the caller, and 500 for a store
// failure. The caller then runs the layer write authorization rule.
//
// Spec: §7.3.1 (Write refusals for a layer the caller cannot see)
func (e *LayerEndpoint) writableLayer(w http.ResponseWriter, r *http.Request, tenantID, id string) (store.LayerConfig, bool) {
	cfg, err := e.store.GetLayerConfig(r.Context(), tenantID, id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		writeUnavailable(w, r, err)
		return store.LayerConfig{}, false
	}
	if err != nil {
		// The rule runs for a missing ID too, so both cost the same lookups.
		e.evaluateMissing(r, tenantID, id)
		writeError(w, http.StatusNotFound, "registry.not_found", "no such layer: "+id)
		return store.LayerConfig{}, false
	}
	if e.hiddenFromWriter(r, tenantID, cfg) {
		writeError(w, http.StatusNotFound, "registry.not_found", "no such layer: "+id)
		return store.LayerConfig{}, false
	}
	return cfg, true
}

// WithMaxUserLayers sets the deployment default for the §7.3.1
// per-identity cap on user-defined layers. A tenant's non-zero
// max_user_layers is enforced ahead of it. For a zero-valued tenant, a
// positive value caps at that count, zero leaves DefaultMaxUserLayers in
// place, and a negative value disables the cap. Serverboot never passes
// a negative value, because envInt clamps PODIUM_MAX_USER_LAYERS to 0 or
// more.
func (e *LayerEndpoint) WithMaxUserLayers(n int) *LayerEndpoint {
	e.maxUserLayers = n
	return e
}

// WithAudit installs the §8.3 audit sink the endpoint records layer
// lifecycle events to (§8.1 layer.config_changed / layer.user_registered).
// The sink is the registry's audit stream.
func (e *LayerEndpoint) WithAudit(sink audit.Sink) *LayerEndpoint {
	e.auditSink = sink
	return e
}

// WithEventPublisher installs the hook that fans a layer.config_changed onto
// the registry event bus. serverboot passes the registry server's
// PublishEvent, so the event reaches both the streamed /v1/events
// subscription a watcher holds and any §7.3.2 outbound webhook receiver.
// The event's core.EventScope decides which stream subscribers receive it.
//
// Spec: §7.6
func (e *LayerEndpoint) WithEventPublisher(fn ingest.EventEmitter) *LayerEndpoint {
	e.publishEvent = fn
	return e
}

// WithEraseSink installs the stream whose file destination the §8.5
// erasure flow rewrites in place. Pass the registry stream given to
// WithAudit when its list names a file destination; pass nil for a stream
// with no file destination, in which case the erase endpoint purges layers,
// rewrites no file (each receiver owns the records it holds), and appends
// user.erased to the WithAudit sink.
func (e *LayerEndpoint) WithEraseSink(stream *audit.Stream) *LayerEndpoint {
	e.eraseStream = stream
	return e
}

// WithAfterErase installs the §8.6 re-anchor seam: fn runs with the request
// context after an erasure rewrites the file-backed audit chain, so the new
// chain head is anchored immediately. It does not run for a registry stream
// with no file destination, because no local chain is rewritten.
//
// Spec: §8.6
func (e *LayerEndpoint) WithAfterErase(fn func(context.Context)) *LayerEndpoint {
	e.afterErase = fn
	return e
}

// emitAudit records one §8.1 audit event for a layer-endpoint request with
// the endpoint's tenant label. The endpoint is mounted outside the server's
// audit-metadata middleware, so it attaches the metadata itself with Tenant
// resolved by the shared rule over its own mode and bound tenant. The label
// never comes from router presence or from a TenantFor fallback.
//
// Spec: §8.1, §6.3.1
func (e *LayerEndpoint) emitAudit(r *http.Request, typ audit.EventType, target string, fields map[string]string) {
	id := e.caller(r)
	m, ok := AuditMetaFromContext(r.Context())
	if !ok {
		m = auditMetaFrom(r, id)
	}
	m.Tenant = auditTenant(r.Context(), e.multiTenant, e.tenantID)
	emitAuditEvent(e.auditSink, r.WithContext(withAuditMeta(r.Context(), m)), id, typ, target, fields)
}

// emitLayerEvent records the §8.1 audit event for a per-layer action:
// layer.user_registered for a personal (user-defined) layer with its owner as
// caller, or layer.config_changed for an admin-defined layer.
//
// before is the record the operation started from, and cfg the record it
// produced. A register, unregister, restore, and erase pass a zero before,
// which every difference test reads as a change. Only update passes the
// record it read, because only update can store what the layer already held.
// trust carries the trust policy change fields (trustEventFields), nil for an
// operation that changed no policy.
//
// Spec: §7.3.1, §8.1
func (e *LayerEndpoint) emitLayerEvent(r *http.Request, before, cfg store.LayerConfig, action string, trust map[string]string) {
	typ := audit.EventLayerConfigChanged
	if cfg.UserDefined {
		typ = audit.EventLayerUserRegistered
	}
	fields := map[string]string{"action": action, "user_defined": boolString(cfg.UserDefined)}
	// Spec: §4.7.11 (Policy changes) — a trust policy change records the
	// previous and the new policy on the layer's event.
	for k, v := range trust {
		fields[k] = v
	}
	// §8.1: record the personal-layer owner so a layer.user_registered event
	// names the user whose layer changed even when an admin acts on it.
	if cfg.Owner != "" {
		fields["owner"] = cfg.Owner
	}
	e.emitAudit(r, typ, cfg.ID, fields)
	// Only an admin-defined layer reaches the publish below, because typ is
	// layer.config_changed for that class alone. layerEventScope relies on
	// this to leave the scope's PriorUserDefined false; a change that
	// publishes a user-defined layer's event must set it from the record.
	//
	// Spec: §7.5.4 — the watcher re-resolves its profile on
	// layer.config_changed, so an admin layer change wakes it. A personal
	// layer emits layer.user_registered instead and is not a §7.5.4 trigger:
	// it changes one user's composition rather than the admin-defined one
	// every watcher in the tenant resolves. The wake is further narrowed to
	// a change the re-resolve can observe, so an ingest-credential change
	// records its audit event and wakes nothing.
	if typ == audit.EventLayerConfigChanged && wakesWatchers(before, cfg) {
		e.publishConfigChanged(r.Context(), layerEventScope(before, cfg, action), cfg.ID, action)
	}
}

// layerEventScope builds the §7.6 scope of a layer.config_changed on one
// layer. Prior carries the visibility the layer held before the change, so
// the subscribers who could see the layer learn that it changed even when
// the change withdraws it from them: an unregister tombstones the record
// before delivery, and an update can narrow it. cfg is the pre-delete
// record on an unregister. A register and a restore carry no prior
// visibility, and neither does an update that read no prior record.
//
// The tenant is the one the record is stored under, which every store read
// fills. On a routed request it equals the request tenant, and on the inbound
// webhook, which carries no routed context, it is the only tenant available.
//
// The scope leaves PriorUserDefined false: emitLayerEvent publishes
// layer.config_changed for an admin-defined layer only, and an update cannot
// change a layer's class, so the prior record is always admin-defined.
//
// Spec: §7.6
func layerEventScope(before, cfg store.LayerConfig, action string) core.EventScope {
	scope := core.EventScope{TenantID: cfg.TenantID, Layers: []string{cfg.ID}}
	switch {
	case action == "unregister":
		v := core.VisibilityOf(cfg)
		scope.Prior = &v
	case action == "update" && before.ID != "":
		v := core.VisibilityOf(before)
		scope.Prior = &v
	}
	return scope
}

// layerConfigEqual reports whether two stored layer records are equal for the
// purpose of §7.3.1's unchanged-write rule. It compares Groups and Users with
// slices.Equal rather than with reflect.DeepEqual, which separates a nil slice
// from an empty one: a layer stored with nil groups and patched with [] would
// then report a change that did not occur, which is what a client echoing a
// layer object back produces. The two timestamps are compared by value for the
// same reason, because a pointer comparison would report a change on two equal
// instants held at different addresses.
//
// Spec: §7.3.1
func layerConfigEqual(a, b store.LayerConfig) bool {
	return a.TenantID == b.TenantID &&
		a.ID == b.ID &&
		a.SourceType == b.SourceType &&
		a.Repo == b.Repo &&
		a.RegisteredRepo == b.RegisteredRepo &&
		a.Ref == b.Ref &&
		a.Root == b.Root &&
		a.LocalPath == b.LocalPath &&
		a.Order == b.Order &&
		a.UserDefined == b.UserDefined &&
		a.Owner == b.Owner &&
		a.Public == b.Public &&
		a.Organization == b.Organization &&
		slices.Equal(a.Groups, b.Groups) &&
		slices.Equal(a.Users, b.Users) &&
		a.VisibilitySource == b.VisibilitySource &&
		reflect.DeepEqual(a.VisibilityPending, b.VisibilityPending) &&
		a.WebhookSecret == b.WebhookSecret &&
		a.GitProvider == b.GitProvider &&
		a.LastIngestedRef == b.LastIngestedRef &&
		a.ForcePushPolicy == b.ForcePushPolicy &&
		layer.TrustPolicyEqual(a, b) &&
		timePtrEqual(a.LastIngestedAt, b.LastIngestedAt) &&
		a.CreatedAt.Equal(b.CreatedAt) &&
		timePtrEqual(a.DeletedAt, b.DeletedAt)
}

// timePtrEqual reports whether two optional timestamps name the same instant,
// treating two nil values as equal.
func timePtrEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// wakesWatchers reports whether the difference between two stored layer
// configurations can alter what a §7.5.4 watcher's re-resolve produces. The
// visibility members decide which layers a caller resolves, the order decides
// precedence among them, and the source location decides what the layer
// serves. A webhook secret, a force-push policy, and a git provider decide how
// the registry ingests, which no materialized tree observes, and the ingest
// bookkeeping and the timestamps record what an ingest already did. Owner is
// not projected onto the §4.6 visibility record (core.VisibilityOf), and the
// caller reaches this predicate only on the admin-defined class, where the
// field names no authorized subject. A repository credential decides how the
// registry clones, which no materialized tree observes, so a credential change
// wakes a watcher only through a change of the reported Repo.
//
// Spec: §7.3.1, §7.5.4
func wakesWatchers(before, after store.LayerConfig) bool {
	return before.Public != after.Public ||
		before.Organization != after.Organization ||
		!slices.Equal(before.Groups, after.Groups) ||
		!slices.Equal(before.Users, after.Users) ||
		before.Order != after.Order ||
		before.SourceType != after.SourceType ||
		before.Repo != after.Repo ||
		before.Ref != after.Ref ||
		before.Root != after.Root ||
		before.LocalPath != after.LocalPath
}

// precedenceSequence returns the tenant's layer identifiers in ascending
// order of precedence, ties broken by identifier. §7.3.1 keys the reorder
// event on this sequence rather than on the stored order integers, which the
// handler renumbers to (i + 1) * 10 on every call whatever the result.
//
// Spec: §7.3.1
func precedenceSequence(layers []store.LayerConfig) []string {
	sorted := slices.Clone(layers)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Order != sorted[j].Order {
			return sorted[i].Order < sorted[j].Order
		}
		return sorted[i].ID < sorted[j].ID
	})
	ids := make([]string, 0, len(sorted))
	for _, l := range sorted {
		ids = append(ids, l.ID)
	}
	return ids
}

// publishConfigChanged fans a §7.5.4 layer.config_changed onto the event bus.
// The payload names the layer and the action so a receiver can tell a
// registration from a reorder without a second call. layerField is the
// payload's `layer` value, which a reorder sets to the joined layer list;
// scope carries the layers themselves for the §7.6 stream filter.
func (e *LayerEndpoint) publishConfigChanged(ctx context.Context, scope core.EventScope, layerField, action string) {
	if e.publishEvent == nil {
		return
	}
	e.publishEvent(ctx, scope, string(audit.EventLayerConfigChanged), map[string]any{
		"layer":  layerField,
		"action": action,
	})
}

func boolString(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// effectiveLayerCap resolves the §7.3.1 user-defined-layer cap for
// tenantID in the §4.7.8 order. A non-zero tenant
// store.Quota.MaxUserLayers wins (a negative value disables the cap).
// A zero tenant value, a missing record, or a GetTenant error selects
// the deployment default: the WithMaxUserLayers value when non-zero,
// else DefaultMaxUserLayers. A read fault can therefore apply a default
// looser than the tenant's own cap; this is accepted because register's
// owned-layer count reads the same store, so a sustained fault refuses
// the request before the cap matters. The resolved value is never zero,
// so the caller treats cap > 0 as "enforce" and cap < 0 as "unlimited".
//
// Spec: §4.7.8, §7.3.1
func (e *LayerEndpoint) effectiveLayerCap(ctx context.Context, tenantID string) int {
	if t, err := e.store.GetTenant(ctx, tenantID); err == nil && t.Quota.MaxUserLayers != 0 {
		return t.Quota.MaxUserLayers
	}
	if e.maxUserLayers != 0 {
		return e.maxUserLayers
	}
	return DefaultMaxUserLayers
}

// LayerRegisterRequest is the POST /v1/layers JSON body.
type LayerRegisterRequest struct {
	ID           string   `json:"id"`
	SourceType   string   `json:"source_type"`
	Repo         string   `json:"repo,omitempty"`
	Ref          string   `json:"ref,omitempty"`
	Root         string   `json:"root,omitempty"`
	LocalPath    string   `json:"local_path,omitempty"`
	UserDefined  bool     `json:"user_defined,omitempty"`
	Owner        string   `json:"owner,omitempty"`
	Public       bool     `json:"public,omitempty"`
	Organization bool     `json:"organization,omitempty"`
	Groups       []string `json:"groups,omitempty"`
	Users        []string `json:"users,omitempty"`
	// ForcePushPolicy sets the §7.3.1 per-layer force-push handling for a
	// git source. One of "" (tolerant), "tolerant", or "strict". On update
	// the empty string leaves the prior value; "tolerant" explicitly
	// resets it.
	ForcePushPolicy string `json:"force_push_policy,omitempty"`
	// GitProvider names the §9.1 GitProvider whose signature scheme
	// verifies the layer's inbound webhook deliveries. The value is one
	// the registry has registered; the empty string resolves to "github"
	// at the point of use, which is the default every layer stored before
	// the field existed carries. The field applies to a git source alone.
	GitProvider string `json:"git_provider,omitempty"`
	// RotateWebhookSecret requests a fresh HMAC webhook secret on the
	// update path (§12 "Per-layer HMAC secret rotated via `podium layer
	// update`"). When true on a git layer the handler regenerates
	// WebhookSecret and returns the new value once. Ignored on register.
	RotateWebhookSecret bool `json:"rotate_webhook_secret,omitempty"`
	// RepoUsername is the username of the git layer's repository credential.
	// Write-only: no response carries it.
	RepoUsername RepoSecret `json:"repo_username,omitempty"`
	// RepoToken is the token, or the password, of the repository credential.
	// Write-only: no response, log line, event, or message carries it.
	RepoToken RepoSecret `json:"repo_token,omitempty"`
	// ClearRepoCredential removes the stored repository credential.
	ClearRepoCredential bool `json:"clear_repo_credential,omitempty"`
	// TrustMode, TrustRequirements, TrustRequireTypes, and TrustLayerRoot are
	// the §4.7.11 layer trust policy. A registration stores them as carried,
	// with the derived source binding; an update reads them by presence
	// (decodeTrustPatch).
	TrustMode         string                   `json:"trust_mode,omitempty"`
	TrustRequirements []store.TrustRequirement `json:"trust_requirements,omitempty"`
	TrustRequireTypes []string                 `json:"trust_require_types,omitempty"`
	TrustLayerRoot    string                   `json:"trust_layer_root,omitempty"`
}

// RepoSecret is a repository credential member of a layer request. String and
// GoString return a fixed text, so a formatted request prints no username or
// token.
//
// Spec: §7.3.1 (Setting, replacing, and removing a repository credential)
type RepoSecret string

// String returns a fixed text for a non-empty value and the empty string
// otherwise.
func (s RepoSecret) String() string {
	if s == "" {
		return ""
	}
	return repourl.Redacted
}

// GoString returns what String returns, which covers the %#v verb.
func (s RepoSecret) GoString() string { return s.String() }

// credentialApplies reports whether the repository credential members apply
// to a layer whose source type is sourceType and whose repo is repo: a git
// source on an http or https URL outside the [redacted] class (proposal 0065
// D-12). It is the registry's one implementation of that rule. register
// passes repoCredentialError the request's source_type and repo, update
// passes it the stored source type and cfg.CloneRepo(), and wireLayer calls
// it with the stored source type and cfg.CloneRepo() to decide whether the
// layer object carries repo_credential.
//
// The git conjunct matters: a local layer an earlier release registered can
// hold a credential URL in repo, and the members must not apply there.
//
// Spec: §7.3.1 (Setting, replacing, and removing a repository credential)
func credentialApplies(sourceType, repo string) bool {
	return sourceType == "git" && repourl.TakesCredential(repo)
}

// urlCredentialError reports why a registration's repo is refused with
// details.constraint "url_credential", or the empty string when it is not. It
// takes no source type, because the class is refused on a registration of any
// source type. Neither message carries any part of repo.
//
// Spec: §7.3.1 (Setting, replacing, and removing a repository credential)
func urlCredentialError(repo string) string {
	if !repourl.CarriesURLCredential(repo) {
		return ""
	}
	// The scheme is read from the text, because a [redacted]-class value with
	// an http or https scheme can fail url.Parse.
	if scheme, _, _ := strings.Cut(repo, "://"); strings.EqualFold(scheme, "http") || strings.EqualFold(scheme, "https") {
		return "repo carries a credential in its URL; send the repository URL without userinfo and the credential in repo_username and repo_token"
	}
	return "repo does not parse as a URL; correct the repository URL"
}

// repoCredentialError reports why the credential members of req are refused
// against a layer whose source type is sourceType and whose repo is repo, or
// the empty string when they are not. register passes the request's own
// source type and repo, and update passes the stored ones.
//
// A present empty repo_username triggers no check, so a request that carries
// no non-empty credential member passes, a local or ssh:// registration
// included. Presence of repo_username decides only which username an update's
// rotation keeps, which is why the helper takes no presence argument. Each
// message names the member and carries no part of the username, the token, or
// the repo.
//
// Spec: §7.3.1 (Setting, replacing, and removing a repository credential)
func repoCredentialError(req LayerRegisterRequest, sourceType, repo string) string {
	switch {
	case req.RepoToken != "" && req.ClearRepoCredential:
		return "repo_token and clear_repo_credential cannot be sent together"
	case req.RepoUsername != "" && req.RepoToken == "":
		return "repo_username requires a non-empty repo_token"
	}
	if member := carriedCredentialMember(req); member != "" && !credentialApplies(sourceType, repo) {
		return member + " applies to a git layer whose repo is an http or https URL"
	}
	if !repourl.ValidUsername(string(req.RepoUsername)) {
		return "repo_username must not contain ':', '/', '\"', a space, or a control character"
	}
	if req.RepoToken != "" && !repourl.ValidToken(string(req.RepoToken)) {
		return "repo_token must not contain a control character"
	}
	return ""
}

// carriesRepoUsername reports whether an update body carries repo_username.
// LayerRegisterRequest decodes an absent member and "" to one value, and an
// update reads them apart: an absent member keeps the stored username, and a
// present one, JSON null included, sets it. The caller has already decoded
// the same bytes as a JSON object, so the error is a body that is not one.
//
// Spec: §7.3.1 (Patch semantics on the update body)
func carriesRepoUsername(body []byte) (bool, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return false, fmt.Errorf("layer update: decode body: %w", err)
	}
	_, ok := raw["repo_username"]
	return ok, nil
}

// patchedCredentialRepo returns the registered repo an update stores for the
// credential members of patch, whether the members change it, and a refusal
// message. stored is the layer's registered repo, and usernameSent reports
// whether the body carried repo_username. The caller has already passed patch
// through repoCredentialError against stored.
//
// A repo_token replaces the stored credential on the stored remote, with the
// username from the body when it carried one and the stored username
// otherwise. clear_repo_credential removes the userinfo. Neither member
// leaves the stored repo unchanged.
//
// Spec: §7.3.1 (Setting, replacing, and removing a repository credential)
func patchedCredentialRepo(patch LayerRegisterRequest, usernameSent bool, stored string) (string, bool, string) {
	switch {
	case patch.ClearRepoCredential:
		return repourl.WithoutCredential(stored), true, ""
	case patch.RepoToken == "":
		return stored, false, ""
	}
	username := string(patch.RepoUsername)
	if !usernameSent {
		username = repourl.CredentialUsername(stored)
	}
	registered, err := repourl.WithCredential(repourl.WithoutCredential(stored), username, string(patch.RepoToken))
	switch {
	case errors.Is(err, repourl.ErrCredentialUsername):
		// repoCredentialError refused a repo_username the body carried, so
		// this username is the stored one, which an earlier release accepted
		// inside repo. The message carries no part of it.
		return "", false, "the stored username cannot be kept; send repo_username"
	case err != nil:
		// This branch cannot run: repoCredentialError refused a token
		// WithCredential refuses and a stored repo the members do not apply
		// to, and WithoutCredential removed the stored userinfo. The sentinel's
		// message carries no value.
		return "", false, err.Error()
	}
	return registered, true, ""
}

// carriedCredentialMember names the first credential member req carries, for
// the applicability refusal's message, or the empty string when it carries
// none.
func carriedCredentialMember(req LayerRegisterRequest) string {
	switch {
	case req.RepoToken != "":
		return "repo_token"
	case req.RepoUsername != "":
		return "repo_username"
	case req.ClearRepoCredential:
		return "clear_repo_credential"
	}
	return ""
}

// keepsStoredRemote reports whether a registration that carries the value a
// read reports for the stored layer's repo stores the stored registered value,
// its credential included, in place of the reported one. cfg is the
// registration after the class and owner resolution. Each condition closes a
// path a stored credential would otherwise take:
//
//   - both source types are git, so a credential is never carried to or from
//     another source;
//   - the stored repo carries a credential or is in the [redacted] class,
//     because a reported value equal to a credential-free stored value needs
//     no keep;
//   - the request's repo equals the reported value byte for byte, so a stored
//     credential is never presented to another remote;
//   - the resolved class equals the stored class and, on a user-defined layer,
//     the resolved owner equals the stored owner, so alice's token is never
//     carried to an admin-defined layer or to bob's layer. An admin-defined
//     layer's owner names no authorized subject, so it is not compared;
//   - the request carries neither repo_token nor clear_repo_credential, which
//     state the credential explicitly.
//
// Spec: §7.3.1 (Re-registration with a reported repo)
func keepsStoredRemote(stored store.LayerConfig, req LayerRegisterRequest, cfg store.LayerConfig) bool {
	return stored.SourceType == "git" &&
		req.SourceType == "git" &&
		repourl.CarriesURLCredential(stored.CloneRepo()) &&
		req.Repo == reportedRepo(stored) &&
		cfg.UserDefined == stored.UserDefined &&
		(!cfg.UserDefined || cfg.Owner == stored.Owner) &&
		req.RepoToken == "" &&
		!req.ClearRepoCredential
}

// adminOnlyRegistrationFields reports the §7.3.1 admin-only registration
// fields the request asserts, in sorted order. A field is asserted by its
// value rather than by its presence: LayerRegisterRequest decodes into plain
// string, bool, and []string fields, so an absent key and a zero value are one
// thing, and the shipped CLI writes body["owner"] unconditionally inside its
// --user-defined block. An owner naming the caller's own subject asserts
// nothing, because it names what the class resolution already stores.
//
// Spec: §7.3.1
func adminOnlyRegistrationFields(req LayerRegisterRequest, sub string) []string {
	var asserted []string
	if len(req.Groups) > 0 {
		asserted = append(asserted, "groups")
	}
	if req.Organization {
		asserted = append(asserted, "organization")
	}
	if owner := strings.TrimSpace(req.Owner); owner != "" && owner != sub {
		asserted = append(asserted, "owner")
	}
	if req.Public {
		asserted = append(asserted, "public")
	}
	if len(req.Users) > 0 {
		asserted = append(asserted, "users")
	}
	return asserted
}

// visibilityPatch is the §7.3.1 visibility half of an update body, resolved
// against the members the body actually carried. LayerRegisterRequest decodes
// into plain bool and []string members, so an absent key and a zero value are
// one thing after decode, and the update path needs them apart: a present
// member is applied, so "public": false withdraws the axis and an absent
// "public" keeps the stored one. The register path needs no such distinction
// and keeps the flat struct, which is why the presence map is read here.
//
// This mirrors the §7.3.3 tenant PATCH, where tenantQuotaIn carries pointer
// sub-fields and applyTo overlays the present ones.
//
// A member carrying JSON null resolves to the member's zero value, which
// §7.3.1 fixes: the layer object reports an empty list as null, so a client
// returning a layer object it read carries that value on every layer.
//
// Spec: §7.3.1, §4.6
type visibilityPatch struct {
	public       *bool
	organization *bool
	groups       *[]string
	users        *[]string
}

// decodeVisibilityPatch reads the four §4.6 visibility members out of an
// update body by presence. The member types are already validated by the
// LayerRegisterRequest decode the caller performs on the same bytes, so the
// error this returns is a body that is not a JSON object.
//
// Spec: §7.3.1
func decodeVisibilityPatch(body []byte) (visibilityPatch, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return visibilityPatch{}, fmt.Errorf("layer update: decode body: %w", err)
	}
	var p visibilityPatch
	if v, ok := raw["public"]; ok {
		var b bool
		if err := json.Unmarshal(v, &b); err != nil {
			return visibilityPatch{}, fmt.Errorf("layer update: public: %w", err)
		}
		p.public = &b
	}
	if v, ok := raw["organization"]; ok {
		var b bool
		if err := json.Unmarshal(v, &b); err != nil {
			return visibilityPatch{}, fmt.Errorf("layer update: organization: %w", err)
		}
		p.organization = &b
	}
	if v, ok := raw["groups"]; ok {
		var list []string
		if err := json.Unmarshal(v, &list); err != nil {
			return visibilityPatch{}, fmt.Errorf("layer update: groups: %w", err)
		}
		p.groups = &list
	}
	if v, ok := raw["users"]; ok {
		var list []string
		if err := json.Unmarshal(v, &list); err != nil {
			return visibilityPatch{}, fmt.Errorf("layer update: users: %w", err)
		}
		p.users = &list
	}
	return p, nil
}

// applyTo overlays the members the body carried onto cfg and leaves the rest.
// A carried list that decodes empty is stored as nil rather than as an empty
// slice: json.Unmarshal of [] yields a non-nil empty slice, store.LayerConfig
// marshals Groups and Users without omitempty, and §7.3.1 fixes the read side
// as reporting an empty list as null. Storing nil is what keeps the emptied
// list and the never-populated list one stored value, so the layer object a
// client echoes back is the value the endpoint just stored.
//
// Spec: §7.3.1, §4.6
func (p visibilityPatch) applyTo(cfg store.LayerConfig) store.LayerConfig {
	if p.public != nil {
		cfg.Public = *p.public
	}
	if p.organization != nil {
		cfg.Organization = *p.organization
	}
	if p.groups != nil {
		cfg.Groups = nilIfEmpty(*p.groups)
	}
	if p.users != nil {
		cfg.Users = nilIfEmpty(*p.users)
	}
	return cfg
}

// nilIfEmpty normalizes a decoded empty list to nil, so an emptied list and a
// never-populated one are one stored value.
func nilIfEmpty(list []string) []string {
	if len(list) == 0 {
		return nil
	}
	return list
}

// assertedImmutableVisibilityFields reports the §4.6 fields the patch would
// change on a stored user-defined layer, in sorted order, and nothing against
// an admin-defined one. A field asserts when the value the patch would store
// differs from the stored one, which is the reading §7.3.1 fixes and the same
// predicate the §8.1 emission reads. Presence alone would refuse a client that
// reads a layer object and returns it unchanged, because that object carries
// all four members on every layer and a user-defined layer reads back as
// public:false, organization:false, groups:null, users:[<owner>].
//
// Emptying users asserts where every other zero value does not, because the
// class stores users:[<owner>] and every other axis at its zero value: on the
// three zero-valued axes a difference from the stored value is exactly a
// non-zero value, and on users it is any list that is not the stored one.
//
// Owner is read off the flat patch because it keeps the non-empty-replaces
// reading rather than the presence one, and it is compared against the
// layer's stored owner rather than against the caller's subject, so a tenant
// admin who echoes back the owner they read asserts nothing.
//
// The comparison is exact and neither trims nor reorders. An admitted patch
// falls through to the application block below, which stores the value the
// patch carried, so admitting an owner that is not byte-identical to the
// stored one would replace the stored owner with a padded string; cfg.Owner
// bounds authorizeLayerWrite and the per-identity user-defined layer cap, and
// both compare it exactly.
//
// Spec: §4.6, §7.3.1
func assertedImmutableVisibilityFields(patch LayerRegisterRequest, vis visibilityPatch, cfg store.LayerConfig) []string {
	if !cfg.UserDefined {
		return nil
	}
	merged := vis.applyTo(cfg)
	var asserted []string
	if !slices.Equal(merged.Groups, cfg.Groups) {
		asserted = append(asserted, "groups")
	}
	if merged.Organization != cfg.Organization {
		asserted = append(asserted, "organization")
	}
	if patch.Owner != "" && patch.Owner != cfg.Owner {
		asserted = append(asserted, "owner")
	}
	if merged.Public != cfg.Public {
		asserted = append(asserted, "public")
	}
	if !slices.Equal(merged.Users, cfg.Users) {
		asserted = append(asserted, "users")
	}
	return asserted
}

// validForcePushPolicy reports whether p is one of the §7.3.1 accepted
// force-push policy values ("" and "tolerant" both mean tolerant; "strict"
// rejects a rewritten history).
func validForcePushPolicy(p string) bool {
	switch p {
	case "", "tolerant", "strict":
		return true
	default:
		return false
	}
}

// gitProviderError reports why p is not settable as the git provider of a
// layer whose source is sourceType, or the empty string when it is. The
// registered set is read from webhook.Default at request time, which is the
// same registry and the same read the delivery path performs
// (webhook_ingest.go), so registration-time and delivery-time resolution
// cannot disagree: Register is called from package init alone, so the set is
// fixed for the life of the process.
//
// Spec: §7.3.1
func gitProviderError(p, sourceType string) string {
	if p == "" {
		return ""
	}
	if sourceType != "git" {
		return "git_provider applies to a git source alone"
	}
	if _, ok := webhook.Default.Get(p); !ok {
		return fmt.Sprintf("git_provider %q names no registered git provider (registered: %s)",
			p, strings.Join(webhook.Default.IDs(), ", "))
	}
	return ""
}

// visibilityEntryError reports why owner, groups, or users is refused under
// the §4.6 entry rule, or the empty string when none is. Callers pass the
// values the operation stores, not a second decode of the body: the update
// applies the lists decodeVisibilityPatch read by exact key, while the flat
// LayerRegisterRequest decode matches keys case-insensitively, so checking
// the flat lists would let {"users":["a\tb"],"Users":["ok"]} store "a\tb".
//
// An empty owner is the absent value on both operations, so only a non-empty
// one is checked; it is checked at all because a user-defined layer stores
// its owner as its one users entry. A nil list carries no entry and passes.
//
// Spec: §4.6, §7.3.1 (Visibility entries)
func visibilityEntryError(owner string, groups, users []string) string {
	if owner != "" {
		if err := layer.CheckEntry("owner", owner); err != nil {
			return err.Error()
		}
	}
	if err := layer.CheckEntries("groups", groups); err != nil {
		return err.Error()
	}
	if err := layer.CheckEntries("users", users); err != nil {
		return err.Error()
	}
	return ""
}

// patchedLists returns the groups and users lists an update applies, nil for
// a member the body omitted.
func (p visibilityPatch) patchedLists() (groups, users []string) {
	if p.groups != nil {
		groups = *p.groups
	}
	if p.users != nil {
		users = *p.users
	}
	return groups, users
}

// LayerRegisterResponse is the POST /v1/layers JSON response.
type LayerRegisterResponse struct {
	Layer         LayerObject `json:"layer"`
	WebhookURL    string      `json:"webhook_url,omitempty"`
	WebhookSecret string      `json:"webhook_secret,omitempty"`
	// Warnings carries the §7.3.1 unapplied-visibility warning and is
	// omitted when there is none.
	Warnings []string `json:"warnings,omitempty"`
}

// Handler returns the http.Handler that dispatches to the layer
// subroutes.
func (e *LayerEndpoint) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/layers", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			e.register(w, r)
		case http.MethodGet:
			e.list(w, r)
		case http.MethodDelete:
			e.unregister(w, r)
		default:
			writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
				"method not allowed: "+r.Method)
		}
	})
	mux.HandleFunc("/v1/layers/reorder", e.reorder)
	mux.HandleFunc("/v1/layers/reingest", e.reingest)
	mux.HandleFunc("/v1/layers/update", e.update)
	mux.HandleFunc("/v1/layers/restore", e.restore)
	mux.HandleFunc("/v1/layers/trust_floor", e.trustFloor)
	return mux
}

// EraseHandler returns the handler for the §8.5 GDPR right-to-erasure
// operation, mounted separately at /v1/admin/erase. POST only.
func (e *LayerEndpoint) EraseHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/admin/erase", e.erase)
	return mux
}

// eraseRequest is the POST /v1/admin/erase JSON body.
type eraseRequest struct {
	UserID string `json:"user_id"`
	Salt   string `json:"salt"`
}

// erase performs the §8.5 GDPR right-to-erasure for user_id in the tenant
// the request acts in. It (1) unregisters and soft-deletes every user-defined
// layer the user owns in that tenant and the artifacts ingested from them,
// (2) redacts the user identity in that tenant's audit records, and (3)
// appends a registry-sourced user.erased event naming the invoking admin
// and the tenant (§8.1). On a multi-tenant registry the redaction reaches
// only records labeled with the routed tenant; unlabeled records stay
// unchanged and the response reports nothing about them. On a single-tenant
// registry it reaches the bound tenant's records and unlabeled records.
// Admin-only; rejected in read-only mode because it mutates catalogue state.
//
// The layer-purge events are emitted before the redaction pass so the erased
// owner is itself redacted out of those layer.user_registered records.
//
// Spec: §8.5, §8.6, §4.7.2, §6.3.1
func (e *LayerEndpoint) erase(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
		return
	}
	if rejectIfReadOnly(w, e.mode) {
		return
	}
	// Spec: §8.5, §6.3.1 — an unrouted multi-tenant request is refused
	// before the admin callback, which admits every caller on a no-provider
	// registry, and before any store access or audit rewrite. A public-mode
	// request without the operator token is refused next (§7.3.1). The admin
	// check then runs in the routed tenant (§4.7.2).
	tenantID, ok := e.requireTenant(w, r)
	if !ok {
		return
	}
	if e.refuseWithoutOperatorToken(w, r) {
		return
	}
	if err := e.authAdmin(r); err != nil {
		writeError(w, http.StatusForbidden, "auth.forbidden", err.Error())
		return
	}
	var body eraseRequest
	if !decodeBody(w, r, e.maxBody, &body) {
		return
	}
	if body.UserID == "" {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", "user_id is required")
		return
	}
	// spec §8.5: the tombstone is redacted-<sha384(user_id+salt)>;
	// an empty salt makes it guessable, so reject it.
	if body.Salt == "" {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", "salt is required")
		return
	}
	// spec §8.5: unregister and soft-delete every user-defined
	// layer the user owns. DeleteLayerConfig tombstones the layer and the
	// artifacts ingested from it (recoverable within the §8.4 30-day window).
	layers, err := e.store.ListLayerConfigs(r.Context(), tenantID)
	if err != nil {
		writeUnavailable(w, r, err)
		return
	}
	purged := []string{}
	for _, l := range layers {
		if !l.UserDefined || l.Owner != body.UserID {
			continue
		}
		if err := e.store.DeleteLayerConfig(r.Context(), tenantID, l.ID); err != nil {
			writeUnavailable(w, r, err)
			return
		}
		e.emitLayerEvent(r, store.LayerConfig{}, l, "erase", nil)
		purged = append(purged, l.ID)
	}
	// Spec: §8.5 — the change-event log keeps actors for its retention, so
	// the erasure replaces the user's identity in the tenant's retained
	// events. It runs before the audit half, so a failure here leaves no
	// user.erased record that claims an erasure the log does not reflect.
	if err := e.eraseChangeEvents(r, body, tenantID); err != nil {
		writeUnavailable(w, r, err)
		return
	}
	redacted, err := e.eraseAudit(r, body, tenantID)
	if err != nil {
		writeUnavailable(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"erased":                body.UserID,
		"layers_purged":         purged,
		"audit_events_redacted": redacted,
	})
}

// eraseChangeEvents applies the §8.5 change-event half of an erasure: it
// matches the actors of the tenant's retained events against the user ID and
// the aliases the audit records pair with it, in the scope the audit half
// rewrites, and replaces them with the audit tombstone.
//
// Spec: §8.5
func (e *LayerEndpoint) eraseChangeEvents(r *http.Request, body eraseRequest, tenantID string) error {
	aliases, err := audit.EraseAliases(e.eraseStream, body.UserID, audit.EraseScope{Tenant: tenantID, Unlabeled: !e.multiTenant})
	if err == nil {
		_, err = e.store.RedactChangeEventActors(r.Context(), tenantID, aliases, audit.Tombstone(body.UserID, body.Salt))
	}
	return err
}

// eraseAudit applies the §8.5 audit half of an erasure and returns the number
// of records it redacted. With a file destination it rewrites the chain over
// the records in the request's erase scope, closes the rewrite with
// user.erased, which reaches every other destination of the stream, and runs
// the §8.6 re-anchor hook. With no file destination the registry rewrites no
// file and each receiving system owns redaction of the records it holds, so
// it appends only the tenant-labeled user.erased through the WithAudit sink.
// The stream's Append returns an error only when the stream is sealed;
// receiver and stdout failures are counted by the stream rather than
// returned. An Append error is still answered 500 registry.unavailable,
// because §8.5 requires the erasure itself to be logged (§8.3). On both
// branches user.erased records the request's caller.client, while the
// audit.anchored the re-anchor hook appends records none, because it is an
// event about the registry as a whole.
//
// Spec: §8.1, §8.5, §8.6
func (e *LayerEndpoint) eraseAudit(r *http.Request, body eraseRequest, tenantID string) (int, error) {
	admin := callerIdentityString(e.caller(r))
	client := e.requestClient(r)
	if e.eraseStream != nil {
		// A multi-tenant registry keeps one audit file for every tenant, so
		// the scope excludes unlabeled records there: no tenant owns them.
		// The client travels as its own argument rather than on the scope,
		// because EraseUser refuses a cross-tenant scope only by comparing
		// it to the zero EraseScope.
		scope := audit.EraseScope{Tenant: tenantID, Unlabeled: !e.multiTenant}
		redacted, err := audit.EraseUser(r.Context(), e.eraseStream, body.UserID, body.Salt, admin, client, scope)
		if err != nil {
			return 0, err
		}
		if e.afterErase != nil {
			e.afterErase(r.Context())
		}
		return redacted, nil
	}
	if e.auditSink == nil {
		return 0, nil
	}
	ev := audit.UserErasedEvent(body.UserID, body.Salt, admin, tenantID, 0, "")
	ev.CallerClient = client
	if err := e.auditSink.Append(r.Context(), ev); err != nil {
		return 0, fmt.Errorf("record user.erased: %w", err)
	}
	return 0, nil
}

// requestClient returns the §8.1 caller.client of the request: the value the
// audit metadata middleware attached, or, on a route outside that
// middleware, the value parsed from the request's X-Podium-Client header.
//
// Spec: §7.2.2, §8.1
func (e *LayerEndpoint) requestClient(r *http.Request) *audit.CallerClient {
	if m, ok := AuditMetaFromContext(r.Context()); ok {
		return m.Client
	}
	return auditMetaFrom(r, e.caller(r)).Client
}

// WebhookHandler returns the handler for the §7.3.1 inbound Git-provider
// webhook trigger, mounted separately under /v1/ingest/webhook/. A
// single-tenant endpoint serves /v1/ingest/webhook/{id}; a multi-tenant
// endpoint serves /v1/ingest/webhook/{tenant}/{id} alone, so a delivery to the
// one-segment form answers 404 there. The identifiers come from the path so
// the URL `podium layer register` advertises is a clean per-layer endpoint.
// POST only; other methods get 405 from the mux.
//
// Spec: §7.3.1
func (e *LayerEndpoint) WebhookHandler() http.Handler {
	mux := http.NewServeMux()
	if e.multiTenant {
		mux.HandleFunc("POST /v1/ingest/webhook/{tenant}/{id}", e.handleWebhook)
	} else {
		mux.HandleFunc("POST /v1/ingest/webhook/{id}", e.handleWebhook)
	}
	return mux
}

// update handles PUT /v1/layers/update?id=ID. The body is a partial patch
// and the two readings §7.3.1 fixes apply to it. On the visibility members
// (public, organization, groups, users) a member the body carries is applied
// and a member it omits keeps the layer's stored value, so "public": false
// withdraws the axis and "groups": [] empties the list; that is what makes a
// grant reversible without unregistering the layer. On every other member a
// non-zero value replaces the stored one and an empty value leaves it.
//
// Allowed mutations: Ref, Root, LocalPath, GitProvider,
// ForcePushPolicy, and a webhook-secret rotation
// (rotate_webhook_secret), on either layer class; and the visibility
// fields (Public, Organization, Groups, Users) together with Owner on
// an admin-defined layer alone, which a patch asserting them against a
// stored user-defined layer is refused for (§7.3.1, the immutable
// visibility rule). The store-bound identifying fields (TenantID, ID,
// SourceType, CreatedAt) are immutable.
func (e *LayerEndpoint) update(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut && r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
		return
	}
	if rejectIfReadOnly(w, e.mode) {
		return
	}
	tenantID, ok := e.requireTenant(w, r)
	if !ok {
		return
	}
	if e.refuseWithoutOperatorToken(w, r) {
		return
	}
	id := r.URL.Query().Get("id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", "id query param is required")
		return
	}
	body, ok := readBody(w, r, e.maxBody)
	if !ok {
		return
	}
	// Spec: §7.3.1 (Concurrent writes of a layer) — an update whose write
	// meets a layer another writer changed after its read reads the layer
	// again and applies itself to the fresh values, every refusal included,
	// up to layerWriteAttempts attempts in all.
	for range layerWriteAttempts {
		if !e.updateAttempt(w, r, tenantID, id, body, false) {
			return
		}
	}
	// Spec: §7.3.1 (Patch semantics on the update body, Concurrent writes of
	// a layer) — the last attempt met a changed layer. The update reads the
	// layer once more and evaluates its refusals against it, so a change
	// that a refusal answers, such as trust requirements that differ from
	// expected_trust_requirements, is answered by that refusal rather than
	// by 503; with none, it answers 503 registry.unavailable. It stores
	// nothing either way.
	e.updateAttempt(w, r, tenantID, id, body, true)
}

// updateAttempt runs one attempt of an update against the layer as the store
// holds it now: it reads the layer, evaluates every refusal, and writes. It
// reports whether the write met a layer another writer changed and the
// update is to be attempted again; otherwise it has written the response.
// With final, it writes nothing: after the refusals, which answer as on any
// attempt, it answers 503 registry.unavailable in place of the write.
//
// Spec: §7.3.1 (Patch semantics on the update body, Concurrent writes of a layer)
func (e *LayerEndpoint) updateAttempt(w http.ResponseWriter, r *http.Request, tenantID, id string, body []byte, final bool) bool {
	cfg, ok := e.writableLayer(w, r, tenantID, id)
	if !ok {
		return false
	}
	// before is the stored record every later comparison reads: what the
	// patch changed decides whether the handler writes, what it records, and
	// whether it wakes a watcher.
	before := cfg
	// spec: §7.3.1 — the layer-write authorization rule: a user-defined
	// layer's stored owner or a tenant admin, an admin-defined layer a
	// tenant admin alone.
	if err := e.authorizeLayerWrite(r, cfg); err != nil {
		writeError(w, http.StatusForbidden, "auth.forbidden", err.Error())
		return false
	}
	// Spec: §7.3.1 (Layer IDs) — after the hidden-layer and authorization
	// rules, so a caller that does not see the layer still reads 404.
	if refuseStoredInvalidID(w, cfg) {
		return false
	}
	// The body is unmarshalled twice: into the flat request for every member
	// whose semantics are unchanged, and into a presence map for the §7.3.1
	// visibility members, which need an absent key and a zero value apart.
	// LayerRegisterRequest is untouched, so register is untouched.
	var patch LayerRegisterRequest
	if err := json.Unmarshal(body, &patch); err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return false
	}
	vis, err := decodeVisibilityPatch(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return false
	}
	trustP, err := decodeTrustPatch(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return false
	}
	// spec: §7.3.1 (Patch semantics on the update body) — an update that
	// names the requirements it expects to replace applies only while the
	// layer stores them, so a raced replacement drops no requirement.
	trustConditional, msg, details := expectedRequirementsError(body, cfg)
	if msg != "" {
		writeErrorDetails(w, http.StatusBadRequest, "registry.invalid_argument", msg, details)
		return false
	}
	usernameSent, err := carriesRepoUsername(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return false
	}
	if !validForcePushPolicy(patch.ForcePushPolicy) {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument",
			"force_push_policy must be \"tolerant\" or \"strict\"")
		return false
	}
	// spec: §7.3.1 — the git-provider rule, read against the stored source
	// type because the patch does not carry one.
	if msg := gitProviderError(patch.GitProvider, cfg.SourceType); msg != "" {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", msg)
		return false
	}
	// spec: §7.3.1 — the local-source authorization rule, evaluated against
	// the patch rather than against the stored layer. The handler never
	// applies patch.SourceType or patch.Repo, so a patch carrying no
	// local_path patches no filesystem path and is admitted for whatever
	// caller the write gate admitted; a patch that names one is a tenant
	// admin's operation. The repository credential members change only the
	// stored credential and never the remote, and they apply to an http or
	// https remote alone, so they place no patch on this arm.
	if !e.authorizeLocalSource(w, r, "", patch.LocalPath, "") {
		return false
	}
	// Spec: §4.7.11 (Mark reset), §7.3.1 (Local-source authorization) — a
	// reset needs the authorization of a reset on a reingest, which applies
	// the local-source rule to a layer whose source is a path on the
	// registry host. The rule runs here, beside the local_path arm, after
	// the syntax checks of the body's members and before the immutable
	// visibility rule, the visibility entry rule, the trust policy check, and
	// the to_commit refusals, so a reset with a to_commit gets the same
	// refusal on both paths.
	var resetReq markResetRequest
	if err := json.Unmarshal(body, &resetReq); err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return false
	}
	if (resetReq.ResetAttestationMark || resetReq.ToCommit != "") &&
		!e.authorizeLocalSource(w, r, cfg.SourceType, cfg.LocalPath, cfg.CloneRepo()) {
		return false
	}
	// Spec: §7.3.1 (Local-source authorization), §4.7.11 (Re-evaluation) — an
	// update that changes the trust policy requests an ingest cycle, which
	// re-reads a layer's host path as a reingest does, so it needs the
	// authorization of a reingest. A restatement of the stored policy requests
	// no cycle and is not on the arm.
	if trustP.carried() && !layer.TrustPolicyEqual(trustP.applyTo(cfg), cfg) &&
		!e.authorizeLocalSource(w, r, cfg.SourceType, cfg.LocalPath, cfg.CloneRepo()) {
		return false
	}
	// spec: §7.3.1 — the immutable visibility rule. A user-defined layer's
	// owner and its implicit users:[owner] visibility are fixed at
	// registration, so an assertion is refused rather than discarded and
	// answered 200. It is evaluated here, above every mutation this handler
	// performs including the rotation below, so a refused patch mints no
	// webhook secret and applies no other field it carries. It runs after
	// the local-source gate so a patch on both arms keeps that envelope.
	if asserted := assertedImmutableVisibilityFields(patch, vis, cfg); len(asserted) > 0 {
		writeErrorDetails(w, http.StatusBadRequest, "registry.invalid_argument",
			fmt.Sprintf("the fields %s cannot be patched on a user-defined layer; its owner and its users:[<owner>] visibility are fixed at registration, so re-send the patch without them, or ask an administrator to re-register the layer as an admin-defined one",
				strings.Join(asserted, ", ")),
			map[string]any{"constraint": "immutable_visibility"})
		return false
	}
	// spec: §7.3.1 (Visibility entries) — evaluated after the immutable
	// visibility rule, so an entry asserted against a user-defined layer keeps
	// that envelope, and above every field assignment and the rotation below.
	// It reads the lists vis.applyTo stores and the owner the block below
	// stores.
	groups, users := vis.patchedLists()
	if msg := visibilityEntryError(patch.Owner, groups, users); msg != "" {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", msg)
		return false
	}
	// spec: §7.3.1 (Layer trust policy) — an update that carries a trust
	// policy member checks the policy the patch produces, after the
	// visibility entry rule and above every field assignment and the
	// rotation below. An update that carries none leaves the stored policy
	// unchecked, so a policy a later configuration made invalid does not
	// refuse an update of another member.
	if trustP.carried() {
		// spec: §7.3.1 (Layer trust policy) — a declared layer's policy is
		// set in registry.yaml, which the next start re-applies.
		// A patch that restates the stored policy changes nothing and is
		// admitted, so a client that returns a layer object it read is.
		patched := trustP.applyTo(cfg)
		if e.isDeclared(cfg.TenantID, cfg.ID) {
			if !layer.TrustPolicyEqual(patched, cfg) {
				writeError(w, http.StatusBadRequest, "registry.invalid_argument", declaredTrustRefusal(cfg.ID))
				return false
			}
		} else if msg := e.trustPolicyError(patched); msg != "" {
			writeError(w, http.StatusBadRequest, "registry.invalid_argument", msg)
			return false
		} else if !e.meetsTrustFloor(w, r, patched) {
			return false
		}
	}
	// Spec: §4.7.11 (Mark reset), §7.3.1 — an update may carry the mark reset
	// beside the policy members. It needs the layer write authorization and
	// the local-source rule above, as the reset of a reingest does, and its
	// to_commit is refused on the terms of a reingest, above every field
	// assignment and write.
	reset, err := markReset(resetReq, cfg, e.answersLineage(cfg.SourceType))
	if err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return false
	}
	// spec: §7.3.1 — the repository credential rule, read against the stored
	// source type and registered repo because an update never changes the
	// remote. It runs above every field assignment and the secret rotation,
	// so a refused patch writes nothing and mints no secret. The new value is
	// held in a local and applied with the other fields below.
	if msg := repoCredentialError(patch, cfg.SourceType, cfg.CloneRepo()); msg != "" {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", msg)
		return false
	}
	credentialRepo, credentialChanged, msg := patchedCredentialRepo(patch, usernameSent, cfg.CloneRepo())
	if msg != "" {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", msg)
		return false
	}
	// spec: §7.3.1 — a non-empty force_push_policy replaces the prior
	// value; the empty string leaves it unchanged (consistent with the
	// other patch fields).
	if patch.ForcePushPolicy != "" {
		cfg.ForcePushPolicy = patch.ForcePushPolicy
	}
	// spec: §7.3.1 — a non-empty git_provider replaces the prior value on
	// the same terms.
	if patch.GitProvider != "" {
		cfg.GitProvider = patch.GitProvider
	}
	if patch.Ref != "" {
		cfg.Ref = patch.Ref
	}
	if patch.Root != "" {
		cfg.Root = patch.Root
	}
	if patch.LocalPath != "" {
		cfg.LocalPath = patch.LocalPath
	}
	if credentialChanged {
		cfg.Repo, cfg.RegisteredRepo = store.SplitLayerRepo(credentialRepo, sql.NullString{})
	}
	// Spec: §7.3.1 (Declared layers) — the next start rewrites a declared
	// layer's source, git settings, owner, and visibility from registry.yaml,
	// so a patch that would change one of them is refused before the secret
	// rotation and every write; a restatement is admitted.
	if e.isDeclared(cfg.TenantID, cfg.ID) {
		next := vis.applyTo(cfg)
		if patch.Owner != "" {
			next.Owner = patch.Owner
		}
		if changed := declaredMembersChanged(before, next); len(changed) > 0 {
			writeError(w, http.StatusBadRequest, "registry.invalid_argument", declaredMembersRefusal(cfg.ID, changed))
			return false
		}
	}
	// spec: §12 — "Per-layer HMAC secret rotated via `podium layer
	// update`." A compromised secret is replaced here; only a git layer
	// carries one, so a rotation request on a non-git layer is rejected.
	rotated := false
	if patch.RotateWebhookSecret {
		if cfg.SourceType != "git" {
			writeError(w, http.StatusBadRequest, "registry.invalid_argument",
				"rotate_webhook_secret applies only to a git layer")
			return false
		}
		secret, err := generateSecret()
		if err != nil {
			writeUnavailable(w, r, err)
			return false
		}
		cfg.WebhookSecret = secret
		rotated = true
	}
	// spec: §7.3.1 — the patch semantics. A visibility member the body
	// carried is applied and one it omitted keeps the stored value, so a
	// grant is withdrawn through the same endpoint that made it. Owner keeps
	// the non-empty-replaces reading the source members carry. The block is
	// unconditional on the layer's class because the immutable visibility
	// refusal above has already returned on a user-defined layer that would
	// change any of these.
	if patch.Owner != "" {
		cfg.Owner = patch.Owner
	}
	cfg = vis.applyTo(cfg)
	cfg = declareUpdatedVisibility(before, cfg)
	cfg = trustP.applyTo(cfg)
	if final {
		return writeContended(w, true)
	}
	// spec: §7.3.1 — a patch that stores nothing writes no record and records
	// no §8.1 event, so a body restating what the layer holds is answered 200
	// with the unchanged layer object and leaves the audit stream reporting
	// only changes that happened. A mark reset is a write of its own.
	changed := !layerConfigEqual(before, cfg)
	if !changed && reset == nil {
		writeJSON(w, http.StatusOK, LayerRegisterResponse{Layer: wireLayer(cfg), Warnings: e.responseWarnings(r.Context(), cfg)})
		return false
	}
	// Spec: §4.7.11 (Visibility of a path-bootstrapped layer: Writes that
	// keep the visibility) — an update that carries no visibility member
	// keeps the stored visibility members, so a cycle's narrowing that
	// landed after the read above stays in force.
	// Spec: §4.7.11 (Mark reset) — an update that carries the reset stores
	// the policy, the cleared mark, and the recorded commit in its one write
	// and takes no ingest claim.
	write := &updateWrite{trustConditional: trustConditional, reset: reset}
	stored, prior, err := e.writeUpdatedLayer(r.Context(), before, cfg, vis, write)
	switch {
	case layerChanged(err):
		// Spec: §7.3.1 (Concurrent writes of a layer) — another writer
		// changed the layer after the read above; the update stores nothing
		// and applies itself to the fresh values.
		return true
	case errors.Is(err, store.ErrNotFound):
		// Spec: §7.3.1 (Writes on an unregistered layer) — an unregister
		// that landed after the read above leaves the layer unregistered;
		// the update stores nothing and is answered as for a layer that is
		// not registered.
		writeError(w, http.StatusNotFound, "registry.not_found", "no such layer: "+id)
		return false
	case errors.Is(err, store.ErrTrustRequirementsChanged):
		writeErrorDetails(w, http.StatusBadRequest, "registry.invalid_argument", trustRequirementsChangedMessage(cfg.ID), trustRequirementsChangedDetails())
		return false
	case err != nil:
		writeUnavailable(w, r, err)
		return false
	}
	// spec §8.1: a config mutation (including a secret rotation) is an
	// auditable layer.config_changed / layer.user_registered event. It
	// records the visibility written against the visibility it replaced.
	if changed {
		e.emitLayerEvent(r, prior, stored, "update", trustEventFields(before, cfg))
	}
	if reset != nil {
		e.emitMarkReset(r, cfg.ID, write.replaced, reset)
	}
	e.afterTrustWrite(r, before, true, cfg)
	resp := LayerRegisterResponse{Layer: wireLayer(stored), Warnings: append(e.responseWarnings(r.Context(), stored), e.signedVisibilityWarning(r.Context(), prior, stored)...)}
	// Return the freshly rotated secret once so the operator can register
	// it on the source repo; it is never echoed on a plain update.
	if rotated {
		resp.WebhookURL = e.webhookURL(cfg.TenantID, cfg.ID)
		resp.WebhookSecret = cfg.WebhookSecret
	}
	writeJSON(w, http.StatusOK, resp)
	return false
}

// register handles POST /v1/layers.
func (e *LayerEndpoint) register(w http.ResponseWriter, r *http.Request) {
	if rejectIfReadOnly(w, e.mode) {
		return
	}
	tenantID, ok := e.requireTenant(w, r)
	if !ok {
		return
	}
	if e.refuseWithoutOperatorToken(w, r) {
		return
	}
	body, ok := readBody(w, r, e.maxBody)
	if !ok {
		return
	}
	// Spec: §7.3.1 (Concurrent writes of a layer) — a register whose write
	// meets a layer another writer changed after its read, or a stored layer
	// under an ID its read found unused, is evaluated again against the
	// stored layer, the layer write authorization rule included, up to
	// layerWriteAttempts attempts in all.
	for attempt := 1; ; attempt++ {
		if !e.registerAttempt(w, r, tenantID, body, attempt == layerWriteAttempts) {
			return
		}
	}
}

// registerAttempt runs one attempt of a register against the layer as the
// store holds it now. It reports whether the write met a changed layer and
// the register is to be attempted again; otherwise it has written the
// response. last makes such a write the final one, answered 503
// registry.unavailable.
//
// Spec: §7.3.1 (Concurrent writes of a layer)
func (e *LayerEndpoint) registerAttempt(w http.ResponseWriter, r *http.Request, tenantID string, body []byte, last bool) bool {
	var req LayerRegisterRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return false
	}
	// spec: §7.3.1 (Layer trust policy) — the trust members are read by the
	// same case-insensitive, presence-based decoder update uses, which also
	// refuses a misspelled trust member and a null string member.
	trustP, err := decodeTrustPatch(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return false
	}
	if req.ID == "" || req.SourceType == "" {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument",
			"id and source_type are required")
		return false
	}
	// Spec: §7.3.1 (Layer IDs) — evaluated with the presence check, before
	// the stored layer is read, so an ID that names a stored layer an earlier
	// release admitted is refused as well.
	if refuseRegisteredID(w, req.ID) {
		return false
	}
	if !validForcePushPolicy(req.ForcePushPolicy) {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument",
			"force_push_policy must be \"tolerant\" or \"strict\"")
		return false
	}
	// spec: §7.3.1 — the git-provider rule: an unregistered value, and any
	// value on a non-git source, are refused here rather than stored and
	// left to fail every inbound delivery.
	if msg := gitProviderError(req.GitProvider, req.SourceType); msg != "" {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", msg)
		return false
	}
	// spec: §7.3.1 — the repository credential refusals. They run with the
	// checks on the request's own fields, above lookupLayerForWrite, so a
	// registration they refuse reads no stored layer. Neither message carries
	// any part of the repo or the credential members.
	if msg := urlCredentialError(req.Repo); msg != "" {
		writeErrorDetails(w, http.StatusBadRequest, "registry.invalid_argument", msg,
			map[string]any{"constraint": "url_credential"})
		return false
	}
	if msg := repoCredentialError(req, req.SourceType, req.Repo); msg != "" {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", msg)
		return false
	}
	// spec: §7.3.1 (Visibility entries) — refused with the checks on the
	// request's own fields, so a registration this refuses reads no stored
	// layer.
	if msg := visibilityEntryError(req.Owner, req.Groups, req.Users); msg != "" {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", msg)
		return false
	}
	// spec: §7.3.1 (Layer trust policy) — the policy the request carries, with
	// the source binding derived from the request's repo, is checked with the
	// request's own fields, before the stored layer is read.
	// A declared layer's policy is set in registry.yaml, and its stored
	// policy decides the registration below (declaredRegistrationError).
	declared := e.isDeclared(tenantID, req.ID)
	trust := trustP.applyTo(store.LayerConfig{SourceType: req.SourceType, Repo: req.Repo})
	if !declared {
		if msg := e.trustPolicyError(trust); msg != "" {
			writeError(w, http.StatusBadRequest, "registry.invalid_argument", msg)
			return false
		}
		trust.TenantID = tenantID
		if !e.meetsTrustFloor(w, r, trust) {
			return false
		}
	}
	// spec: §7.3.1 — the layer-write authorization rule, on the path that
	// reads as a creation. PutLayerConfig below is an upsert keyed on
	// (tenant_id, id) in every backend, so a registration under an existing
	// layer's ID is a write against that layer and takes the arm its stored
	// class selects. The lookup and the comparison both run ahead of the
	// req.UserDefined short-circuit below, so a body asserting user_defined
	// cannot skip this gate the way it skips authAdmin. A failed lookup is
	// refused with registry.unavailable and writes nothing, because a store
	// failure establishes neither that no layer holds the ID nor who owns the
	// layer that does. An ID naming no stored layer is admitted to a caller
	// the admin arm admits or to one resolving a verified subject; refusing
	// the rest is what keeps an anonymous party from posting an unused ID
	// with a body-supplied owner and injecting a layer into that subject's
	// effective view.
	// Two registrations racing under the same previously-unused ID resolve
	// last-writer-wins, which is the shipped upsert's behavior accepted
	// unchanged; the decision and its reason live in proposal 0013, "The
	// layer-ownership defect".
	stored, exists, err := e.lookupLayerForWrite(r.Context(), tenantID, req.ID)
	if err != nil {
		writeUnavailable(w, r, err)
		return false
	}
	// spec: §7.3.1 — the admin arm decides three things on this path: whether
	// a registration under an unused ID from a caller with no verified subject
	// is refused, whether the registration resolves to the admin-defined
	// class, and whether an asserted admin-only field is refused below.
	// Evaluate it once so the three read one answer.
	adminErr := e.authAdmin(r)
	if exists {
		if err := e.authorizeLayerWrite(r, stored); err != nil {
			writeError(w, http.StatusForbidden, "auth.forbidden", err.Error())
			return false
		}
	} else if adminErr != nil {
		if who := e.caller(r); !who.IsAuthenticated || who.Sub == "" {
			writeError(w, http.StatusForbidden, "auth.forbidden", adminErr.Error())
			return false
		}
	}

	// spec: §7.3.1 / §4.6 — resolve the registration class. An admin-defined
	// layer is declared by a tenant admin and requires admin authorization.
	// An authenticated non-admin caller registers a personal (user-defined)
	// layer rather than being rejected: §7.3.1 states "Authenticated users
	// register their own layers via podium layer register", and the §14.9
	// invocation carries no --user-defined flag, so the class is resolved
	// server-side from the caller's identity. An anonymous caller attempting
	// an admin-defined registration is still rejected with auth.forbidden.
	caller := e.caller(r)
	userDefined := req.UserDefined
	if !userDefined {
		if adminErr != nil {
			if caller.IsAuthenticated && caller.Sub != "" {
				userDefined = true
			} else {
				writeError(w, http.StatusForbidden, "auth.forbidden", adminErr.Error())
				return false
			}
		}
	}

	// spec: §7.3.1 — the local-source authorization rule. A registration
	// that names a filesystem path on the registry host, including a git
	// repository string go-git resolves to its file transport, is a tenant
	// admin's operation; the coarse gate above refuses only a caller who
	// resolves no verified subject, so this is the arm that closes the
	// arbitrary read.
	if !e.authorizeLocalSource(w, r, req.SourceType, req.LocalPath, req.Repo) {
		return false
	}

	// spec: §7.3.1 — the admin-only registration fields rule. A caller the
	// admin arm admits has these fields read on the admin-defined arm below;
	// every other caller has them resolved away, so an assertion is refused
	// here rather than discarded and answered 201.
	if adminErr != nil {
		if asserted := adminOnlyRegistrationFields(req, caller.Sub); len(asserted) > 0 {
			writeErrorDetails(w, http.StatusForbidden, "auth.forbidden",
				fmt.Sprintf("the registration fields %s are read on a tenant admin's registration alone; this registration resolves to a layer owned by the caller with visibility users:[<registrant>], so re-send it without them or ask an administrator to run it",
					strings.Join(asserted, ", ")),
				map[string]any{"constraint": "admin_only_fields"})
			return false
		}
	}

	cfg := store.LayerConfig{
		TenantID:        tenantID,
		ID:              req.ID,
		SourceType:      req.SourceType,
		Repo:            req.Repo,
		Ref:             req.Ref,
		Root:            req.Root,
		LocalPath:       req.LocalPath,
		UserDefined:     userDefined,
		GitProvider:     req.GitProvider,
		ForcePushPolicy: req.ForcePushPolicy,
		CreatedAt:       time.Now().UTC(),
	}
	// Spec: §4.7.11 (Layer trust policy)
	cfg = cfg.WithTrustPolicy(store.PolicyOf(trust))

	if userDefined {
		// spec: §4.6 / §7.3.1 — a user-defined layer has implicit visibility
		// users:[<registrant>]; the field is set automatically and cannot be
		// widened. Derive the owner from the authenticated identity so a
		// caller cannot register a layer owned by an arbitrary subject; with
		// no identity (a no-identity standalone/filesystem deployment, where
		// visibility is bypassed per §4.6) fall back to the request body.
		// Discard any caller-supplied public/organization/groups.
		if caller.IsAuthenticated && caller.Sub != "" {
			cfg.Owner = caller.Sub
		} else {
			cfg.Owner = req.Owner
		}
		// spec: §4.6 / §14.9 — a user-defined layer with no resolvable owner
		// has no visibility entries and is unreachable (visible to no one).
		// Reject the registration rather than persist an orphaned, invisible
		// row that not even the registrant can see.
		if cfg.Owner == "" {
			writeError(w, http.StatusForbidden, "auth.forbidden",
				"user-defined layer registration requires an authenticated identity")
			return false
		}
		cfg.Users = []string{cfg.Owner}
	} else {
		cfg.Owner = req.Owner
		cfg.Public = req.Public
		cfg.Organization = req.Organization
		cfg.Groups = req.Groups
		cfg.Users = req.Users
	}

	// spec: §7.3.1 — this switch sets the credential the registration stores.
	// The keep case runs here, below the class and owner resolution, because
	// it compares the resolved class and owner with the stored layer's; above
	// that resolution it would carry alice's credential to an admin-defined
	// layer registered under the same ID. With neither case the literal above
	// stores req.Repo with no credential.
	switch {
	case req.RepoToken != "":
		// The error is discarded because repoCredentialError above refused
		// every input WithCredential refuses: a repo the members do not apply
		// to, a refused username byte, and a refused token byte. urlCredentialError
		// refused a repo carrying userinfo of its own.
		registered, _ := repourl.WithCredential(req.Repo, string(req.RepoUsername), string(req.RepoToken))
		cfg.Repo, cfg.RegisteredRepo = store.SplitLayerRepo(registered, sql.NullString{})
	case exists && keepsStoredRemote(stored, req, cfg):
		cfg.Repo, cfg.RegisteredRepo = store.SplitLayerRepo(stored.CloneRepo(), sql.NullString{})
	}
	if declared {
		if msg := e.declaredRegistrationError(stored, exists, trustP, trust, cfg); msg != "" {
			writeError(w, http.StatusBadRequest, "registry.invalid_argument", msg)
			return false
		}
		cfg = cfg.WithTrustPolicy(store.PolicyOf(stored))
		// Spec: §7.3.1 (Declared layers) — a registration that restates a
		// declared layer keeps the record that a start wrote it from the
		// declaration, so a later removal of its entry still draws the
		// start's warning.
		cfg.Declared = true
	}

	// spec: §7.3.1 / §1.4 — cap of N user-defined layers per identity
	// (default 3, configurable per tenant). Count the registrant's
	// existing user-defined layers and reject when accepting this one
	// would exceed the cap. Re-registering an already-owned layer (same
	// id) is an update and does not count as an additional layer.
	if cfg.UserDefined {
		if capN := e.effectiveLayerCap(r.Context(), tenantID); capN > 0 {
			existing, err := e.store.ListLayerConfigs(r.Context(), tenantID)
			if err != nil {
				writeUnavailable(w, r, err)
				return false
			}
			owned := 0
			for _, l := range existing {
				if l.UserDefined && l.Owner == cfg.Owner && l.ID != cfg.ID {
					owned++
				}
			}
			if owned+1 > capN {
				who := cfg.Owner
				if who == "" {
					who = "the registrant"
				}
				// spec: SS 6.10 — carry the machine-readable cap and the
				// caller's current count in `details` so a client can render
				// the limit without parsing the message.
				writeErrorDetails(w, http.StatusTooManyRequests, "quota.layer_count_exceeded",
					fmt.Sprintf("user-defined layer cap of %d reached for %s", capN, who),
					map[string]any{"limit": capN, "current": owned})
				return false
			}
		}
	}

	// §4.6 / PODIUM_DEFAULT_LAYER_VISIBILITY: when no explicit
	// visibility is supplied by an admin-defined layer, fall back
	// to the deployment-configured default. "private" is the
	// safe default — admins must opt in to broader visibility.
	if !cfg.UserDefined && !cfg.Public && !cfg.Organization &&
		len(cfg.Groups) == 0 && len(cfg.Users) == 0 {
		switch e.defaultLayerVisibility {
		case "public":
			cfg.Public = true
		case "organization":
			cfg.Organization = true
		}
		// "private" / unset / unknown: leave the layer with no visibility
		// filters, so only explicit grants see it. §13.12 admits no other
		// value and serverboot refuses one at startup; an embedder that
		// passes one gets private here.
	}

	// spec: §7.3.1 (Visibility entries) — the owner and the users entry the
	// registry resolved from the caller's identity are checked on the same
	// terms as the request's own. The request-side check above cannot see
	// them: a trusted-headers subject can carry a tab or a C1 control
	// character, and an OIDC sub is any JSON string, so without this check
	// such a subject is stored as an entry or, holding a line feed, reaches
	// the store's backstop as a 500.
	if msg := visibilityEntryError(cfg.Owner, cfg.Groups, cfg.Users); msg != "" {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument",
			"the registrant's identity cannot be stored as a visibility entry: "+msg)
		return false
	}

	// Spec: §7.3.1 (Declared layers) — a registration under a declared ID
	// that would change a member the next start rewrites from registry.yaml,
	// after the deployment default applies, is refused. It writes nothing and
	// mints no secret. A registration it admits keeps the declared order.
	if declared && exists {
		if changed := declaredMembersChanged(stored, cfg); len(changed) > 0 {
			writeError(w, http.StatusBadRequest, "registry.invalid_argument", declaredMembersRefusal(cfg.ID, changed))
			return false
		}
	}

	// Pick a default order: the highest existing ord + 10.
	switch existing, err := e.store.ListLayerConfigs(r.Context(), tenantID); {
	case declared && exists:
		cfg.Order = stored.Order
	case err == nil && len(existing) > 0:
		cfg.Order = existing[len(existing)-1].Order + store.LayerOrderStep
	default:
		cfg.Order = store.LayerOrderStep
	}

	// Generate the webhook HMAC secret for git sources (§7.3.1).
	if cfg.SourceType == "git" {
		secret, err := generateSecret()
		if err != nil {
			writeUnavailable(w, r, err)
			return false
		}
		cfg.WebhookSecret = secret
	}

	switch err := e.writeRegistration(r.Context(), cfg, stored, exists); {
	case errors.Is(err, store.ErrLayerChanged):
		// Spec: §7.3.1 (Concurrent writes of a layer) — another register,
		// update, reorder, or start wrote the layer after the read above, or
		// a layer appeared under an ID the read found unused; the register
		// stores nothing and is evaluated again against the stored layer.
		return writeContended(w, last)
	case err != nil:
		writeUnavailable(w, r, err)
		return false
	}
	// spec §8.1: a user registering a personal layer emits
	// layer.user_registered; an admin adding an admin-defined layer emits
	// layer.config_changed.
	prior := store.LayerConfig{}
	if exists {
		prior = stored
	}
	e.emitLayerEvent(r, store.LayerConfig{}, cfg, "register", trustEventFields(prior, cfg))
	e.afterTrustWrite(r, prior, exists, cfg)

	resp := LayerRegisterResponse{Layer: wireLayer(cfg), Warnings: e.responseWarnings(r.Context(), cfg)}
	if cfg.SourceType == "git" {
		resp.WebhookURL = e.webhookURL(cfg.TenantID, cfg.ID)
		resp.WebhookSecret = cfg.WebhookSecret
	}
	writeJSON(w, http.StatusCreated, resp)
	return false
}

// list handles GET /v1/layers. With ?deleted=true it returns the
// soft-deleted layers still inside the §8.4 30-day recovery window so an
// admin can see what RestoreLayerConfig can recover.
//
// Both arms refuse a credential the request-time verifier could not verify,
// and both narrow what they return to the caller's §7.3.1 read scope, so the
// soft-deleted arm discloses no more than the live one.
//
// A request a multi-tenant registry routes to no tenant acts in a tenant that
// holds no layers, so it reads an empty list on either arm. The check runs
// after the credential refusal, which takes precedence, and before the
// whole-list admission readableBy grants on a public-mode registry.
//
// Spec: §4.6, §6.10, §7.3.1 (Tenant selection)
func (e *LayerEndpoint) list(w http.ResponseWriter, r *http.Request) {
	caller, ok := e.verifiedCaller(w, r)
	if !ok {
		return
	}
	tenantID, routed := e.tenant(r.Context())
	if !routed {
		writeJSON(w, http.StatusOK, map[string]any{"layers": []LayerObject{}})
		return
	}
	fetch := e.store.ListLayerConfigs
	if r.URL.Query().Get("deleted") == "true" {
		fetch = e.store.ListDeletedLayerConfigs
	}
	layers, err := fetch(r.Context(), tenantID)
	if err != nil {
		writeUnavailable(w, r, err)
		return
	}
	if r.URL.Query().Get("deleted") == "true" {
		// Spec: §8.4 — only layers still within the recovery window are
		// restorable, so only they are listed.
		layers = e.recovery.withinWindow(layers)
	}
	writeJSON(w, http.StatusOK, map[string]any{"layers": e.readableBy(r, tenantID, caller, layers)})
}

// restore handles POST /v1/layers/restore?id=ID. It clears the §8.4
// soft-delete tombstone on a layer unregistered by its owner (and the
// artifacts ingested from it), recovering them within the 30-day window.
// An admin-defined layer requires admin authorization; a user-defined
// layer's owner can recover their own layer.
func (e *LayerEndpoint) restore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
		return
	}
	if rejectIfReadOnly(w, e.mode) {
		return
	}
	tenantID, ok := e.requireTenant(w, r)
	if !ok {
		return
	}
	if e.refuseWithoutOperatorToken(w, r) {
		return
	}
	id := r.URL.Query().Get("id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", "id query param required")
		return
	}
	// Locate the soft-deleted layer so authorization and the audit record
	// see its UserDefined / Owner attributes (a restored layer is hidden
	// from GetLayerConfig until the tombstone is cleared).
	deleted, err := e.store.ListDeletedLayerConfigs(r.Context(), tenantID)
	if err != nil {
		writeUnavailable(w, r, err)
		return
	}
	var cfg store.LayerConfig
	found := false
	for _, l := range deleted {
		if l.ID == id {
			cfg, found = l, true
			break
		}
	}
	// Spec: §7.3.1 (Write refusals for a layer the caller cannot see) — a
	// tombstoned layer the soft-deleted list arm withholds reads as absent.
	if !found {
		e.evaluateMissing(r, tenantID, id)
	}
	if !found || e.hiddenFromWriter(r, tenantID, cfg) {
		writeError(w, http.StatusNotFound, "registry.not_found", "no recoverable layer: "+id)
		return
	}
	// Spec: §8.4 — a layer past its recovery window is not restorable: the
	// store retention sweep can already have deleted its vectors.
	if !e.recovery.recoverable(cfg) {
		writeError(w, http.StatusNotFound, "registry.not_found", "no recoverable layer: "+id+": its recovery window has ended")
		return
	}
	// spec: §7.3.1 — the layer-write authorization rule, evaluated against
	// the tombstoned layer's stored class and owner.
	if err := e.authorizeLayerWrite(r, cfg); err != nil {
		writeError(w, http.StatusForbidden, "auth.forbidden", err.Error())
		return
	}
	// Spec: §7.3.1 (Layer IDs) — a restore of a layer whose ID breaks the
	// rule would return a layer the registry serves nothing from.
	if refuseRestoreInvalidID(w, cfg) {
		return
	}
	// spec: §7.3.1 — the local-source authorization rule, evaluated against
	// the tombstoned layer's stored source. A restore returns a layer whose
	// next ingest re-reads that path, so it takes the same arm.
	if !e.authorizeLocalSource(w, r, cfg.SourceType, cfg.LocalPath, cfg.CloneRepo()) {
		return
	}
	if err := e.store.RestoreLayerConfig(r.Context(), tenantID, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "registry.not_found", "no recoverable layer: "+id)
			return
		}
		writeUnavailable(w, r, err)
		return
	}
	e.emitLayerEvent(r, store.LayerConfig{}, cfg, "restore", nil)
	resp := map[string]any{"restored": id}
	if warnings := e.visibilityWarnings(cfg); len(warnings) > 0 {
		resp["warnings"] = warnings
	}
	writeJSON(w, http.StatusOK, resp)
}

// unregister handles DELETE /v1/layers?id=ID.
func (e *LayerEndpoint) unregister(w http.ResponseWriter, r *http.Request) {
	if rejectIfReadOnly(w, e.mode) {
		return
	}
	tenantID, ok := e.requireTenant(w, r)
	if !ok {
		return
	}
	if e.refuseWithoutOperatorToken(w, r) {
		return
	}
	id := r.URL.Query().Get("id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", "id query param required")
		return
	}
	cfg, ok := e.writableLayer(w, r, tenantID, id)
	if !ok {
		return
	}
	// spec: §7.3.1 — the layer-write authorization rule.
	if err := e.authorizeLayerWrite(r, cfg); err != nil {
		writeError(w, http.StatusForbidden, "auth.forbidden", err.Error())
		return
	}
	// Spec: §7.3.1 (Declared layers) — the next start registers a declared
	// layer again, so an unregister of one is refused.
	if e.isDeclared(tenantID, id) {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", declaredUnregisterRefusal(id))
		return
	}
	if err := e.store.DeleteLayerConfig(r.Context(), tenantID, id); err != nil {
		writeUnavailable(w, r, err)
		return
	}
	// spec §8.1: unregistering a personal layer emits layer.user_registered;
	// removing an admin-defined layer emits layer.config_changed.
	e.emitLayerEvent(r, store.LayerConfig{}, cfg, "unregister", nil)
	writeJSON(w, http.StatusOK, map[string]any{"unregistered": id})
}

// reorder handles POST /v1/layers/reorder.
//
// A credential the request-time verifier could not verify is refused before
// any layer is restamped, and the response body reports the same set the list
// read would, so a caller who owns one personal layer does not read the
// tenant's whole list back through a reorder.
//
// Spec: §4.6, §6.10, §7.3.1
func (e *LayerEndpoint) reorder(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
		return
	}
	caller, ok := e.verifiedCaller(w, r)
	if !ok {
		return
	}
	if rejectIfReadOnly(w, e.mode) {
		return
	}
	tenantID, ok := e.requireTenant(w, r)
	if !ok {
		return
	}
	if e.refuseWithoutOperatorToken(w, r) {
		return
	}
	var req struct {
		Order []string `json:"order"`
	}
	if !decodeBody(w, r, e.maxBody, &req) {
		return
	}
	for attempt := 1; ; attempt++ {
		if !e.reorderAttempt(w, r, tenantID, caller, req.Order, attempt == layerWriteAttempts) {
			return
		}
	}
}

// reorderAttempt runs one attempt of a reorder against the layers as the
// store holds them now: it reads every layer, evaluates every refusal over
// all of them, and writes the orders. It reports whether the write met a
// named layer another writer changed and the reorder is to be attempted
// again; otherwise it has written the response. last makes such a write the
// final one, answered 503 registry.unavailable with every order as it was.
//
// Spec: §7.3.1 (Concurrent writes of a layer)
func (e *LayerEndpoint) reorderAttempt(w http.ResponseWriter, r *http.Request, tenantID string, caller layer.Identity, order []string, last bool) bool {
	req := struct{ Order []string }{Order: order}
	layers, err := e.store.ListLayerConfigs(r.Context(), tenantID)
	if err != nil {
		writeUnavailable(w, r, err)
		return false
	}
	byID := map[string]store.LayerConfig{}
	for _, l := range layers {
		byID[l.ID] = l
	}
	// Verify the caller is authorized for each affected layer.
	for _, id := range req.Order {
		l, ok := byID[id]
		// Spec: §7.3.1 (Write refusals for a layer the caller cannot see) —
		// the rule runs for a missing ID too, so both cost the same lookups.
		if !ok {
			e.evaluateMissing(r, tenantID, id)
		}
		if !ok || e.hiddenFromWriter(r, tenantID, l) {
			writeError(w, http.StatusNotFound, "registry.not_found", "no such layer: "+id)
			return false
		}
		// spec: §7.3.1 — the layer-write authorization rule, evaluated for
		// each affected layer.
		if err := e.authorizeLayerWrite(r, l); err != nil {
			writeError(w, http.StatusForbidden, "auth.forbidden", err.Error())
			return false
		}
		// Spec: §7.3.1 (Layer IDs) — evaluated in request order.
		if refuseStoredInvalidID(w, l) {
			return false
		}
	}
	// Spec: §7.3.1 (Declared layers) — the next start restores a declared
	// layer's position, so a reorder that would move one is refused before
	// any order is written.
	if moved := e.declaredLayerMoved(tenantID, byID, req.Order); moved != "" {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", declaredOrderRefusal(moved))
		return false
	}
	orders := make([]store.LayerOrderWrite, 0, len(req.Order))
	for i, id := range req.Order {
		l := byID[id]
		orders = append(orders, store.LayerOrderWrite{ID: id, Order: (i + 1) * store.LayerOrderStep, CreatedAt: l.CreatedAt, Revision: l.Revision})
	}
	// Spec: §7.3.1 (Concurrent writes of a layer) — the reorder writes the
	// order alone, every order in one store write that applies only while no
	// register, update, reorder, or start has written a named layer since
	// the read above; otherwise it writes no order and reads every layer
	// again. Spec: §7.3.1 (Writes on an unregistered layer) — a layer
	// unregistered, or registered again, since the read is left as it is,
	// and the reorder writes the order of every other layer it names.
	unregistered, err := e.store.ReorderLayerConfigs(r.Context(), tenantID, orders)
	switch {
	case errors.Is(err, store.ErrLayerChanged):
		return writeContended(w, last)
	case err != nil:
		writeUnavailable(w, r, err)
		return false
	}
	updated, _ := e.store.ListLayerConfigs(r.Context(), tenantID)
	sort.Slice(updated, func(i, j int) bool { return updated[i].Order < updated[j].Order })
	// spec §8.1, §7.3.1: a reorder records one layer.config_changed on the
	// identifiers it named, whatever the class of the layers it names, where
	// the resulting precedence sequence differs from the one the tenant held.
	// The stored order integers cannot serve the comparison: the loop above
	// renumbers every named layer to (i + 1) * 10 whatever the result, so a
	// tenant whose orders were seeded otherwise would report a change on a
	// reorder that changed no precedence.
	//
	// A layer unregistered during the reorder leaves both sequences out of
	// the comparison, so the unregister alone records no reorder event.
	held := slices.DeleteFunc(slices.Clone(layers), func(l store.LayerConfig) bool { return slices.Contains(unregistered, l.ID) })
	if !slices.Equal(precedenceSequence(held), precedenceSequence(updated)) {
		e.emitAudit(r, audit.EventLayerConfigChanged,
			strings.Join(req.Order, ","), map[string]string{"action": "reorder"})
		// Spec: §7.6 — the scope names every reordered layer, in request
		// order, so the stream delivers the event to a subscriber who can
		// see at least one of them and rewrites `layer` to that subset.
		scope := core.EventScope{TenantID: tenantID, Layers: req.Order}
		e.publishConfigChanged(r.Context(), scope, strings.Join(req.Order, ","), "reorder")
	}
	if len(unregistered) > 0 {
		writeError(w, http.StatusNotFound, "registry.not_found", "no such layer: "+unregistered[0])
		return false
	}
	writeJSON(w, http.StatusOK, map[string]any{"layers": e.readableBy(r, tenantID, caller, updated)})
	return false
}

// reingestRequest is the optional POST /v1/layers/reingest body. The §7.3.1
// manual reingest path carries a break-glass override here so an operator can
// bypass an active freeze window (§4.7.2).
type reingestRequest struct {
	BreakGlass    bool     `json:"break_glass,omitempty"`
	Justification string   `json:"justification,omitempty"`
	Approvers     []string `json:"approvers,omitempty"`
	// markResetRequest requests the §4.7.11 mark reset, which the cycle
	// applies in the write that claims the layer.
	markResetRequest
}

// reingest handles POST /v1/layers/reingest?id=ID, the §7.3.1 manual reingest
// trigger ("forces a fresh snapshot regardless of the trigger model"). When a
// reingest runner is wired it resolves the layer's source provider and runs
// the ingest pipeline, returning the result summary. An optional break-glass
// body bypasses an active freeze window (§4.7.2). Without a runner the handler
// records the intent (the queue-only response).
func (e *LayerEndpoint) reingest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
		return
	}
	if rejectIfReadOnly(w, e.mode) {
		return
	}
	tenantID, ok := e.requireTenant(w, r)
	if !ok {
		return
	}
	if e.refuseWithoutOperatorToken(w, r) {
		return
	}
	id := r.URL.Query().Get("id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", "id query param required")
		return
	}
	// The break-glass override is optional; an empty or absent body means a
	// plain reingest. Decode leniently so a nil body (CLI watch, tests) is
	// not an error.
	raw, ok := readBody(w, r, e.maxBody)
	if !ok {
		return
	}
	var body reingestRequest
	if err := json.NewDecoder(bytes.NewReader(raw)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return
	}
	var bg *BreakGlass
	if body.BreakGlass {
		// spec: §4.7.2 — break-glass requires a justification. Reject the
		// request before touching the pipeline when it is missing.
		if body.Justification == "" {
			writeError(w, http.StatusBadRequest, "registry.invalid_argument",
				"break-glass requires a justification")
			return
		}
		bg = &BreakGlass{Justification: body.Justification, Approvers: body.Approvers}
	}
	cfg, ok := e.writableLayer(w, r, tenantID, id)
	if !ok {
		return
	}
	// spec: §7.3.1 — the layer-write authorization rule runs after the layer
	// is loaded, which is what supplies the owner to compare against, and
	// before the pipeline, so a refused caller triggers neither a Git fetch
	// nor the break-glass freeze bypass (§4.7.2).
	if err := e.authorizeLayerWrite(r, cfg); err != nil {
		writeError(w, http.StatusForbidden, "auth.forbidden", err.Error())
		return
	}
	// Spec: §7.3.1 (Layer IDs), §4.6 — no ingest cycle runs for a layer
	// whose ID breaks the rule.
	if refuseStoredInvalidID(w, cfg) {
		return
	}
	// spec: §7.3.1 — the local-source authorization rule. A reingest
	// re-reads the stored layer's filesystem path with the registry
	// process's own rights, so it is a tenant admin's operation.
	if !e.authorizeLocalSource(w, r, cfg.SourceType, cfg.LocalPath, cfg.CloneRepo()) {
		return
	}
	// Spec: §4.7.11 (Mark reset) — the reset needs the layer write
	// authority above, and the cycle applies it with its claim.
	reset, err := markReset(body.markResetRequest, cfg, e.answersLineage(cfg.SourceType))
	if err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return
	}
	if reset != nil {
		// A registry with no ingest pipeline records the reingest as queued
		// and would drop the reset, so it refuses the request instead.
		if e.reingestRunner == nil {
			writeError(w, http.StatusBadRequest, "registry.invalid_argument",
				"reset_attestation_mark needs the ingest pipeline, which this registry does not run")
			return
		}
		r = r.WithContext(WithMarkReset(r.Context(), reset))
	}
	e.runIngestAndRespond(w, r, cfg, bg)
}

// runIngestAndRespond drives the ingest pipeline for a resolved layer (shared
// by the manual reingest and inbound-webhook triggers) and writes the §7.3.1
// result summary. With no runner wired it records the intent only.
func (e *LayerEndpoint) runIngestAndRespond(w http.ResponseWriter, r *http.Request, cfg store.LayerConfig, bg *BreakGlass) {
	if e.reingestRunner == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"queued":    cfg.ID,
			"queued_at": e.now().Format(time.RFC3339),
		})
		return
	}
	res, err := e.reingestRunner(r.Context(), cfg, bg)
	// Spec: §7.3.1 (Removed artifacts) — the layer was unregistered while the
	// cycle waited for it, so the reingest is answered as one of a layer that
	// is not registered rather than as an empty success or a failure.
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "registry.not_found", "no such layer: "+cfg.ID)
		return
	}
	if err != nil {
		// spec §9: fire a §9.1 operational notification on an ingest-failure so a
		// configured NotificationProvider alerts the operator. Delivery is
		// best-effort; the structured error envelope is written regardless.
		e.notifyIngestFailure(r.Context(), cfg, err)
		writeReingestError(w, r, err, res)
		return
	}
	// §0 quickstart: report the (artifact_id, version) pairs the snapshot
	// produced so the CLI can print the per-artifact confirmation line. The
	// list covers both the newly accepted pairs and the unchanged ones, so
	// each entry carries the status that says which count it belongs to and
	// a reader can itemise either one.
	arts := make([]map[string]string, 0, len(res.Ingested))
	for _, a := range res.Ingested {
		status := "unchanged"
		if a.Accepted {
			status = "accepted"
		}
		arts = append(arts, map[string]string{"id": a.ArtifactID, "version": a.Version, "status": status})
	}
	// spec: §4.6 / §3.3 — surface the non-blocking ingest advisories (e.g. the
	// cross-layer license change) so a publisher reingesting at
	// runtime sees the same flags the boot path logs.
	advisories := make([]map[string]string, 0, len(res.Advisories))
	for _, a := range res.Advisories {
		advisories = append(advisories, map[string]string{
			"artifact_id": a.ArtifactID,
			"code":        a.Code,
			"severity":    string(a.Severity),
			"message":     a.Message,
		})
	}
	// spec: §7.3.1 — "Same version, different content_hash | Rejected as
	// ingest.immutable_violation", and ingest.immutable_violation is one of the
	// §7.3.1 error codes. Report each same-version content conflict as a
	// per-artifact object carrying the named code and the conflicting
	// (artifact_id, version) plus the old/new hashes so the author can tell
	// which artifact collided and bump its version, rather than the
	// opaque count this previously returned.
	conflicts := make([]map[string]any, 0, len(res.Conflicts))
	for _, c := range res.Conflicts {
		entry := map[string]any{
			"artifact_id": c.ArtifactID,
			"version":     c.Version,
			"new_hash":    c.NewHash,
			"code":        "ingest.immutable_violation",
		}
		// The holder's hash is unknown only when the commit refused the
		// version and no holding row could be read afterwards; an empty
		// value would misreport it.
		if c.OldHash != "" {
			entry["old_hash"] = c.OldHash
		}
		// Spec: §7.3.1 (Removed artifacts) — a removed version holds its
		// (id, version) whatever the new content hash is, so the entry says so
		// and a reader does not take equal hashes for a content difference.
		if c.Removed {
			entry["removed"] = true
		}
		conflicts = append(conflicts, entry)
	}
	// A snapshot whose only outcome is conflicts (nothing accepted, nothing
	// idempotent) is a pure rejection: surface it as the §6.10
	// ingest.immutable_violation error envelope (HTTP 409, matching
	// ingest.frozen / ingest.history_rewritten) so a manual reingest or webhook
	// delivery sees the rejection the spec promises. This mirrors the
	// pipeline's lint hard-error rule (ingest.Ingest returns ErrLintFailed only
	// when nothing else succeeded), so a mixed snapshot still returns 200 with
	// the accepted artifacts and the conflicts reported per-artifact.
	if len(res.Conflicts) > 0 && res.Accepted == 0 && res.Idempotent == 0 {
		msg := conflictMessage(res.Conflicts[0])
		if len(res.Conflicts) > 1 {
			msg = fmt.Sprintf("%s (and %d more)", msg, len(res.Conflicts)-1)
		}
		details := map[string]any{"conflicts": conflicts}
		if len(res.Removed) > 0 {
			details["removed"] = res.Removed
		}
		writeErrorDetails(w, http.StatusConflict, "ingest.immutable_violation", msg, details)
		return
	}
	// spec: §7.3.1 / §4.1 / §4.6 — surface the artifacts the snapshot dropped
	// for reasons other than lint or immutability (sensitivity floor,
	// cross-layer collision, the §4.1 unparseable-manifest rule's
	// manifest_unparseable, the §4.6 no-inheritance rule's extends_removed,
	// the §4.1 removed-type rule's type_removed, the §4.1 MCP server name
	// rule's mcp_server_name, the §4.2 control-character rule's
	// id_control_character, the §4.2 ID length rule's id_length, the
	// registry-assigned-version rule, quota). Without this a reingest that
	// accepts nothing returns accepted:0 with no indication of why, which is
	// indistinguishable from "the snapshot was empty." An entry carries
	// details only when the rejecting rule defines them, as the
	// manifest_unparseable, extends_removed, type_removed, mcp_server_name,
	// id_control_character, id_length, and auto_version_duplicate_content
	// constraints are.
	//
	// Spec: §6.10 (Internal failures) — a reason that holds a dependency's
	// error is replaced by its fixed text and logged under the trace ID the
	// body then carries.
	var traceID string
	rejected := make([]map[string]any, 0, len(res.Rejected))
	for _, rj := range res.Rejected {
		entry := map[string]any{
			"artifact_id": rj.ArtifactID,
			"code":        rj.Code,
			"reason":      publicReason(r, &traceID, rj.ArtifactID, rj.Reason, rj.PublicReason),
		}
		if len(rj.Details) > 0 {
			entry["details"] = rj.Details
		}
		rejected = append(rejected, entry)
	}
	// §4.7 hybrid search: an artifact whose manifest stored but whose embedding
	// call failed is searchable by BM25 only until `podium admin reembed`.
	embeddingFailures := make([]map[string]string, 0, len(res.EmbeddingFailures))
	for _, ef := range res.EmbeddingFailures {
		embeddingFailures = append(embeddingFailures, map[string]string{
			"artifact_id": ef.ArtifactID,
			"version":     ef.Version,
			"reason":      publicReason(r, &traceID, ef.ArtifactID+"@"+ef.Version, ef.Reason, ef.PublicReason),
		})
	}
	body := map[string]any{
		"queued":             cfg.ID,
		"queued_at":          e.now().Format(time.RFC3339),
		"layer":              cfg.ID,
		"accepted":           res.Accepted,
		"idempotent":         res.Idempotent,
		"conflicts":          conflicts,
		"lint_failures":      len(res.LintFailures),
		"rejected":           rejected,
		"embedding_failures": embeddingFailures,
		"artifacts":          arts,
		"advisories":         advisories,
		// Spec: §7.3.1 (Removed artifacts). A completed cycle sets the slice,
		// so it marshals as [] when the cycle removed nothing.
		"removed": res.Removed,
		// Spec: §7.3.1 (Removed artifacts) — true when a later cycle of the
		// layer claimed it and this cycle stopped at a check, so a caller can
		// tell that outcome from an ingest that found nothing to change.
		"superseded": res.Superseded,
	}
	if traceID != "" {
		body["trace_id"] = traceID
	}
	writeJSON(w, http.StatusOK, body)
}

// conflictMessage is the ingest.immutable_violation message for one conflict.
// A removed version holds its (id, version) whatever the new content hash is,
// so its message states the removal rather than a content difference. The
// layer that contributed the version can be live or unregistered, so the
// message names both ways that layer serves the version again: a reingest of
// the same content into it, or, for a version its unregister removed, a
// restore of the layer.
//
// Spec: §7.3.1 (Removed artifacts)
func conflictMessage(c ingest.ConflictReport) string {
	if c.Removed {
		return fmt.Sprintf("same-version conflict: %s@%s is a removed version, which only the layer that contributed it serves again, by a reingest of the same content or, when the layer's unregister removed it, a restore of the layer, until the registry purges it; bump the version",
			c.ArtifactID, c.Version)
	}
	return fmt.Sprintf("same-version content conflict: %s@%s already exists with different content; bump the version",
		c.ArtifactID, c.Version)
}

// writeReingestError maps the ingest-pipeline sentinels to their §6.10
// structured error codes and HTTP status. res is the cycle's result when the
// pipeline returned one with the error; a lint failure after the cycle read
// the whole snapshot carries the artifacts it removed in details.removed.
//
// Spec: §7.3.1 (Removed artifacts), §6.10
func writeReingestError(w http.ResponseWriter, r *http.Request, err error, res *ingest.Result) {
	switch {
	case errors.Is(err, ingest.ErrFrozen):
		writeError(w, http.StatusConflict, "ingest.frozen", err.Error())
	case errors.Is(err, ingest.ErrHistoryRewritten):
		writeError(w, http.StatusConflict, "ingest.history_rewritten", err.Error())
	case errors.Is(err, ingest.ErrAttestationRefused):
		// Spec: §4.7.11 (Ingest verification) — a refused cycle answers with
		// the attestation code and its details object.
		e, _ := spi.AsError(err)
		writeErrorDetails(w, http.StatusUnprocessableEntity, e.Code, err.Error(), e.Details)
	case errors.Is(err, ingest.ErrLintFailed), errors.Is(err, ingest.ErrInvalidArtifact):
		if res != nil && len(res.Removed) > 0 {
			writeErrorDetails(w, http.StatusUnprocessableEntity, "ingest.lint_failed", err.Error(),
				map[string]any{"removed": res.Removed})
			return
		}
		writeError(w, http.StatusUnprocessableEntity, "ingest.lint_failed", err.Error())
	case errors.Is(err, ingest.ErrQuotaExceeded):
		writeError(w, http.StatusTooManyRequests, "quota.storage_exceeded", err.Error())
	case errors.Is(err, ingest.ErrAuditVolumeExceeded):
		writeError(w, http.StatusTooManyRequests, "quota.audit_volume_exceeded", err.Error())
	case errors.Is(err, ingest.ErrAuditVolumeUnavailable):
		// Spec: §4.7.8 (The gate), §6.10 (Internal failures) — the store's
		// error stays in the log under the trace ID.
		writeInternalError(w, r, http.StatusServiceUnavailable, "registry.unavailable", err)
	case errors.Is(err, ingest.ErrPublicModeSensitive):
		writeError(w, http.StatusUnprocessableEntity, "ingest.public_mode_rejects_sensitive", err.Error())
	case errors.Is(err, source.ErrSourceUnreachable):
		// Spec: §7.3.1 (Git fetch: Deadline). A Git call that reached its
		// fetch deadline carries details naming the setting, the operation,
		// and the depth of the round that was running.
		if e, ok := spi.AsError(err); ok && len(e.Details) > 0 {
			writeErrorDetails(w, http.StatusBadGateway, "ingest.source_unreachable", err.Error(), e.Details)
			return
		}
		writeError(w, http.StatusBadGateway, "ingest.source_unreachable", err.Error())
	case errors.Is(err, source.ErrInvalidConfig):
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
	default:
		writeUnavailable(w, r, err)
	}
}

// notifyIngestFailure fires a §9.1 operational notification for a failed layer
// reingest. The severity is error, the title names the failing layer, and the
// body carries the ingest-pipeline error; a layer tag lets a receiver route on
// the layer id. A nil notifier (no configured provider) makes this a no-op.
//
// The tenant tag is the one the layer is stored under. The inbound webhook
// reaches this path with no routed context, so the stored record is the only
// tenant source that holds on every trigger.
//
// spec: §9 — "Delivery for ingest-failure and operational notifications."
func (e *LayerEndpoint) notifyIngestFailure(ctx context.Context, cfg store.LayerConfig, err error) {
	if e.notify == nil {
		return
	}
	e.notify(ctx, "error",
		fmt.Sprintf("ingest failed for layer %s", cfg.ID),
		err.Error(),
		map[string]string{"layer": cfg.ID, "tenant": cfg.TenantID})
}

// generateSecret returns a 32-byte hex-encoded HMAC secret for git
// webhook delivery (§7.3.1).
func generateSecret() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generateSecret: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// ErrAdminRequired is the sentinel test code reuses when injecting
// "this caller is not admin" into authAdmin. Real callers wire
// pkg/registry/core.AdminAuthorize, which surfaces ErrForbidden.
var ErrAdminRequired = errors.New("admin: caller lacks admin role")
