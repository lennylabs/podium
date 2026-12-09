// Package serverboot is the shared bootstrap for the registry HTTP
// server. The podium-server binary and the `podium serve`
// subcommand both call Run, so a single deployment ships only the
// `podium` binary and still has the standalone server available
// in-process.
//
// Configuration comes from PODIUM_* environment variables (§13.12)
// with `~/.podium/registry.yaml` filling in any unset values.
// Default behavior matches §13.10's zero-flag standalone
// deployment: SQLite metadata, filesystem object store, no auth,
// bound on 127.0.0.1:8080.
package serverboot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"gopkg.in/yaml.v3"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/internal/duration"
	"github.com/lennylabs/podium/internal/repourl"
	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/embedding"
	"github.com/lennylabs/podium/pkg/identity"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/layer/source"
	gitwebhook "github.com/lennylabs/podium/pkg/layer/webhook"
	"github.com/lennylabs/podium/pkg/lint"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/metrics"
	"github.com/lennylabs/podium/pkg/notification"
	"github.com/lennylabs/podium/pkg/objectstore"
	"github.com/lennylabs/podium/pkg/outbound"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/tracing"
	"github.com/lennylabs/podium/pkg/vector"
	"github.com/lennylabs/podium/pkg/webhook"
	"github.com/lennylabs/podium/web"
)

// envFirst returns the value of the first non-empty env var.
func envFirst(keys ...string) string {
	for _, k := range keys {
		if v := envValue(k); v != "" {
			return v
		}
	}
	return ""
}

// scimResolvesGroups reports whether a layer's §4.6 `groups:` filter expands
// against the §6.3.1 SCIM directory under the configured identity provider.
//
// The list is an allowlist over the providers whose caller identity comes from
// a credential the registry verifies: oidc-jwt resolves groups through SCIM or
// the IdpGroupMapping adapter applied to the token's group claim, and the
// §6.3.2 injected-session-token verifier reads the token's own subject and
// groups. It is not an allowlist over deployments that mount the receiver:
// trusted-headers mounts it and does not consult it, because there is no token
// to read and the gateway is the source of group membership (§6.3.3).
//
// The expander can only grant. layer.VisibleWith consults it exactly when the
// caller's own groups do not match, so consulting SCIM under trusted-headers
// would reverse a decision the gateway made and hand a caller a layer the
// gateway kept from it.
//
// The default arm denies, so an unset provider, the external value, and any
// provider added later resolve group membership from the caller's own identity
// until they are named here. A provider that gains directory-resolved group
// membership is added in the same change that gives it one.
//
// Spec: §6.3.1, §6.3.2, §6.3.3
func scimResolvesGroups(identityProvider string) bool {
	switch identityProvider {
	case "oidc-jwt", "injected-session-token":
		return true
	default:
		return false
	}
}

// openNotifier returns the §9 notification provider per
// PODIUM_NOTIFICATION_PROVIDER. Returns nil when unset or when the
// provider name resolves to "noop". smtpTLS is the validated
// PODIUM_NOTIFICATION_SMTP_TLS mode of the email provider.
func openNotifier(smtpTLS notification.SMTPTLSMode) notification.Provider {
	switch envValue("PODIUM_NOTIFICATION_PROVIDER") {
	case "", "noop":
		return nil
	case "log":
		return notification.LogProvider{}
	case "webhook":
		url := envValue("PODIUM_NOTIFICATION_WEBHOOK_URL")
		if url == "" {
			log.Printf("warning: PODIUM_NOTIFICATION_WEBHOOK_URL is required for webhook notifier")
			return nil
		}
		return notification.Webhook{
			URL:    url,
			Secret: envValue("PODIUM_NOTIFICATION_WEBHOOK_SECRET"),
		}
	case "email", "smtp":
		// §9.1 NotificationProvider email delivery over SMTP.
		smtp, ok := smtpNotifierFromEnv(smtpTLS)
		if !ok {
			log.Printf("warning: PODIUM_NOTIFICATION_SMTP_HOST and PODIUM_NOTIFICATION_SMTP_FROM are required for the email notifier")
			return nil
		}
		return smtp
	case "multi":
		// §9.1 "multi" combines the log provider with the webhook and
		// email providers when each is configured. Useful for
		// "alert + record" deployments.
		out := []notification.Provider{notification.LogProvider{}}
		if url := envValue("PODIUM_NOTIFICATION_WEBHOOK_URL"); url != "" {
			out = append(out, notification.Webhook{
				URL:    url,
				Secret: envValue("PODIUM_NOTIFICATION_WEBHOOK_SECRET"),
			})
		}
		if smtp, ok := smtpNotifierFromEnv(smtpTLS); ok {
			out = append(out, smtp)
		}
		return notification.MultiProvider{Providers: out}
	}
	log.Printf("warning: unknown PODIUM_NOTIFICATION_PROVIDER=%q",
		envValue("PODIUM_NOTIFICATION_PROVIDER"))
	return nil
}

// parseNotificationSMTPTLS reads PODIUM_NOTIFICATION_SMTP_TLS. The variable
// is in the white-space class (securityEnvs), so a white-space value is
// refused by whiteSpaceErrors and read here, through envValue, as unset; the
// empty string selects the default.
//
// Spec: §13.12 (Notifications, PODIUM_NOTIFICATION_SMTP_TLS)
func parseNotificationSMTPTLS() (notification.SMTPTLSMode, error) {
	mode, err := notification.ParseSMTPTLSMode(envValue("PODIUM_NOTIFICATION_SMTP_TLS"))
	if err != nil {
		return notification.SMTPTLSOpportunistic, fmt.Errorf("config.invalid: PODIUM_NOTIFICATION_SMTP_TLS takes %s or %s, got %q",
			notification.SMTPTLSOpportunistic, notification.SMTPTLSRequired, os.Getenv("PODIUM_NOTIFICATION_SMTP_TLS"))
	}
	return mode, nil
}

// smtpNotifierFromEnv builds the §9.1 email NotificationProvider from
// the PODIUM_NOTIFICATION_SMTP_* environment. Reports false when the
// required host or sender address is absent so the caller can warn and
// fall back. Per-notification Recipients override the configured
// PODIUM_NOTIFICATION_SMTP_TO list.
//
// Spec: §13.12 (Notifications, PODIUM_NOTIFICATION_SMTP_TLS)
func smtpNotifierFromEnv(tlsMode notification.SMTPTLSMode) (notification.SMTP, bool) {
	host := envValue("PODIUM_NOTIFICATION_SMTP_HOST")
	from := envValue("PODIUM_NOTIFICATION_SMTP_FROM")
	if host == "" || from == "" {
		return notification.SMTP{}, false
	}
	return notification.SMTP{
		Host:     host,
		Port:     envInt("PODIUM_NOTIFICATION_SMTP_PORT", 0),
		From:     from,
		To:       splitCSVTrim(envValue("PODIUM_NOTIFICATION_SMTP_TO")),
		Username: envValue("PODIUM_NOTIFICATION_SMTP_USERNAME"),
		Password: envValue("PODIUM_NOTIFICATION_SMTP_PASSWORD"),
		TLS:      tlsMode,
		// Spec: §13.12 (Notification email) — under cnsa2 the STARTTLS
		// session takes the smtp surface's configuration; nil keeps the
		// default.
		TLSConfig: outbound.Default().TLSConfig(cryptoprofile.SMTP),
	}, true
}

// splitCSVTrim splits a comma-separated list, trimming whitespace and
// dropping empty entries. Returns nil for an empty input.
func splitCSVTrim(raw string) []string {
	if raw == "" {
		return nil
	}
	out := []string{}
	for _, t := range strings.Split(raw, ",") {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// parseDurationList parses a comma-separated list of Go durations (for example
// "1s,5s,30s") into a slice, used by the §7.3.2 webhook retry-backoff override.
// Entries that do not parse or are negative are dropped; an empty or fully
// invalid input returns nil so the caller keeps its default schedule.
func parseDurationList(raw string) []time.Duration {
	parts := splitCSVTrim(raw)
	if len(parts) == 0 {
		return nil
	}
	out := make([]time.Duration, 0, len(parts))
	for _, p := range parts {
		d, err := duration.Parse(p)
		if err != nil || d < 0 {
			continue
		}
		out = append(out, d)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// webhookURLPolicy builds the §7.3.2 receiver-URL SSRF policy from the
// §13.12 PODIUM_WEBHOOK_ALLOWED_TARGETS env value, a comma-separated list
// of hosts or CIDRs the policy permits in addition to public addresses.
// An empty value yields the strict default that requires https and
// rejects loopback, link-local, and private targets with no allowlist
// overrides. NewURLPolicy validates every entry, so a malformed allowlist
// returns an error that aborts startup before any listener binds rather
// than silently widening the policy.
func webhookURLPolicy(raw string) (*webhook.URLPolicy, error) {
	p, err := webhook.NewURLPolicy(splitCSVTrim(raw))
	if err != nil {
		return nil, fmt.Errorf("PODIUM_WEBHOOK_ALLOWED_TARGETS: %w", err)
	}
	return p, nil
}

// newWebhookWorker builds the §7.3.2 delivery worker over st, with its
// attempts counted among writers and bounded by the writers' shutdown phase
// rather than by the shutdown signal (§13.12).
func newWebhookWorker(st store.WebhookStore, writers *backgroundWriters) *webhook.Worker {
	return &webhook.Worker{
		Store:          st,
		Ctx:            writers.deliveryContext(),
		Go:             writers.Go,
		AttemptTimeout: envPositiveDuration("PODIUM_WEBHOOK_ATTEMPT_TIMEOUT", webhook.DefaultAttemptTimeout),
		PollInterval:   envPositiveDuration("PODIUM_WEBHOOK_POLL_INTERVAL", webhook.DefaultPollInterval),
	}
}

// warnWebhookStorePath logs that a receiver file a release before 0.8.0 read
// is no longer read, so an operator who upgraded registers its receivers
// again rather than finding them silently gone. The registry neither opens
// nor imports the file.
//
// Spec: §13.12 (Webhooks)
func warnWebhookStorePath() {
	if path := envValue("PODIUM_WEBHOOK_STORE_PATH"); path != "" {
		log.Printf("warning: PODIUM_WEBHOOK_STORE_PATH is set, but the registry keeps webhook receivers in its metadata store and no longer reads a receiver file; the receivers of %s are not registered, so register them again with POST /v1/webhooks", path)
	}
}

// startWebhookDispatcher runs the §7.3.2 dispatcher of worker as one of
// writers until ctx, which ends when the shutdown begins, so a stopping
// replica expands, forms, and claims nothing more (§13.12).
func startWebhookDispatcher(ctx context.Context, worker *webhook.Worker, writers *backgroundWriters) {
	if !writers.Go("webhook dispatcher", func() { worker.Run(ctx) }) {
		log.Printf("webhook: dispatcher not started: the registry stopped")
	}
}

// adaptNotifier turns a notification.Provider into the
// core.NotificationFunc shape, swallowing errors (the registry
// keeps running on outage; the audit log records what happened).
func adaptNotifier(p notification.Provider) core.NotificationFunc {
	return func(ctx context.Context, severity, title, body string, tags map[string]string) {
		err := p.Notify(ctx, notification.Notification{
			Severity: notification.Severity(severity),
			Title:    title,
			Body:     body,
			Tags:     tags,
			Time:     time.Now().UTC(),
		})
		if err != nil {
			log.Printf("notification (%s): %v", p.ID(), err)
		}
	}
}

// envInt returns the integer value of an env var, or def when the
// var is unset or invalid.
func envInt(key string, def int) int {
	v := envValue(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return def
	}
	return n
}

// The §6.3.4 browser-flow defaults. The transaction TTL is the sign-in
// window §7.3.4 fixes for __Host-podium_auth's Max-Age. The exchange timeout
// follows the registry-side HTTP client the oidc-jwt verifier already uses
// against the same identity provider. The scope set is the default both
// shipped acquisition paths carry, so a deployment that configures nothing
// gets the same set from the browser and from the CLI.
const (
	defaultWebUIAuthTransactionTTL   = 10 * time.Minute
	defaultWebUIOAuthExchangeTimeout = 10 * time.Second
)

var defaultWebUIOAuthScopes = []string{"openid", "profile", "email", "groups"}

// envPositiveDuration returns the Go duration a variable names, clamping an
// unset, unparsable, or non-positive value to def. It does not reuse envInt,
// which returns its default for an unset, unparsable, or negative value and
// passes a literal 0 through: a zero deadline is no deadline at all, and a
// zero cookie Max-Age is not the sign-in window §7.3.4 bounds.
func envPositiveDuration(key string, def time.Duration) time.Duration {
	d, err := duration.Parse(envValue(key))
	if err != nil || d <= 0 {
		return def
	}
	return d
}

// envScopeSet returns the space-delimited scope set a variable names, or def
// when the variable is unset or names no scope. The default branch is
// load-bearing: an authorization request carrying no scope narrows every
// group-scoped visibility decision for browser callers alone.
func envScopeSet(key string, def []string) []string {
	scopes := strings.Fields(envValue(key))
	if len(scopes) == 0 {
		return def
	}
	return scopes
}

// oauthJWKSStaleGrace returns the §6.3.3 stale-JWKS grace the oidc-jwt
// verifier runs with: the resolved value, or the §13.12 default on a Config
// that LoadConfig did not build. validate refuses an invalid value before the
// verifier is built, so the verifier never runs with one.
func (c *Config) oauthJWKSStaleGrace() time.Duration {
	if c.jwksStaleGrace.source == "" {
		return identity.DefaultJWKSStaleGrace
	}
	return c.jwksStaleGrace.grace
}

func envInt64(key string, def int64) int64 {
	v := envValue(key)
	if v == "" {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return def
	}
	return n
}

// isManagedVectorBackend reports whether the configured vector backend is an
// external managed service (Pinecone, Weaviate, Qdrant, or any backend not
// collocated with the metadata store) rather than an in-process or
// store-collocated one (memory, sqlite-vec, pgvector). External backends route
// §4.7.2 embedding through the transactional outbox so ingest never blocks on
// the remote service.
func isManagedVectorBackend(id string) bool {
	switch id {
	case "", "none", "memory", "sqlite-vec", "pgvector":
		return false
	default:
		return true
	}
}

// parseAuditSampleRates parses the §8.4 sampling spec
// "TYPE=RATE,TYPE=RATE" (e.g. "domain.loaded=0.1,artifact.loaded=0.5")
// into a per-event-type keep-rate map. Malformed entries and rates
// outside [0,1] are skipped so a typo disables sampling for that type
// rather than dropping every event. Returns nil when nothing parses.
func parseAuditSampleRates(raw string) map[audit.EventType]float64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	out := map[audit.EventType]float64{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		eq := strings.LastIndex(part, "=")
		if eq <= 0 {
			continue
		}
		name := strings.TrimSpace(part[:eq])
		rate, err := strconv.ParseFloat(strings.TrimSpace(part[eq+1:]), 64)
		if err != nil || rate < 0 || rate > 1 {
			continue
		}
		out[audit.EventType(name)] = rate
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ingestLinter builds the ingest linter shared by the bootstrap paths:
// §4.4 prose-URL validation (offline per PODIUM_INGEST_OFFLINE) plus the
// §4.5.5 discovery-override warning when the tenant disabled per-domain
// overrides (allowPerDomain false).
func ingestLinter(allowPerDomain bool) *lint.Linter {
	lr := lint.NewIngestLinter(isTrue(envValue("PODIUM_INGEST_OFFLINE")))
	if !allowPerDomain {
		disabled := false
		lr.AllowPerDomainOverrides = &disabled
	}
	return lr
}

// parseBootstrapAdmins splits PODIUM_BOOTSTRAP_ADMINS into user IDs. The
// value accepts commas, whitespace, or both as separators (so a YAML list
// rendered as "alice@acme.com, bob@acme.com" and a shell-friendly
// "alice@acme.com bob@acme.com" both work). Empty fields are dropped.
//
// spec: §13.1.1 — the evaluation-stack bootstrap creates the first admin
// user, configurable via env vars.
func parseBootstrapAdmins(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// seedBootstrapAdmins grants the tenant admin role to each user in admins.
// It returns the number of grants applied. The operation is idempotent: the
// store's GrantAdmin upserts, so re-seeding an existing admin on a later boot
// is a no-op rather than an error. A single failed grant aborts and returns
// the error with the count applied so far.
//
// spec: §13.1.1 — the bootstrap step "creates the first tenant and admin
// user (configurable via env vars)". The default tenant is created by Run's
// caller before this runs.
func seedBootstrapAdmins(ctx context.Context, st store.Store, tenantID string, admins []string) (int, error) {
	seeded := 0
	for _, userID := range admins {
		if err := st.GrantAdmin(ctx, store.AdminGrant{UserID: userID, OrgID: tenantID}); err != nil {
			return seeded, fmt.Errorf("grant admin %q in %q: %w", userID, tenantID, err)
		}
		seeded++
	}
	return seeded, nil
}

// seedOperatorAdmins grants the §4.7.1 instance operator role to each identity
// in operators. The grant is cross-org, so it is not scoped to a tenant.
// Idempotent: re-seeding an existing grant is a no-op.
func seedOperatorAdmins(ctx context.Context, st store.Store, operators []string) (int, error) {
	seeded := 0
	for _, identity := range operators {
		if err := st.GrantOperator(ctx, identity); err != nil {
			return seeded, fmt.Errorf("grant operator %q: %w", identity, err)
		}
		seeded++
	}
	return seeded, nil
}

// bootstrapLayerPath ingests the filesystem registry at layerPath
// (when non-empty), persists a store.LayerConfig per resolved layer,
// and returns the in-memory []layer.Layer the core registry uses for
// visibility filtering. Returns an empty slice when layerPath is
// empty so the caller can pass the result straight into core.New.
//
// Ingest runs against context.Background: a bootstrap failure
// returns an error and aborts startup before any HTTP listener is
// bound, so there is no in-flight request context to thread through.
//
// Layer ordering follows filesystem.Open's resolution
// (alphabetical, or layer_order: when .registry-config sets it),
// with Order/Precedence assigned startOrder+1..startOrder+N
// (lowest-precedence first per §4.6). startOrder lets a caller append
// these layers after a declarative `layers:` list.
//
// vis is the deployment default visibility (§4.6 / §13.10): public for
// a no-identity-provider standalone, otherwise the configured default.
// It is the directory visibility of a layer that declares no visibility of
// its own. The start write applies the directory visibility under the
// §4.7.11 rules of a path-bootstrapped layer (startVisibility), and each
// returned layer carries the visibility its row holds after its startup
// ingest.
func bootstrapLayerPath(st store.Store, tenantID, layerPath string, vis layer.Visibility, startOrder int, allowPerDomain bool, resourcePut ingest.ResourcePutFunc, rejectAtOrAbove manifest.Sensitivity, signer ingest.SignerFunc, useVectorOutbox bool, collocatedVec collocatedVectorIngest, enforceSandbox bool, hostSandboxes []string, trust bootstrapTrust) ([]layer.Layer, error) {
	if layerPath == "" {
		return []layer.Layer{}, nil
	}
	fsReg, err := filesystem.Open(layerPath)
	if err != nil {
		return nil, fmt.Errorf("open layer path %s: %w", layerPath, err)
	}
	ctx := context.Background()
	layers := make([]layer.Layer, 0, len(fsReg.Layers))
	for i, l := range fsReg.Layers {
		order := (startOrder + i + 1) * store.LayerOrderStep
		// §4.6: the directory visibility is the visibility declared in the
		// layer's .layer-config, which filesystem.Open parses into
		// l.Visibility (the two Visibility types carry identical fields, so
		// the conversion is a direct copy). A layer that declares nothing
		// (no .layer-config, or a present file whose visibility block is
		// empty) takes vis. This mirrors how layerConfigFromEntry resolves
		// an empty declarative `visibility:` block, so both bootstrap paths
		// agree.
		dir := directoryVisibility{vis: layer.Visibility(l.Visibility), declared: true}
		if err := checkVisibilityEntries(dir.vis); err != nil {
			return nil, fmt.Errorf("config.invalid: layer %s: .layer-config visibility.%w", l.ID, err)
		}
		if visibilityIsEmpty(dir.vis) {
			dir = directoryVisibility{vis: vis}
		}
		// Persist a LayerConfig so /v1/layers, /v1/layers/reingest, and
		// the standalone web UI (§13.10) see the bootstrap layers. The
		// SourceType is "local" with LocalPath set to the resolved
		// directory so a future reingest can re-snapshot the same path. It
		// is written before the ingest because the ingest claims the stored
		// layer (§7.3.1).
		now := time.Now().UTC()
		cfg := store.LayerConfig{
			TenantID:   tenantID,
			ID:         l.ID,
			SourceType: "local",
			LocalPath:  l.Path,
			Order:      order,
			CreatedAt:  now,
		}
		// Spec: §7.3.1 (Layer trust policy), §4.7.11 (Local layers and the
		// standalone bootstrap) — a re-seeded --layer-path layer keeps the
		// trust policy it stores, apart from the requirements and the root
		// that PODIUM_LAYER_TRUST_REQUIREMENTS_FILE sets. The start derives
		// the policy from the row each attempt of its write reads (§7.3.1
		// Concurrent writes of a layer).
		derive := func(c store.LayerConfig, prev *store.LayerConfig) (store.LayerConfig, string, error) {
			c, err := trust.applyTo(c, prev)
			return c, trust.mode(c), err
		}
		// Spec: §4.7.11 (Visibility of a path-bootstrapped layer: Start
		// write) — under warn and require a file that admits fewer callers
		// applies here, before the startup ingest stores anything, and one
		// that admits more waits for a cycle that passes the layer step.
		// Spec: §8.4 — a start that registers the layer over a row the store
		// does not hold live resets the layer's vectors after its write.
		startSt := startRegistrationStore{Store: st, reset: collocatedVec.LayerReset}
		_, rowCreated, err := startVisibilityDerived(ctx, startSt, cfg, derive, dir, vis, trust.audit)
		if err != nil {
			return nil, err
		}
		// Spec: §7.3.1 (Removed artifacts) — the startup ingest claims the
		// layer as every cycle does, so it and a cycle of the same layer on
		// another replica supersede each other by claim order.
		claim, previous, claimed, err := ingest.ClaimLayer(ctx, st, tenantID, l.ID)
		wrote := false
		if err != nil {
			return nil, err
		}
		res, err := ingest.Ingest(ctx, st, ingest.Request{
			TenantID:    tenantID,
			LayerID:     l.ID,
			IngestClaim: claim,
			// Spec: §4.7.11 (Startup ingest) — the startup ingest is a cycle
			// like any other and runs against the kept attestation record.
			Attestation: trust.att.Cycle(claimed, claim).AtStart(rowCreated, trust.audit),
			// Spec: §7.3.1 (Removed artifacts) — a failure after the first
			// write keeps the claim, so a displaced cycle cannot undo it.
			OnFirstWrite: func() { wrote = true },
			Files:        source.ConfinedFS(l.Path),
			// §13.10/§13.2.2 public-mode sensitivity ceiling: reject medium and
			// high artifacts at ingest with ingest.public_mode_rejects_sensitive.
			// Empty (non-public deployments) imposes no floor.
			RejectAtOrAbove: rejectAtOrAbove,
			// §13.10 sandbox-profile ingest gate (off unless enforced).
			EnforceSandboxProfile:      enforceSandbox,
			EnforceableSandboxProfiles: hostSandboxes,
			// §4.4: validate prose URL references with an HTTP HEAD by
			// default; PODIUM_INGEST_OFFLINE=true skips the network probe.
			// §4.5.5: warn on DOMAIN.md discovery: blocks when per-domain
			// overrides are disabled tenant-wide.
			Linter: ingestLinter(allowPerDomain),
			// §7.2 data plane: upload bundled resources to the configured
			// object store at ingest so load_artifact can serve them.
			ResourcePut: resourcePut,
			// §13.10/§4.7.9 ingest signing: nil leaves manifests unsigned.
			Signer: signer,
			// §4.7.2: an external vector backend commits a vector_pending row
			// in the same transaction; the drain worker embeds it later.
			UseVectorOutbox: useVectorOutbox,
			// §4.7 collocated backend (pgvector, sqlite-vec): embed and store
			// each artifact and domain vector in the same ingest transaction so
			// the catalogue is semantically searchable at boot, not BM25-only
			// until a reembed. Nil for the outbox / self-embed / no-vector cases.
			Embedder:           collocatedVec.Embedder,
			VectorPut:          collocatedVec.VectorPut,
			DomainVectorPut:    collocatedVec.DomainVectorPut,
			DomainVectorDelete: collocatedVec.DomainVectorDelete,
			// §7.3.1: no SemanticOverlap. The startup ingest computes no
			// overlap, so readiness never waits on it; the startup pass
			// computes these artifacts once every bootstrap layer is in.
		})
		if err != nil && !wrote {
			ingest.ReleaseClaim(ctx, st, tenantID, l.ID, claim, previous)
		}
		// Spec: §4.7.11 (Startup ingest) — an attestation refusal does not
		// abort the start: the layer is listed and serves what it stores.
		if err != nil && !startupRefusal(l.ID, err) {
			return nil, fmt.Errorf("ingest layer %s from %s: %w", l.ID, l.Path, err)
		}
		// The layer carries the visibility its row holds after the startup
		// ingest, which a cycle can have narrowed or, once signed, widened.
		stored, rerr := st.GetLayerConfig(ctx, tenantID, l.ID)
		if rerr != nil {
			return nil, fmt.Errorf("read layer config %s: %w", l.ID, rerr)
		}
		layers = append(layers, layer.Layer{
			ID:         l.ID,
			Precedence: order,
			Visibility: core.VisibilityOf(stored),
		})
		if err != nil {
			continue
		}
		if err := recordStartupIngest(ctx, st, tenantID, l.ID, claim); err != nil {
			return nil, err
		}
		log.Printf("ingested layer %s from %s (accepted=%d, idempotent=%d, rejected=%d, advisories=%d, removed=%d)",
			l.ID, l.Path, res.Accepted, res.Idempotent, len(res.Rejected), len(res.Advisories), len(res.Removed))
	}
	return layers, nil
}

// recordStartupIngest records the completion of a layer's startup ingest,
// which held claim: it stamps last_ingested_at for staleness monitoring, with
// no reference because a local source has none. A later cycle that claimed
// the layer in the meantime records its own, so a superseded record is no
// error.
//
// Spec: §7.3.1 (The layer object, Removed artifacts), §4.7.11 (Startup ingest)
func recordStartupIngest(ctx context.Context, st store.Store, tenantID, layerID, claim string) error {
	done := time.Now().UTC()
	if err := st.RecordLayerIngest(ctx, tenantID, layerID, claim, "", &done); err != nil && !errors.Is(err, store.ErrIngestSuperseded) {
		return fmt.Errorf("record the ingest of layer %s: %w", layerID, err)
	}
	return nil
}

// publicSensitivityFloor returns the §13.10/§13.2.2 ingest sensitivity floor
// for the deployment. Public mode rejects medium and high artifacts at ingest;
// every other deployment imposes no floor (empty).
func publicSensitivityFloor(c *Config) manifest.Sensitivity {
	if c.publicMode {
		return manifest.SensitivityMedium
	}
	return ""
}

// defaultBootstrapVisibility returns the visibility stamped on a layer that
// carries no explicit visibility input (a §13.10 PODIUM_LAYER_PATH bootstrap
// layer, or a declarative layer whose `visibility:` block is empty).
//
// spec: §4.6 / §13.10 / §13.12. Public mode bypasses the
// visibility model entirely, so its bootstrap layers are public. Otherwise the
// bootstrap layer carries the resolved PODIUM_DEFAULT_LAYER_VISIBILITY: §13.12
// documents that env var as the fallback "applied when a layer is registered
// without an explicit setting", and a bootstrap layer is exactly that. The
// fallback default is itself deployment-aware (LoadConfig resolves an unset
// value to "public" for a no-identity standalone per §13.10 and "private" once
// an identity provider gates access), so a zero-config standalone still yields
// public bootstrap layers, while an operator who sets
// PODIUM_DEFAULT_LAYER_VISIBILITY=private|organization for a multi-user
// standalone gets the restricted visibility they asked for instead of an
// unconditional public layer.
func defaultBootstrapVisibility(cfg *Config) layer.Visibility {
	if cfg.publicMode {
		return layer.Visibility{Public: true}
	}
	if cfg.defaultLayerVisibility == "" {
		// A directly-constructed Config (e.g. a unit test) may skip
		// LoadConfig's resolution; mirror it so a no-identity standalone
		// still defaults to public and an identity-gated deployment to
		// private.
		if !cfg.hasIdentityProvider() {
			return layer.Visibility{Public: true}
		}
		return layer.Visibility{}
	}
	return visibilityFromDefault(cfg.defaultLayerVisibility)
}

// visibilityFromDefault maps a PODIUM_DEFAULT_LAYER_VISIBILITY value to a
// layer.Visibility. "private"/unset/unknown leaves no visibility filters set,
// so only an explicit grant (added later via the layer-management API) can
// surface the layer. spec: §4.6.
func visibilityFromDefault(v string) layer.Visibility {
	switch v {
	case "public":
		return layer.Visibility{Public: true}
	case "organization":
		return layer.Visibility{Organization: true}
	default:
		return layer.Visibility{}
	}
}

// checkVisibilityEntries applies the §4.6 entry rule to a declared
// visibility block, from registry.yaml or from a .layer-config, so a
// declaration holding an empty entry or one with a control character refuses
// startup rather than being stored. An unset ${ENV_VAR} interpolated into an
// entry yields an empty one and is refused on the same terms.
//
// Spec: §4.6
func checkVisibilityEntries(v layer.Visibility) error {
	if err := layer.CheckEntries("groups", v.Groups); err != nil {
		return err
	}
	return layer.CheckEntries("users", v.Users)
}

// visibilityIsEmpty reports whether a visibility block declares no filters.
func visibilityIsEmpty(v layer.Visibility) bool {
	return !v.Public && !v.Organization && len(v.Groups) == 0 && len(v.Users) == 0
}

// bootstrapDeclaredLayers seeds a store.LayerConfig per entry in the §4.6
// declarative `layers:` list and returns the in-memory []layer.Layer the core
// registry uses for visibility filtering. Local sources are ingested at
// startup so their artifacts are immediately searchable. Git sources are
// seeded as config rows only: a git clone is unbounded network I/O that must
// not block startup, so the §7.3.1 reingest/webhook path pulls them on demand
// (spec §13.10: "Additional local and git layers can be registered ... after
// startup"). Orders are assigned 1..N in list order (lowest precedence first,
// "in the order they appear in the registry config", §4.6).
//
// Ingest runs against context.Background: a bootstrap failure aborts startup
// before any HTTP listener binds.
func bootstrapDeclaredLayers(st store.Store, tenantID string, cfg *Config, resourcePut ingest.ResourcePutFunc, signer ingest.SignerFunc, useVectorOutbox bool, collocatedVec collocatedVectorIngest) ([]layer.Layer, error) {
	if len(cfg.declaredLayers) == 0 {
		return []layer.Layer{}, nil
	}
	ctx := context.Background()
	layers := make([]layer.Layer, 0, len(cfg.declaredLayers))
	for i, entry := range cfg.declaredLayers {
		// Spec: §7.3.1 (Declared layers) — declared orders are on the scale
		// a reorder writes, so a reorder that names no declared layer
		// changes no declared order value; it can tie one, which the next
		// start does not undo.
		order := (i + 1) * store.LayerOrderStep
		lc, vis, err := layerConfigFromEntry(tenantID, entry, order, cfg)
		if err != nil {
			return nil, err
		}
		if err := registerAndReset(ctx, st, collocatedVec.LayerReset, lc); err != nil {
			return nil, fmt.Errorf("persist layer config %s: %w", lc.ID, err)
		}
		switch lc.SourceType {
		case "local":
			// Spec: §7.3.1 (Removed artifacts) — the startup ingest claims the
			// layer as every cycle does, so a cycle of the same layer on
			// another replica and this ingest supersede each other by claim
			// order rather than both removing.
			claim, previous, claimed, err := ingest.ClaimLayer(ctx, st, tenantID, lc.ID)
			wrote := false
			if err != nil {
				return nil, err
			}
			res, err := ingest.Ingest(ctx, st, ingest.Request{
				TenantID:    tenantID,
				LayerID:     lc.ID,
				IngestClaim: claim,
				// Spec: §4.7.11 (Startup ingest) — a cycle like any other, run
				// against the kept attestation record.
				Attestation: cfg.ingestAttest.Cycle(claimed, claim),
				// Spec: §7.3.1 (Removed artifacts) — a failure after the first
				// write keeps the claim, so a displaced cycle cannot undo it.
				OnFirstWrite: func() { wrote = true },
				Files:        source.ConfinedFS(lc.LocalPath),
				// §13.10/§13.2.2 public-mode sensitivity ceiling.
				RejectAtOrAbove: publicSensitivityFloor(cfg),
				// §13.10 sandbox-profile ingest gate (off unless enforced).
				EnforceSandboxProfile:      cfg.enforceSandboxProfile,
				EnforceableSandboxProfiles: cfg.hostSandboxes,
				Linter:                     ingestLinter(cfg.allowPerDomain()),
				// §7.2 data plane: persist bundled resources at ingest.
				ResourcePut: resourcePut,
				// §13.10/§4.7.9 ingest signing: nil leaves manifests unsigned.
				Signer: signer,
				// §4.7.2 external-backend outbox enqueue at ingest.
				UseVectorOutbox: useVectorOutbox,
				// §4.7 collocated backend: embed and store each artifact and
				// domain vector in the same ingest transaction. Nil for the
				// outbox / self-embed / no-vector cases.
				Embedder:           collocatedVec.Embedder,
				VectorPut:          collocatedVec.VectorPut,
				DomainVectorPut:    collocatedVec.DomainVectorPut,
				DomainVectorDelete: collocatedVec.DomainVectorDelete,
				// §7.3.1: no SemanticOverlap. The startup ingest computes no
				// overlap; the startup pass computes these artifacts.
			})
			if err != nil && !wrote {
				ingest.ReleaseClaim(ctx, st, tenantID, lc.ID, claim, previous)
			}
			// Spec: §4.7.11 (Startup ingest) — an attestation refusal does not
			// abort the start; every other failure does.
			if err != nil && !startupRefusal(lc.ID, err) {
				return nil, fmt.Errorf("ingest declared layer %s from %s: %w", lc.ID, lc.LocalPath, err)
			}
			if err == nil {
				if err := recordStartupIngest(ctx, st, tenantID, lc.ID, claim); err != nil {
					return nil, err
				}
				log.Printf("ingested declared layer %s from %s (accepted=%d, idempotent=%d, rejected=%d, advisories=%d, removed=%d)",
					lc.ID, lc.LocalPath, res.Accepted, res.Idempotent, len(res.Rejected), len(res.Advisories), len(res.Removed))
			}
		case "git":
			// Spec: §7.3.1 (Declared repository credentials). A declared repo
			// may carry a URL credential, the seed joins declared keys into
			// it, and a log line carries no secret value.
			if declaredURLCredential(entry.Source.Git) {
				log.Printf("declared git layer %s carries URL userinfo in source.git.repo; declare its credential in source.git.username and source.git.token",
					lc.ID)
			}
			log.Printf("seeded declared git layer %s (repo=%s ref=%s); awaiting reingest/webhook to ingest",
				lc.ID, source.RedactRepo(lc.Repo), lc.Ref)
		}
		layers = append(layers, layer.Layer{
			ID:         lc.ID,
			Precedence: order,
			Visibility: vis,
		})
	}
	return layers, nil
}

// layerConfigFromEntry validates one §4.6 declared layer entry and builds the
// store.LayerConfig plus the resolved visibility. An empty `visibility:` block
// falls back to the deployment default (§4.6). Exactly one source
// (git or local) must be set.
// validForcePushPolicyYAML reports whether a registry.yaml
// source.git.force_push_policy value is one of the §7.3.1 accepted forms.
func validForcePushPolicyYAML(p string) bool {
	switch p {
	case "", "tolerant", "strict":
		return true
	default:
		return false
	}
}

func layerConfigFromEntry(tenantID string, entry yamlLayerEntry, order int, cfg *Config) (store.LayerConfig, layer.Visibility, error) {
	if entry.ID == "" {
		return store.LayerConfig{}, layer.Visibility{}, fmt.Errorf("declared layer at position %d is missing id", order/store.LayerOrderStep)
	}
	hasGit := entry.Source.Git != nil
	hasLocal := entry.Source.Local != nil
	if hasGit == hasLocal {
		return store.LayerConfig{}, layer.Visibility{}, fmt.Errorf("declared layer %s must set exactly one source (git or local)", entry.ID)
	}
	vis := layer.Visibility{
		Public:       entry.Visibility.Public,
		Organization: entry.Visibility.Organization,
		Groups:       entry.Visibility.Groups,
		Users:        entry.Visibility.Users,
	}
	if err := checkVisibilityEntries(vis); err != nil {
		return store.LayerConfig{}, layer.Visibility{}, fmt.Errorf("config.invalid: declared layer %s: visibility.%w", entry.ID, err)
	}
	if visibilityIsEmpty(vis) {
		vis = defaultBootstrapVisibility(cfg)
	}
	lc := store.LayerConfig{
		TenantID:     tenantID,
		ID:           entry.ID,
		Order:        order,
		Public:       vis.Public,
		Organization: vis.Organization,
		Groups:       vis.Groups,
		Users:        vis.Users,
		CreatedAt:    time.Now().UTC(),
		// Spec: §7.3.1 (Declared layers) — the row records that a start
		// wrote it from the declaration.
		Declared: true,
	}
	switch {
	case hasGit:
		if entry.Source.Git.Repo == "" {
			return store.LayerConfig{}, layer.Visibility{}, fmt.Errorf("declared git layer %s is missing source.git.repo", entry.ID)
		}
		if !validForcePushPolicyYAML(entry.Source.Git.ForcePushPolicy) {
			return store.LayerConfig{}, layer.Visibility{}, fmt.Errorf(
				"declared git layer %s has invalid force_push_policy %q (want tolerant or strict)",
				entry.ID, entry.Source.Git.ForcePushPolicy)
		}
		repo, err := declaredGitRepo(entry.ID, entry.Source.Git)
		if err != nil {
			return store.LayerConfig{}, layer.Visibility{}, err
		}
		lc.SourceType = "git"
		lc.Repo = repo
		lc.Ref = entry.Source.Git.Ref
		lc.Root = entry.Source.Git.Root
		if prov := entry.Source.Git.GitProvider; prov != "" {
			if _, ok := gitwebhook.Default.Get(prov); !ok {
				return store.LayerConfig{}, layer.Visibility{}, fmt.Errorf(
					"declared git layer %s has unknown git_provider %q (registered: %s)",
					entry.ID, prov, strings.Join(gitwebhook.Default.IDs(), ", "))
			}
		}
		lc.ForcePushPolicy = entry.Source.Git.ForcePushPolicy
		// spec: §7.3.1 — the declared value is authoritative for a
		// declared layer: the reconcile re-seeds it on every start.
		lc.GitProvider = entry.Source.Git.GitProvider
	case hasLocal:
		if entry.Source.Local.Path == "" {
			return store.LayerConfig{}, layer.Visibility{}, fmt.Errorf("declared local layer %s is missing source.local.path", entry.ID)
		}
		lc.SourceType = "local"
		lc.LocalPath = entry.Source.Local.Path
	}
	// Spec: §7.3.1 (Layer trust policy) — the declaration is authoritative
	// for the trust policy, which the start re-seeds with the rest of the
	// entry. validate already refused a policy that breaks a rule.
	sourceType, repo := declaredRepo(entry)
	trust, err := declaredTrustPolicy(entry, sourceType, repo, cfg.trustInstanceKnown)
	if err != nil {
		return store.LayerConfig{}, layer.Visibility{}, err
	}
	lc = lc.WithTrustPolicy(store.PolicyOf(trust))
	return lc, vis, nil
}

// declaresCredentialKeys reports whether a declared git source sets one of
// the §7.3.1 credential keys: a non-empty username, or a token key that is
// present, a null value included.
//
// Spec: §7.3.1 (Declared repository credentials)
func declaresCredentialKeys(g *yamlGitSource) bool {
	return g.Username != "" || g.Token.Kind != 0
}

// declaredURLCredential reports whether a declared git source that sets
// neither credential key carries a credential in the userinfo of an http or
// https source.git.repo, an empty userinfo included. Such a declaration is
// seeded as declared, and each start logs a line steering its credential to
// the keys.
//
// Spec: §7.3.1 (Declared repository credentials)
func declaredURLCredential(g *yamlGitSource) bool {
	return !declaresCredentialKeys(g) && repourl.TakesCredential(g.Repo) && repourl.CarriesURLCredential(g.Repo)
}

// declaredGitRepo returns the repo a declared git layer is seeded with. A
// declaration that sets neither credential key is seeded with its
// source.git.repo byte for byte, whatever it holds, because 0.6.0
// configurations carry the credential in its userinfo. A declaration that
// sets a key is seeded with the credential joined into the repo, and the
// store's write rule splits it into its own column. Each refusal names the
// layer and the key and carries no part of the repo or the credential.
//
// Spec: §7.3.1 (Declared repository credentials)
func declaredGitRepo(id string, g *yamlGitSource) (string, error) {
	if !declaresCredentialKeys(g) {
		return g.Repo, nil
	}
	if !repourl.TakesCredential(g.Repo) {
		return "", errDeclaredCredentialRemote(id)
	}
	if repourl.CarriesURLCredential(g.Repo) {
		return "", fmt.Errorf("declared git layer %s sets source.git.username or source.git.token and carries URL userinfo in source.git.repo; remove the userinfo from source.git.repo", id)
	}
	token, err := declaredToken(id, g)
	if err != nil {
		return "", err
	}
	joined, err := repourl.WithCredential(g.Repo, g.Username, token)
	switch {
	case errors.Is(err, repourl.ErrCredentialUsername):
		return "", fmt.Errorf("declared git layer %s has an invalid source.git.username", id)
	case errors.Is(err, repourl.ErrCredentialToken):
		return "", fmt.Errorf("declared git layer %s has an invalid source.git.token", id)
	case err != nil:
		// ErrCredentialRemote cannot occur here: the two checks above
		// admitted only an http or https repo without userinfo. It maps to
		// the takes-no-credential refusal so a failure still aborts startup.
		return "", errDeclaredCredentialRemote(id)
	}
	return joined, nil
}

// errDeclaredCredentialRemote is the startup refusal for a declaration that
// sets a credential key on a source.git.repo the credential members do not
// apply to.
func errDeclaredCredentialRemote(id string) error {
	return fmt.Errorf("declared git layer %s sets source.git.username or source.git.token on a source.git.repo that takes no credential", id)
}

// declaredToken returns the value of a declared source.git.token. It refuses
// a token key that is not a scalar, a token that is empty or null, which is
// what an unset ${ENV_VAR} yields, and a username declared without a token.
//
// Spec: §7.3.1 (Declared repository credentials)
func declaredToken(id string, g *yamlGitSource) (string, error) {
	tok := &g.Token
	switch {
	case tok.Kind == 0:
		return "", fmt.Errorf("declared git layer %s sets source.git.username without source.git.token", id)
	case tok.Kind != yaml.ScalarNode:
		return "", fmt.Errorf("declared git layer %s has a source.git.token that is not a string", id)
	case tok.Value == "" || tok.ShortTag() == "!!null":
		return "", fmt.Errorf("declared git layer %s has an empty source.git.token", id)
	}
	return tok.Value, nil
}

// Run loads configuration, opens the configured backends, mounts every
// endpoint, and serves until a SIGINT or SIGTERM triggers a graceful shutdown.
// It installs the signal handler, then delegates to run with the resulting
// lifecycle context. It returns nil after a clean drain, or the underlying error
// if the listener never binds or the drain times out.
func Run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return run(ctx, stop)
}

// loadBootConfig resolves and validates the configuration a registry start
// reads. run and sign-stored-rows both call it, so the one-shot command opens
// the store, object storage, and signing key the serving process would.
func loadBootConfig() (*Config, error) {
	return loadConfigWith(nil)
}

// loadConfigWith is loadBootConfig with adjust applied to the resolved
// configuration before it is validated, so a one-shot command that does not
// use a backend can drop it before its required settings are checked.
func loadConfigWith(adjust func(*Config)) (*Config, error) {
	// §13.10: an explicitly named --config / PODIUM_CONFIG_FILE that
	// does not exist is a hard error — the operator named a config, so a missing
	// one is not a cue to invent standalone defaults.
	if cf := envValue("PODIUM_CONFIG_FILE"); cf != "" {
		if _, err := os.Stat(cf); err != nil {
			if os.IsNotExist(err) {
				return nil, fmt.Errorf("config file %q does not exist", cf)
			}
			return nil, fmt.Errorf("config file %q: %w", cf, err)
		}
	}
	cfg := LoadConfig()
	if adjust != nil {
		adjust(cfg)
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	installOutboundPolicy(cfg)
	return cfg, nil
}

// installOutboundPolicy installs the process's outbound policy (§13.12) from
// the validated settings, before the start builds any client. A TLS
// session the profile refuses takes its surface's own failure path, so the
// registry logs each refusal with its surface, host, and check. Under cnsa2
// go-git fetches http and https remotes with the git-transport client.
//
// Spec: §13.12 (TLS under cnsa2, Evaluation)
func installOutboundPolicy(cfg *Config) {
	p := outbound.New(cfg.cryptoProfile, outbound.WithRefusalLog(log.Printf))
	outbound.SetDefault(p)
	if p.TLSConfig(cryptoprofile.GitTransport) != nil {
		source.InstallHTTPClient(p.Client(cryptoprofile.GitTransport))
	}
}

// run is Run's body with the lifecycle context injected. ctx is cancelled on a
// signal; stop restores the default signal handler so a second signal aborts a
// stuck drain. A test drives a full boot and graceful shutdown by calling run
// directly with a cancellable context.
func run(ctx context.Context, stop func()) error {
	cfg, err := loadBootConfig()
	if err != nil {
		return err
	}
	// Spec: §13.12 (Values the registry refuses) — every refusal the
	// configuration alone decides is made here, before the listener binds,
	// the standalone default files are written, the store opens, or a
	// signing key is loaded or generated, so a refused start writes nothing.
	pre, err := preflightStart(cfg)
	if err != nil {
		return err
	}
	// §13.12 PODIUM_SHUTDOWN_DRAIN_DELAY: from here on the registry runs under
	// the drainer's lifecycle context. A signal before the registry serves
	// cancels it at once; a signal once it serves holds it for the drain
	// delay, so the background work and the HTTP server stop only when the
	// delay ends.
	drain := &drainer{delay: cfg.drainDelay.delay}
	ctx, cancelLife := drain.lifecycle(ctx, stop)
	defer cancelLife()

	// The listener is opened here, before anything reads the bind address,
	// because a configured port of 0 resolves to an ephemeral one and every
	// consumer downstream is built from the address the process actually holds:
	// the §7.2 object-store URLs, the §7.3.2 webhook targets, and the
	// bootstrapped sync.yaml registry URL.
	//
	// A failure is carried rather than returned, and reported at the serve call
	// below. The listener used to be opened inside http.Server.ListenAndServe
	// at the end of this function, so every startup refusal this function
	// performs was reported before a bind was attempted. Returning here instead
	// would put a bind failure ahead of the refusals that need the store, and
	// an operator whose start is refused would read "address already in use"
	// rather than the §6.10 code naming what is wrong. The one
	// exception is a start unmigratedStoreGoverned covers with no §13.4
	// completion record: refuseUnrecordedIngest returns the bind failure
	// before the bootstrap ingest and ahead of the later startup refusals,
	// because ingesting without the record would leave rows that refuse every
	// later start.
	configuredBind := cfg.bind
	if bootListenHook != nil {
		if err := bootListenHook(configuredBind); err != nil {
			return err
		}
	}
	ln, bindErr := net.Listen("tcp", configuredBind)
	if bindErr == nil {
		defer func() { _ = ln.Close() }()
		cfg.bind = ln.Addr().String()
		if cfg.publicURLFromBind {
			cfg.publicURL = "http://" + cfg.bind
		}
	}

	// §13.10 / §14.3 / §14.10: apply the zero-flag standalone policy — emit
	// the first-run notice and write the client and server default files so
	// consumers resolve the registry from ~/.podium/sync.yaml without an extra
	// env var. Existing files are preserved. preflightStart has already
	// refused a zero-flag start under --strict.
	standaloneStartup(cfg)

	// §4.7.11: build the Sigstore instances before any ingest, with no
	// network call and no write. Ingest verification starts the public-good
	// refresh when a cycle first verifies on that instance, and the refresh
	// stops when the run returns.
	if err := cfg.loadAttestationRoots(); err != nil {
		return err
	}
	var stopRefresh func()
	cfg.ingestAttest, stopRefresh = cfg.ingestAttestation(ctx)
	defer stopRefresh()

	st, err := openStore(cfg)
	if err != nil {
		return OpenStoreError(storeLabel(cfg), "open store", err)
	}
	// Spec: §8.6 (Audit schema version) — the start decides its audit
	// version after the open and before it writes anything.
	auditVersion, err := auditSchemaAtOpen(ctx, st, cfg)
	if err != nil {
		return err
	}
	// Spec: §4.7.11 (Tenant trust floor) — every cycle, re-evaluation, and
	// served-outcome decision reads the floor of the layer's tenant.
	cfg.ingestAttest.Floors = cfg.trustFloors(st)
	// A graceful shutdown returns from run, so release the store's connection
	// pool (and its background opener goroutine) rather than leaking it. The
	// in-memory store is not an io.Closer and needs no release.
	if closer, ok := st.(io.Closer); ok {
		defer func() { _ = closer.Close() }()
	}

	// §4.7: open the vector backend and embedder before the key migrations,
	// whose vector-keys-1 parts change a collocated backend's rows, and before
	// the bootstrap ingest, so a collocated backend (pgvector, sqlite-vec)
	// computes and writes each artifact's embedding in the same ingest that
	// commits its manifest, rather than leaving the catalogue BM25-only until
	// an explicit reembed. The provider handles are reused for the registry
	// search wiring and the §4.7.2 outbox drain worker below. An open failure
	// degrades to BM25 with a warning and leaves the closures nil so ingest
	// writes no vector inline.
	var vecProvider vector.Provider
	var embedProvider embedding.Provider
	// vectorOpenFailed records a configured vector backend that did not open;
	// the §8.4 layer purge defers rather than leave that backend's vectors.
	vectorOpenFailed := false
	v, e, vecErr := openVectorAndEmbedder(cfg)
	if vecErr != nil {
		log.Printf("warning: vector search disabled: %v", vecErr)
		vectorOpenFailed = true
	} else {
		vecProvider, embedProvider = v, e
	}
	// A graceful shutdown returns from run, so release a DB-backed vector backend
	// (sqlite-vec, pgvector) and its connection-pool goroutine. The memory and
	// managed backends close to a no-op.
	if closer, ok := vecProvider.(io.Closer); ok {
		defer func() { _ = closer.Close() }()
	}

	// §13.4 Key migrations: refuse a store from a newer release, and run the
	// parts a start may run, before anything else reads or writes the store,
	// so a refused start writes nothing.
	target, closeTarget := vectorKeyTarget(cfg, vecProvider)
	err = keyMigrationsAtStart(ctx, st, cfg, target, bindErr, configuredBind)
	closeTarget()
	if err != nil {
		return err
	}

	// §13.10 Identity provider removed between starts: refuse a start without
	// a request-time verifier over a store that recorded verified identity
	// before the bootstrap below writes anything. A verified replica still
	// serving this store reads the layer rows the bootstrap writes, so a start
	// refused after writing them would already have widened that replica's
	// visibility. The record itself is written once the verifier is installed.
	identityCheck, err := refuseIdentityProviderRemoval(ctx, st, cfg)
	if err != nil {
		return err
	}

	// Standalone bootstrap: ensure the bootstrapped org exists so initial
	// requests don't fail on missing-tenant lookups (§13.10 auto-bootstrap).
	// spec: §4.7.1 — the org ID is a UUID while "default" stays the
	// human-readable name; the deterministic UUID keeps the ID stable across
	// restarts so persisted tenant-scoped rows are not orphaned. Everything
	// below threads this tenantID as the org. CreateTenant is idempotent, so
	// a store fault is tolerated (the ID is still returned).
	tenantID, _ := bootstrapDefaultTenant(context.Background(), st, cfg.exposeScopePreview)

	// §13.1.1 evaluation-stack bootstrap: seed the configured admin users for
	// the default tenant, establishing the first admin grant for whichever
	// identity provider an operator later configures.
	// PODIUM_BOOTSTRAP_ADMINS carries the user IDs; the chicken-and-egg of
	// "the first admin can only be granted by an existing admin" is broken
	// here at boot rather than over the admin API. On a deployment that
	// selects no identity provider, and therefore authenticates no caller,
	// the grant is a forward-compatibility seed: no caller can present that
	// identity until a provider is configured.
	if n, err := seedBootstrapAdmins(context.Background(), st, tenantID, cfg.bootstrapAdmins); err != nil {
		log.Printf("warning: bootstrap admin seeding failed: %v", err)
	} else if n > 0 {
		log.Printf("bootstrap: seeded %d admin grant(s) for tenant %q", n, tenantID)
	}

	// §4.7.1 Operator role: seed the instance operators named by
	// PODIUM_OPERATOR_ADMINS so the first operator can provision tenants over
	// the /v1/admin/tenants API on a fresh multi-tenant registry. The operator
	// grant is cross-org and distinct from the per-tenant admin grant above.
	if n, err := seedOperatorAdmins(context.Background(), st, cfg.operatorAdmins); err != nil {
		log.Printf("warning: operator seeding failed: %v", err)
	} else if n > 0 {
		log.Printf("bootstrap: seeded %d operator grant(s)", n)
	}

	// §7.2 data plane: open the object store before any ingest so bundled
	// resources upload to it keyed by content hash as artifacts ingest.
	// A nil store (disabled, or open failure) leaves resources inline on
	// the manifest record.
	objStore := openObjectStoreOrNil(cfg)
	var resourcePut ingest.ResourcePutFunc
	if objStore != nil {
		resourcePut = objStore.Put
	}

	// §13.4: refuse a start that would generate a signing key while the
	// content-hash rewrite below has not completed and a stored row carries a
	// §4.7.9 signature. It runs ahead of the loader whatever the bind outcome,
	// so a refused start writes no key and the next start with the same
	// configuration is refused the same way.
	if err := refuseGeneratedSigningKey(ctx, st, cfg.signMode); err != nil {
		return err
	}

	// §13.4: outside the SQLite store in the key file's directory, refuse a
	// start over a store that holds a manifest row and no record that the
	// content-hash rewrite completed; sign-stored-rows runs that rewrite
	// behind a reviewed dry run. It runs whatever the bind outcome and before
	// the loader, so a refused start writes no key file, no manifest row, and
	// no completion record.
	if err := refuseUnmigratedStore(ctx, st, cfg); err != nil {
		return err
	}

	// §13.10 / §4.7.9 ingest signing: signing is on by default, so every
	// accepted manifest's content hash is signed with the registry-managed
	// key. --sign none (PODIUM_SIGN=none) turns it off, and the bootstrap and
	// reingest paths then leave the signature envelope empty.
	// The loader's error names the key file and carries the §6.10 code, so it
	// is returned unwrapped and reaches stderr as written. The provider is
	// built only when signing is on, because the zero key in an interface is
	// never nil and would read as a signer to every consumer below.
	signKey, signingOn, err := registrySignerFor(cfg.signMode)
	if err != nil {
		return err
	}
	var signProvider, deliveryProvider sign.Provider
	var ingestSigner ingest.SignerFunc
	if signingOn {
		signProvider = signKey
		// Spec: §4.7.9 — one key, one provider per purpose: the delivery
		// provider differs only in the ML-DSA-87 context it applies.
		deliveryKey := signKey
		deliveryKey.Context = sign.ContextDelivery
		deliveryProvider = deliveryKey
		ingestSigner = signKey.SignStored
		log.Printf("ingest signing: registry-managed key")
	}

	// §13.8 Prometheus instrumentation: build the metric set once and thread it
	// through the request, cache, visibility, ingest, and audit seams. Nil when
	// disabled (PODIUM_METRICS=false), in which case every recording site
	// no-ops and /metrics is not mounted. It is built before the audit stream
	// opens, because the stream's observer must see every count from the
	// §13.4 rewrite's first artifact.signed record.
	var mreg *metrics.Registry
	if metricsEnabled() {
		mreg = metrics.New()
	}

	// §8.3 audit stream and §8.2 query-text scrubber. Both read only cfg, and
	// they are resolved here rather than at the mount below because the §13.4
	// rewrite emits one artifact.signed event per row it re-signs.
	//
	// The stream chains every event once and writes it to each destination
	// PODIUM_AUDIT_LOG_PATH lists. auditSink is the same stream as the
	// audit.Sink every emitter takes. stream.File() is its file destination,
	// nil when the list names none; the §8.6 anchor/verify, §8.4 retention,
	// and §8.5 erasure paths rewrite that file and run only against it. A
	// nil scrubber means an operator disabled scrubbing.
	//
	// §13.12: every unusable audit configuration refuses the start here,
	// whatever the anchoring setting and whatever the bind outcome, before
	// the anchor key is read, the §13.4 rewrite, and the bootstrap ingest, so
	// a refused start changes no stored row and no registry runs with no
	// audit stream.
	stream, err := openAuditStream(cfg, auditObserver(mreg), auditVersion)
	if err != nil {
		return auditSinkUnavailable(err)
	}
	// Spec: §8.6 (Audit schema version) — a start whose stream writes v2,
	// whether its store, the setting, or its file destination set it,
	// records the marker where it records its floor.
	auditMarker := auditMarkerWanted(stream)
	logAuditSchema("registry start", stream)
	// The flush runs after serveUntilShutdown returns, which is after the
	// HTTP drain, so the records drained requests chain are delivered.
	defer stream.Shutdown()
	auditSink := audit.AsSink(stream)
	// §4.7.8 audit-volume quota: every audit event a request emits counts
	// against the request's tenant. The meter buffers the events, and
	// startAuditVolume below adds them to the daily counts the metadata
	// store shares across replicas, which the §7.3.1 reingest gate reads. It
	// is installed whatever the deployment default is, because a tenant
	// record can carry its own cap. countedSink is the stream for the
	// request paths outside the core emitter, which counts on its own.
	auditMeter := server.NewAuditVolumeMeter(clock.Real{})
	countedSink := countAuditVolume(auditSink, auditMeter)
	// §8.6, §13.12: with anchoring on, an anchor key that cannot be read,
	// parsed, or generated, and an anchor key the registry key file also
	// carries each refuse the start here, before the §13.4 rewrite and the
	// bootstrap ingest.
	anchorKey, anchoringOn, err := loadAnchorSigner(cfg, stream, signKey, signingOn)
	if err != nil {
		return err
	}
	scrubber := pre.scrubber

	// §13.4: rewrite every stored §4.7.6 content hash from the bytes the
	// registry holds, once per store, before the bootstrap ingest and before
	// anything is served. A start whose listener never bound does not run it:
	// rewriting and re-signing the store another process is still serving,
	// only to exit on the bind error, is the one failure the guard prevents.
	if bindErr == nil {
		deps := rehashDeps{
			Store:       st,
			Objects:     objStore,
			ReadTimeout: cfg.migrationObjectReadTimeout,
			Sink:        auditSink,
			Scrubber:    scrubber,
		}
		// Assigned only when signing is on: the zero key in the interface
		// field would never be nil and would send unsigned rows to Sign. The
		// unsigned-row policy matters only with a signer, so a signing-off
		// start never resolves a key path it does not use.
		if signingOn {
			deps.Signer = signKey
			if deps.MintUnsigned, err = mintUnsignedOnFirstRun(cfg, envValue("PODIUM_SIGN_KEY_PATH")); err != nil {
				return err
			}
		}
		// §13.4 (Rollback floors): the rewrite records the floor before its
		// first row or completion record, so a start that its planning
		// refuses, such as the refusal that protects a stored signature,
		// leaves no floor behind.
		deps.BeforeFirstWrite = func(ctx context.Context) error { return recordRollbackFloor(ctx, st, auditMarker) }
		// The boot logs the counts and the hold value through the summary
		// lines and acts on neither; a held row is retried next start only
		// over the co-located store; outside it, refuseUnrecordedIngest fails
		// this start before it ingests, the held row stays in the store, and
		// the next start is refused until sign-stored-rows records
		// completion.
		if _, _, err := rehashStoredHashes(ctx, deps, true); err != nil {
			return err
		}
	}

	// §13.4: on a start refuseUnmigratedStore governs, ingest only once the
	// completion record exists. It closes a listener that did not bind, a
	// row the rewrite held back, and a failed record write, each of which
	// would otherwise store rows that refuse every later start.
	if err := refuseUnrecordedIngest(ctx, st, cfg, bindErr, configuredBind); err != nil {
		return err
	}

	// §13.4 (Rollback floors): every refusal of the start has passed, so the
	// start records its floor before the package digest fill, the repo form
	// rewrite, and the ingest write anything. A start that a refusal ended
	// wrote no floor unless the rewrite above changed the store first, and
	// the replicas of a rolling update it stalled keep starting on the store.
	// The call follows refuseUnrecordedIngest rather than preceding it,
	// because that refusal also ends a start whose listener did not bind and
	// which therefore wrote nothing.
	if err := recordRollbackFloor(ctx, st, auditMarker); err != nil {
		return err
	}

	// §13.4: store the §4.7.6 package digest of every row stored without
	// one, once per store, before the bootstrap ingest and before anything
	// is served. Like the rewrite above, a start whose listener never bound
	// leaves the store to the process that holds it.
	if bindErr == nil {
		if err := fillPackageDigests(ctx, st); err != nil {
			return err
		}
	}

	// §4.7.2: route ingest embedding through the transactional outbox when the
	// configured vector backend is an external managed service and the store
	// supports the outbox. Computed from config (the backend is opened later),
	// so boot ingest and the §7.3.1 reingest runner enqueue vector_pending
	// rows the drain worker reconciles asynchronously.
	useVectorOutbox := isManagedVectorBackend(cfg.vectorBackend)
	if useVectorOutbox {
		if _, ok := st.(store.VectorOutbox); !ok {
			useVectorOutbox = false
		}
	}

	// The store retention sweep and the vector outbox drain write the store
	// and the vector backend in the background. run returns only after they
	// have, and before the deferred closes above run, so no write of theirs
	// outlives run on a closed handle or holds a SQLite write lock that the
	// next process to open the file would meet. writersCtx ends with run, so a
	// start that fails after they start does not wait for a tick. The wait
	// lasts the shutdown deadline at most, so a backend call that ignores its
	// context cannot hold the shutdown.
	writersCtx, stopWriters := context.WithCancel(ctx)
	writers := &backgroundWriters{timeout: cfg.shutdown.deadline()}
	// §13.1.3: the name this process records in the run claims it wins.
	replicaID := cfg.replicaName.resolve()
	if bootWritersHook != nil {
		bootWritersHook(writers)
	}
	defer func() {
		stopWriters()
		writers.wait()
	}()
	// §4.7: ingest-time embedding closures for a collocated backend. The zero
	// value (managed/outbox backend, self-embedding backend, or no vector
	// backend) writes no vector inline; the outbox or self-embed path handles
	// those.
	collocatedVec := buildCollocatedVectorIngest(vecProvider, embedProvider, useVectorOutbox, st)
	// §7.3.1: with PODIUM_LINT_SEMANTIC_OVERLAP on, every reingest path
	// computes and reports semantic overlap after its writes on a collocated
	// backend; a managed backend computes when the outbox writes the vector.
	// The bootstrap ingests below do not run the hook (startup computes no
	// overlap), and the startup pass computes their artifacts.
	collocatedVec.SemanticOverlap = buildSemanticOverlap(st, vecProvider, embedProvider, cfg.semanticOverlap, isManagedVectorBackend(cfg.vectorBackend))
	// §4.7: a cycle that embeds no DOMAIN.md deletes the stale embedding of
	// each DOMAIN.md it stores new, changed, or revived.
	collocatedVec.DomainVectorDelete = buildDomainVectorDelete(vecProvider)
	// §8.4: the purge-deferral reporter the retention sweep and a
	// registration over a layer ID share.
	purgeReport := storeRetention{st: st, vec: vecProvider, vecOpenFailed: vectorOpenFailed, sink: auditSink,
		redact: newOutboxRedactor(cfg.outboxSecrets()...)}
	if mreg != nil {
		purgeReport.onDeferred = mreg.IncLayerPurgeDeferred
	}
	// §8.4: a registration over a layer ID clears its vectors first.
	collocatedVec.LayerReset = registrationVectorReset(purgeReport)

	// §4.6 declarative layers: the registry.yaml `layers:` list seeds an
	// admin-defined layer per entry (lowest precedence first, in config
	// order). Local sources are ingested at boot; git sources are seeded as
	// config rows for the §7.3.1 reingest/webhook path.
	// Spec: §7.3.1 (Declared layers) — once per store, before the seed
	// writes declared orders on the reorder's scale, every stored order moves
	// to that scale, so the stored precedence is unchanged.
	if err := scaleLayerOrders(ctx, st, log.Printf); err != nil {
		return err
	}
	declared, err := bootstrapDeclaredLayers(st, tenantID, cfg, resourcePut, ingestSigner, useVectorOutbox, collocatedVec)
	if err != nil {
		return err
	}
	if err := warnUndeclaredLayers(context.Background(), st, tenantID, cfg, log.Printf); err != nil {
		return err
	}
	// Spec: §4.6 (Stored layers whose ID breaks the rule) — one warning per
	// live layer an earlier release stored under an ID the rule refuses.
	if err := warnInvalidLayerIDs(context.Background(), st, tenantID, log.Printf); err != nil {
		return err
	}
	// PODIUM_LAYER_PATH: when set, ingest a filesystem registry at
	// startup. Mirrors server.NewFromFilesystem for the pieces needed
	// for search and load_artifact, and additionally persists a
	// store.LayerConfig per layer so the §7.3.1 layer-management
	// endpoints (GET /v1/layers, POST /v1/layers/reingest,
	// DELETE /v1/layers) see the bootstrap layers. Each layer takes the
	// visibility declared in its .layer-config (§4.6) when present, and the
	// deployment default (§4.6 / §13.10) otherwise. They append after the
	// declared layers.
	// Spec: §4.7.11 (Tenant trust floor, Trust of bootstrap layers) — the
	// bootstrap layers resolve their mode under the floor of the tenant
	// they are seeded into, and a floor the start cannot read aborts it. A
	// start without --layer-path seeds no bootstrap layer, so no check needs
	// the floor here, and a floor it cannot read is left to the checks that
	// do need it.
	var bootFloor store.TrustFloor
	if cfg.layerPath != "" {
		if bootFloor, err = cfg.ingestAttest.Floors.Floor(ctx, tenantID); err != nil {
			return fmt.Errorf("read the trust floor of tenant %s: %w", tenantID, err)
		}
	}
	pathLayers, err := bootstrapLayerPath(st, tenantID, cfg.layerPath, defaultBootstrapVisibility(cfg), len(declared), cfg.allowPerDomain(), resourcePut, publicSensitivityFloor(cfg), ingestSigner, useVectorOutbox, collocatedVec, cfg.enforceSandboxProfile, cfg.hostSandboxes,
		bootstrapTrust{file: cfg.bootstrapReqs, defaultMode: cfg.layerTrust.mode, floorMode: bootFloor.Mode, att: cfg.ingestAttest, audit: startupAuditEmitter(ctx, auditSink, scrubber, tenantID)})
	if err != nil {
		return err
	}
	// §13.4: rewrite every stored layer row into the form its next write would
	// take, before anything is served. It runs after the declared-layer seed,
	// so a start that seed aborts rewrites no row and the seed's own writes are
	// already in that form. A start whose listener never bound does not run it,
	// on the precedent of the content-hash rewrite above.
	if bindErr == nil {
		if err := migrateLayerRepoForm(ctx, st); err != nil {
			return err
		}
		// Spec: §8.4 — at each start, after the seed and the --layer-path
		// bootstrap, the rows an earlier release left served on an
		// unregistered or absent layer are soft-deleted; each store retention
		// sweep runs the same pass. A failure is retried with backoff for a
		// few minutes before the start serves, then every minute in the
		// background; it does not stop the start, because it can be confined
		// to a tenant schema another process is creating.
		startUnservedPass(writersCtx, st, log.Printf, writers)
	}
	bootLayers := append(declared, pathLayers...)
	// §6.3.1: a multi-tenant registry binds to a no-data tenant; every request
	// resolves its tenant from the caller's organization, and an unrouted request
	// falls back to the bound tenant and sees an empty view. A single-tenant
	// registry binds to the default tenant.
	boundTenant := tenantID
	if cfg.multiTenant {
		boundTenant = multiTenantUnrouted
	}
	// Spec: §13.4 — the registry admits each stored row before it serves the
	// row's content, under the signer the first-start rewrite and ingest use,
	// against the object store ingest wrote bodies into, and within the
	// PODIUM_MIGRATION_OBJECT_READ_TIMEOUT deadline. It is set here, before
	// the listener serves any request.
	registry := core.New(st, boundTenant, bootLayers).WithAdmission(signProvider, objStore, cfg.migrationObjectReadTimeout)
	// Spec: §4.6 (Fallback list) — the store keeps layer rows, so a read
	// that cannot read them falls back per tenant, and the tenant that owns
	// the bootstrap layers starts from its rows as the startup ingests left
	// them.
	if registry, err = registry.WithLayerRows(ctx, tenantID); err != nil {
		return err
	}
	// Spec: §4.7.11 (Served outcome) — serving decides the policy validity
	// of a verified version with the rules ingest applies.
	registry = registry.WithAttestationPolicyCheck(cfg.ingestAttest.PolicyConstraint)
	// §13.12 / §4.5.5: apply the tenant registry.yaml discovery defaults
	// and the allow_per_domain_overrides gate to load_domain rendering.
	registry = registry.WithDiscoveryDefaults(cfg.discoveryDefaults(), cfg.allowPerDomain())
	// §8.7 usage counts: each resolved load and each search hit is buffered
	// in this replica and added to the store on the flush interval.
	usageCounter := core.NewUsageCounter(clock.Real{}).WithMaxClientKeys(cfg.usage.maxClientKeys)
	registry = registry.WithUsageCounts(usageCounter)
	// §3.3 learn-from-usage: search_artifacts and load_domain rerank by the
	// stored loads, read again once per flush interval, plus this replica's
	// unflushed loads.
	registry = registry.WithUsageRanking(core.NewUsageRanking(clock.Real{}, cfg.usage.flushInterval, cfg.usage.retentionDays))

	// §13.8: the metric set built before the audit stream opened also
	// records the registry cache and the visibility-denial counter, which
	// counts every load answered as not found (§13.8 Metric content).
	if mreg != nil {
		registry = registry.WithCacheObserver(mreg.ObserveCache).
			WithNotFoundObserver(mreg.IncVisibilityDenied)
	}
	// §4.7 hybrid search: wire the vector backend and embedder (opened above,
	// before bootstrap ingest, so a collocated backend embedded each artifact at
	// ingest) into the registry's query path. vecProvider / embedProvider stay
	// captured for the §4.7.2 outbox drain worker started later.
	// §7.3.1 catalog overlap report: the description thresholds come from
	// the PODIUM_LINT_* variables ingest reads, and the semantic overlap check
	// from PODIUM_LINT_SEMANTIC_*.
	registry = registry.WithOverlapChecks(lint.ThresholdsFromEnv(envValue, log.Printf), cfg.semanticOverlap)
	// §4.7.6 / §13.12: bound the session pins, because the caller chooses
	// the session_id.
	registry = registry.WithSessionPinBounds(cfg.sessionPins.bounds())
	if vecProvider != nil {
		registry = registry.WithVectorSearch(vecProvider, embedProvider)
		registry = registry.WithVectorSearchMaxRows(cfg.vectorSearchMaxRows)
		if embedProvider != nil {
			log.Printf("hybrid search: vector=%s embedder=%s dim=%d", vecProvider.ID(), embedProvider.ID(), embedProvider.Dimensions())
		} else {
			// §13.12: the backend embeds text server-side, so no
			// separate embedding provider is wired.
			log.Printf("hybrid search: vector=%s self-embedding=%s", vecProvider.ID(), cfg.vectorInferenceModel)
		}
		// Spec: §13.12 — prepare the backend's schema before the registry
		// serves.
		prepareVectorBackend(ctx, vecProvider)
	} else {
		// §13.10 / §13.12: no vector backend is wired, so the registry serves
		// BM25-only keyword search. This is the --no-embeddings / empty
		// PODIUM_EMBEDDING_PROVIDER fallback. Log it for symmetry with the
		// hybrid-search banner above so an operator can confirm from the
		// startup log that embeddings are disabled and no embedding provider
		// is contacted.
		log.Printf("keyword search: embeddings disabled (BM25-only; no embedding provider)")
	}

	// §9 NotificationProvider: chosen via PODIUM_NOTIFICATION_PROVIDER
	// (one of "noop", "log", "webhook", "email" (or "smtp"), or
	// "multi"). Wraps the notifier in core.NotificationFunc so the
	// registry can fire operational notifications without depending on
	// this package. The adapted func is reused by the layer endpoint so
	// an ingest-failure on the §7.3.1 reingest path fires a §9.1
	// notification too (spec §9).
	notifier := openNotifier(cfg.notificationSMTPTLS)
	if notifier != nil {
		registry = registry.WithNotifier(adaptNotifier(notifier))
		log.Printf("notification provider: %s", notifier.ID())
	}

	// §6.3.1 SCIM 2.0: when at least one bearer token is configured,
	// the SCIM IdP receiver is mounted at /scim/v2/. Under an identity
	// provider that resolves the caller from a verified credential, the
	// directory feeds the §4.6 visibility evaluator's `groups:` expander so
	// layer filters resolve against IdP-pushed group membership. The
	// directory lives in the metadata store, so every replica on the store
	// serves it. A directory file of an earlier release at
	// PODIUM_SCIM_STORE_PATH is imported (single-tenant) or moved aside
	// (multi-tenant) here, after the bootstrap ingest; a file the start
	// cannot handle refuses it with config.scim_store_unavailable.
	//
	// The folded userName keys are first recomputed when the running
	// binary's Unicode version differs from the one the store recorded.
	//
	// Spec: §6.3.1, §13.4, §13.12
	if err := refoldSCIMUserNames(ctx, st, tenantID); err != nil {
		return err
	}
	if err := migrateLegacySCIMFile(ctx, st, envValue("PODIUM_SCIM_STORE_PATH"), cfg.multiTenant, tenantID); err != nil {
		return err
	}
	scimStore := scim.NewDirectory(st)
	// §4.7.1, §6.3.1: each token acts on one tenant's directory. A
	// single-tenant registry binds every token to its sole tenant; a
	// multi-tenant registry reads the tenant from each entry and resolves it
	// per request.
	scimHandler, err := buildSCIMHandler(ctx, scimStore, envValue("PODIUM_SCIM_TOKENS"), cfg.multiTenant, tenantID, tenantResolver(st),
		cfg.scimMaxBody.bytes)
	if err != nil {
		return err
	}
	// The expander is held here so the §7.3.1 layer read filters against the
	// same IdP-pushed membership the composed catalog does. A nil value is the
	// claim-only path both consumers already contract for, and it is what every
	// provider outside scimResolvesGroups gets: one condition here settles both
	// consumers, because both read this variable. Under trusted-headers the
	// gateway's `X-Podium-User-Groups` is the whole of the caller's group
	// membership (§6.3.3), so a directory entry naming the caller's unverified
	// sub or email header value grants nothing.
	// The expander takes the tenant each consumer resolves for the request,
	// so a group in one tenant's directory grants no layer of another
	// (§4.7.1).
	var resolveGroup layer.DirectoryResolver
	if scimHandler != nil && scimResolvesGroups(cfg.identityProvider) {
		resolveGroup = scimDirectoryResolver(scimStore)
		registry = registry.WithGroupResolver(resolveGroup)
	}
	if scimHandler != nil {
		// An operator reading the log can tell whether the pushed directory
		// decides a layer read on this registry. Nothing else in the log or in
		// the §8.1 audit stream separates a directory-derived grant from one
		// made on the caller's asserted groups.
		log.Printf("SCIM group expansion in layer visibility: %t (identity provider %q)",
			resolveGroup != nil, cfg.identityProvider)
	}

	mode := server.NewModeTracker()
	// §7.3.2 outbound webhook worker: the receivers, event records, and
	// delivery records live in the metadata store, so every replica lists
	// and delivers to the same receivers. The attempts write the store, so
	// they run as background writers the shutdown waits for; their context
	// ends at the shutdown deadline rather than at the signal, so an attempt
	// in flight runs until the deadline (§13.12).
	warnWebhookStorePath()
	webhookWorker := newWebhookWorker(st, writers)
	// §7.3.2 auto-disable threshold: a receiver auto-disables after this many
	// consecutive delivery failures (default 32, applied by the worker when the
	// field is zero). PODIUM_WEBHOOK_MAX_FAILURES tunes it, matching the pattern
	// of the other operator-tunable failure counters (PODIUM_READONLY_PROBE_FAILURES).
	// A value of 0 leaves the worker default in effect.
	if mf := envInt("PODIUM_WEBHOOK_MAX_FAILURES", 0); mf > 0 {
		webhookWorker.MaxFailures = mf
		log.Printf("webhook auto-disable threshold: %d consecutive failures", mf)
	}
	// §7.3.2 retry backoff: PODIUM_WEBHOOK_RETRY_BACKOFF overrides the per-attempt
	// retry schedule (default 1s,2s,4s,8s,16s,30s,60s) with a comma-separated list
	// of Go durations (for example "1s,5s,30s"). Deployments that prefer a tighter
	// or looser retry cadence than the default tune it here; an empty list leaves
	// the worker default in effect.
	if bo := parseDurationList(envValue("PODIUM_WEBHOOK_RETRY_BACKOFF")); len(bo) > 0 {
		webhookWorker.Backoff = bo
		log.Printf("webhook retry backoff: %v", bo)
	}
	// preflightStart refused a malformed PODIUM_WEBHOOK_ALLOWED_TARGETS.
	urlPolicy := pre.urlPolicy
	webhookWorker.URLPolicy = urlPolicy
	if allowed := urlPolicy.AllowedTargets(); len(allowed) > 0 {
		log.Printf("webhook SSRF policy: https required, private targets rejected, allowlist %v", allowed)
	} else {
		log.Printf("webhook SSRF policy: https required, private targets rejected, no allowlist overrides")
	}

	bootOpts := bootstrapOptions(cfg, objStore)
	bootOpts = append(bootOpts, server.WithWebhooks(webhookWorker), server.WithMode(mode))
	// §4.7.10: the read path signs every served delivery hash with the one
	// registry-managed key ingest, the §13.4 rewrite, and admission already
	// hold, so every envelope the registry mints carries one key_id. A nil
	// provider (signing mode none) serves an empty delivery signature.
	bootOpts = append(bootOpts, server.WithDeliverySigner(deliveryProvider))

	// §13.9 /readyz probes, run concurrently at request time, each under
	// its own deadline. A metadata-store failure reports not_ready (503)
	// so a load balancer pulls the replica out of rotation. An object-store
	// failure reports degraded (200): the replica still answers searches,
	// inline loads, HEAD revalidations, and matching conditional GETs, and
	// a shared object-store outage fails every replica at once, so taking
	// them out of rotation would leave the balancer with none.
	bootOpts = append(bootOpts, server.WithStoreReadiness(storeReadinessCheck(st, tenantID)))
	if objStore != nil {
		bootOpts = append(bootOpts, server.WithDegradingReadiness(server.DependencyObjectStore, objectStoreReadinessCheck(objStore)))
	}
	// §13.12 PODIUM_SHUTDOWN_DRAIN_DELAY: a draining registry answers
	// /readyz not_ready ahead of every probe.
	bootOpts = append(bootOpts, server.WithDraining(drain.draining))
	// §13.2.1 replication lag: the Postgres store reports the replica's
	// replay lag; every other backend (and a primary with no replica)
	// reports 0. Threaded into the /readyz body and the
	// X-Podium-Read-Only-Lag-Seconds header.
	if lag := storeLagReporter(st); lag != nil {
		bootOpts = append(bootOpts, server.WithLagReporter(lag))
	}
	if scimHandler != nil {
		bootOpts = append(bootOpts, server.WithSCIM(scimHandler))
		log.Printf("SCIM 2.0 receiver mounted at /scim/v2/")
	}
	// §4.7.8 and §13.12 deployment defaults. The limiter charges each request
	// against the tenant record routing carried on it, and a tenant whose own
	// value is zero (or a request that carries no record) takes these values.
	// The limiter always mounts, because a tenant record can carry a limit
	// while the deployment default is zero.
	quotaLimits := server.QuotaLimits{
		SearchQPS:         cfg.searchQPSLimit,
		MaterializeRate:   cfg.materializeRateLimit,
		AuditVolumePerDay: cfg.auditVolumePerDay,
	}
	log.Printf("quota deployment defaults: search_qps=%d materialize_rate=%d audit_volume_per_day=%d",
		quotaLimits.SearchQPS, quotaLimits.MaterializeRate, quotaLimits.AuditVolumePerDay)
	bootOpts = append(bootOpts, server.WithQuotaLimiter(server.NewQuotaLimiter(quotaLimits)))

	// §7.1 latency SLO surface and §13.8 request metrics share the single
	// per-request LatencyObserver seam: the access log emits a structured line
	// keyed by operation name, and the metrics recorder feeds
	// podium_request_total / podium_request_duration_seconds. The access log is
	// on by default (PODIUM_ACCESS_LOG=false silences it); the metrics recorder
	// is present when PODIUM_METRICS is not disabled. With both off, no observer
	// is installed and the server adds zero per-request overhead.
	var latencyObs server.LatencyObserver
	if accessLogEnabled() {
		latencyObs = accessLogObserver()
		log.Printf("access log: enabled (per-request latency keyed by operation)")
	}
	if mreg != nil {
		latencyObs = combineObservers(latencyObs, metricsLatencyObserver(mreg))
	}
	if latencyObs != nil {
		bootOpts = append(bootOpts, server.WithLatencyObserver(latencyObs))
	}

	// §6.3.2 runtime trust keys: preflightStart read the trusted key set
	// named by PODIUM_RUNTIME_KEYS_PATH before the listener bound (§13.12).
	runtimeKeysPath, runtimeKeys := pre.runtimeKeysPath, pre.runtimeKeys

	// §6.3.2 injected-session-token: install the per-request verifier so the
	// registry verifies the signed JWT on every meta-tool call, mapping the
	// verified claims to the caller Identity and rejecting an unregistered
	// or unsigned token with auth.untrusted_runtime. Without this the server
	// would treat every caller as anonymous-public, which defeats the trust
	// model the section specifies. The injected-session-token, oidc-jwt, and
	// trusted-headers providers install a verifier; oauth-device-code and
	// standalone stay on the anonymous resolver.
	// §9.1/§9.2 IdentityProvider selection: consult the process-global
	// identity.Default registry so a custom provider imported into a source
	// build (via identity.Default.Register, mirroring typeprovider) is
	// selected by its PODIUM_IDENTITY_PROVIDER id. The built-in
	// oauth-device-code, injected-session-token, oidc-jwt, and trusted-headers
	// providers are seeded into the registry; the last three additionally
	// install a request-time verifier so the registry resolves the caller on
	// every meta-tool call. The values that select no provider (the empty
	// standalone default, "none", "external", and public mode) are absent from
	// the registry and stay on the anonymous resolver; validate refuses every
	// other unregistered value before this point. preflightStart built the
	// provider and made the refusals of its configuration, including a
	// registered provider with no request-time verifier.
	verifierInstalled := false
	// layerVerify is the request-time verifier the selected provider builds,
	// before the §6.3.3 expected-organization gate. Nothing reads it after
	// gateIdentityVerifier: the meta-tool server, the §7.3.1 layer endpoint,
	// and the admin gate take the gated readings the gate returns. nil leaves
	// all of them on the anonymous resolver.
	var layerVerify func(*http.Request) (layer.Identity, error)
	if prov := pre.provider; prov != nil {
		log.Printf("identity provider: %s (registered via identity.Default)", prov.ID())
		if cfg.identityProvider == "injected-session-token" {
			issuers := make([]string, 0, len(runtimeKeys.All()))
			for _, rk := range runtimeKeys.All() {
				issuers = append(issuers, rk.Issuer)
			}
			sort.Strings(issuers)
			log.Printf("identity provider: injected-session-token trusts runtime issuers %s (from %s)", strings.Join(issuers, ", "), runtimeKeysPath)
			layerVerify = injectedLayerVerifier(cfg, runtimeKeys)
			verifierInstalled = true
			log.Printf("identity provider: injected-session-token (verifying runtime-signed JWTs)")
		}
		if cfg.identityProvider == "oidc-jwt" {
			// §6.3.3: verify the caller's token against the issuer JWKS, in
			// either accepted credential location. preflightStart refused an
			// issuer that is not https and an unset audience.
			verifier := oidcVerifierFromConfig(cfg)
			// §6.3.3: fail to start if the IdP discovery document or JWKS is
			// unreachable at boot, rather than serve an unverifiable registry.
			if err := verifier.Prime(); err != nil {
				return fmt.Errorf("oidc-jwt: issuer %q is unreachable at startup, refusing to start: %w", cfg.oauthIssuer, err)
			}
			layerVerify = oidcLayerVerifier(cfg, verifier)
			verifierInstalled = true
			// Spec: §6.3.3 — the accepted issuer set is the configured issuer
			// plus the access_token_issuer the discovery document published,
			// which is known only after Prime and never reaches Settings(), so
			// this line is the operator-visible record of the widened set. The
			// accepted audiences are read from the verifier for the same
			// reason, and are reported whatever the set's size, because a
			// size-conditional form would print no audience on every
			// single-audience registry.
			log.Printf("identity provider: oidc-jwt (verifying caller tokens against accepted issuers %s and accepted audiences %s)",
				strings.Join(verifier.AcceptedIssuers(), ", "), strings.Join(verifier.AcceptedAudiences(), ", "))
			if cfg.oauthSubjectClaim != "" {
				log.Printf("identity provider: oidc-jwt reads the caller subject from claim %q", cfg.oauthSubjectClaim)
			}
			if cfg.oauthGroupsClaim != "" {
				log.Printf("identity provider: oidc-jwt reads group membership from claim %q", cfg.oauthGroupsClaim)
			}
		}
		if cfg.identityProvider == "trusted-headers" {
			// §6.3.3: trust gateway-injected identity headers. The bind
			// constraint (config.trusted_headers_public_bind) is enforced in
			// StartupConfig.Validate before the store opens.
			layerVerify = trustedHeadersLayerVerifier(cfg)
			verifierInstalled = true
			if cfg.trustedProxySecret != "" {
				log.Printf("identity provider: trusted-headers (proxy secret required on every request)")
			} else {
				log.Printf("identity provider: trusted-headers (no proxy secret; identity headers honored on every request)")
			}
		}
	}

	// Spec: §6.3.3 — one gate wraps whichever provider built layerVerify with
	// the expected-organization check, and the meta-tool server, the layer
	// endpoint, and the admin gate all read the caller through it.
	gate := gateIdentityVerifier(cfg, layerVerify)
	if gate.install != nil {
		bootOpts = append(bootOpts, gate.install)
	}
	if verifierInstalled && cfg.expectedOrganization != "" {
		log.Printf("identity provider: single-tenant registry admits only callers of organization %q; other callers are anonymous", cfg.expectedOrganization)
	}

	if cfg.multiTenant && verifierInstalled {
		// §6.3.1: route each request to the tenant its organization names. A
		// verified provider rejects an unknown org with auth.tenant_unknown;
		// trusted-headers leaves it in no tenant (an empty view). validate
		// refuses multi-tenant mode without a request-time verifier
		// (config.multitenant_no_verifier), and preflightStart refuses a
		// registered provider without one before the listener binds, so every
		// multi-tenant registry that serves requests installs this router.
		// WithTenantRouter also selects the §8.1 audit tenant-label rule.
		rejectUnknownTenant := cfg.identityProvider != "trusted-headers"
		bootOpts = append(bootOpts, server.WithTenantRouter(tenantResolver(st), rejectUnknownTenant),
			// §4.7.11 (Tenant trust floor): a floor entry names a configured
			// instance, and a floor change re-evaluates the tenant's layers.
			server.WithTrustFloorInstances(cfg.trustInstanceKnown),
			server.WithTenantFloorChange(tenantFloorChangeHook(st, cfg.ingestAttest, countedSink, scrubber, clock.Real{})))
		log.Printf("multi-tenant mode: routing requests by organization")
	}

	// §13.10 Startup warning for unapplied visibility. It runs here, after
	// the declared-layer and --layer-path seed above and once the verifier is
	// known, so it reports the stored layers under the current configuration.
	if appliesNoVisibility(cfg.publicMode, verifierInstalled) {
		logUnappliedVisibility(ctx, st, tenantID, cfg.publicMode, log.Printf)
	}
	// §4.7.11 (Policy changes): name each stored layer that the trust default
	// leaves with no requirement, after the declared and --layer-path seed.
	logUnrequiredTrustLayers(ctx, st, trustLogTenants(ctx, st, cfg.multiTenant, tenantID), cfg.layerTrust.mode, log.Printf)
	// §4.7.11 (Tenant trust floor): name each stored layer whose policy the
	// floor of its tenant makes invalid.
	logFloorInvalidLayers(ctx, st, trustLogTenants(ctx, st, cfg.multiTenant, tenantID), cfg.ingestAttest.Floors, cfg.trustInstanceKnown, cfg.layerTrust.mode, log.Printf)
	// Spec: §13.12 (Posture) — the posture table, under every profile, once
	// every key is loaded and the declared layers are stored; under cnsa2
	// the start also names each stored layer the profile refuses at use.
	logPosture(cfg, postureInputs{
		signingOn:    signingOn,
		signKey:      signKey,
		anchoringOn:  anchoringOn,
		anchorKey:    anchorKey,
		auditVersion: stream.Version(),
		runtimeKeys:  pre.runtimeKeys.All(),
		stored:       scanStoredLayers(ctx, st, trustLogTenants(ctx, st, cfg.multiTenant, tenantID), cfg.ingestAttest.Floors, cfg.layerTrust.mode, cfg.cryptoProfile),
	})
	// §4.7.11 (Trusted root refresh): a stored policy that verifies on the
	// public-good instance starts the refresh at the start.
	startRefreshForStoredPolicies(ctx, st, trustLogTenants(ctx, st, cfg.multiTenant, tenantID), cfg.ingestAttest)
	// Spec: §4.7.11 (Re-evaluation) — a policy that a declaration, the trust
	// default, or a replaced trusted root changed between two starts is
	// re-evaluated before the registry serves.
	if err := reevaluateAtStart(ctx, st, cfg.multiTenant, tenantID, cfg.ingestAttest, auditSink, scrubber); err != nil {
		return err
	}

	// §13.10 Identity provider removed between starts: a start whose
	// verifier is installed records verified identity, and an acknowledged
	// removal clears the record. It runs before server.New, and it checks
	// verifierInstalled against the prediction the removal check used.
	if err := recordVerifiedIdentity(ctx, st, cfg, verifierInstalled, identityCheck); err != nil {
		return err
	}

	srv := server.New(registry, bootOpts...)
	drain.setOnStop(endEventStreamsOnStop(srv, writers))

	// §7.3.1 layer-management endpoint: mounted alongside the meta-
	// tools so admin operators can register/list/unregister layers
	// over HTTP. The endpoint shares the ModeTracker with the
	// read-only probe so config writes refuse during outage.
	// §4.7.2 — mutating admin-defined layers (register, update,
	// unregister, reorder, visibility edits) requires an authenticated
	// tenant admin. A standalone deployment configures no identity
	// provider, so it has no authenticated callers and the local operator
	// is the de facto admin (§13.10/§13.11), mirroring the §4.6 visibility
	// bypass. With an identity provider configured, AdminAuthorize gates
	// the operation; the anonymous caller is denied, which closes the
	// unauthenticated layer-management surface the standard deployment
	// would otherwise expose.
	// §4.6/§7.3.1: the layer endpoint resolves the caller itself (it is
	// mounted outside the meta-tool identity middleware) so it can attribute
	// a user-defined layer to its authenticated registrant and gate
	// admin-defined operations on the real identity rather than a hardcoded
	// anonymous caller.
	layerIdentity := gate.identity
	// §7.2.1: the layer, erase, and webhook routes read their bodies under
	// the same PODIUM_REQUEST_MAX_BODY_BYTES as the meta-tool routes.
	layers := server.NewLayerEndpoint(st, tenantID, mode).WithMaxRequestBodyBytes(cfg.requestMaxBody.bytes)
	// Spec: §8.4 — restore stops at the recovery window the retention sweep
	// purges at.
	layers = layers.WithRecoveryWindow(time.Duration(cfg.layerRecoveryDays)*24*time.Hour, nil)
	// Spec: §8.4 — a registration over a layer ID clears its vectors first.
	layers = layers.WithLayerVectorReset(collocatedVec.LayerReset)
	if cfg.multiTenant {
		// §7.3.1 Tenant selection: a multi-tenant endpoint serves the tenant
		// §6.3.1 routes each request to, and refuses an unrouted write.
		// validate refuses multi-tenant mode without a request-time verifier,
		// so the tenant router installed above is present whenever this
		// branch runs.
		layers = layers.WithTenantRouting()
	}
	if cfg.publicMode {
		// §7.3.1 Operator token in public mode: the endpoint refuses a write
		// without the token before reading its body and keeps the list whole.
		layers = layers.WithPublicMode(cfg.operatorToken)
	}
	if appliesNoVisibility(cfg.publicMode, verifierInstalled) {
		// §7.3.1 Unapplied-visibility warning: a write response reports a
		// layer whose declared visibility this registry does not apply.
		layers = layers.WithUnappliedVisibility()
	}
	layers = layers.
		// §7.5.4: an admin layer change wakes a `podium sync --watch`
		// subscriber, so the endpoint publishes onto the same bus
		// /v1/events streams from.
		WithEventPublisher(srv.PublishEvent).
		WithDefaultVisibility(cfg.defaultLayerVisibility).
		// §4.7.11: a signer names an instance sigstore.instances configures.
		WithTrustInstances(cfg.trustInstanceKnown).
		// §4.7.11: the no-requirement rule reads the resolved mode at the
		// endpoints, and §7.3.1: a declared layer's policy is set in
		// registry.yaml alone.
		WithTrustDefault(cfg.layerTrust.mode).
		// §4.7.11: a registration, and an update that carries a trust
		// member, meets the floor of its tenant.
		WithTrustFloors(cfg.ingestAttest.Floors).
		WithDeclaredLayers(cfg.isDeclaredLayer(tenantID)).
		WithMaxUserLayers(cfg.maxUserLayers).
		WithPublicBaseURL(cfg.publicURL).
		WithIdentityResolver(gate.caller).
		WithGroupResolver(resolveGroup).
		WithAdminAuth(func(r *http.Request) error {
			// §7.3.1 Operator token in public mode: public mode authenticates
			// no one and can be reachable beyond the local machine, so its
			// admin arm is the operator token. §13.10/§13.11: a deployment
			// with no identity provider binds loopback unless the operator
			// allows otherwise, so the local operator is the de facto admin.
			// Otherwise gate on the resolved attested identity via the §4.7.2
			// admin grant table.
			if cfg.publicMode {
				return server.CheckOperatorToken(r, cfg.operatorToken)
			}
			if !cfg.hasIdentityProvider() {
				return nil
			}
			return registry.AdminAuthorize(r.Context(), layerIdentity(r))
		})

	mux := http.NewServeMux()
	// §7.3.1 Tenant selection, §6.3.1: the layer routes pass through the
	// shared tenant router rather than through srv.Handler(), whose identity
	// middleware would refuse a failed credential with auth.untrusted_* where
	// §7.3.1 fixes 403 auth.forbidden. A routed layer request therefore
	// verifies its credential twice, once in TenantRouted and once in the
	// endpoint's resolver. The verifiers keep no replay state, so the second
	// verification observes the same result as the first.
	mux.Handle("/v1/layers", srv.TenantRouted(layers.Handler()))
	mux.Handle("/v1/layers/", srv.TenantRouted(layers.Handler()))
	// §7.3.1 inbound Git-provider webhook trigger. Mounted at the
	// per-layer path `podium layer register` advertises. The route stays
	// unwrapped: a webhook delivery carries no caller identity, the
	// multi-tenant path names its tenant ID, and the prefix mount reaches
	// that tenant-qualified subpath.
	mux.Handle("/v1/ingest/webhook/", layers.WebhookHandler())
	// §8.5 GDPR right-to-erasure: purges the user's owned layers and redacts
	// the registry audit stream. Backed by the same store + audit sink as the
	// layer endpoint. Spec: §8.5, §6.3.1. On a multi-tenant registry the
	// erase acts in the routed tenant, so the route passes through the shared
	// tenant router for the reason the /v1/layers routes do: srv.Handler()'s
	// identity middleware would refuse a failed credential with
	// auth.untrusted_* where §7.3.1 fixes 403 auth.forbidden. A routed erase
	// therefore verifies its credential twice, once in TenantRouted and once
	// in the endpoint's resolver, and the stateless verifiers observe the
	// same result both times. Under oidc-jwt, a verified organization that
	// names no provisioned tenant is refused by TenantRouted with 401
	// auth.tenant_unknown and never reaches the handler. Any other request
	// that resolves to no tenant reaches the handler unrouted: no credential,
	// a failed verification, or trusted-headers with an unknown organization.
	// A multi-tenant boot in public mode or with no identity provider is
	// refused at validate with config.multitenant_no_verifier (§6.3.1). The
	// handler's requireTenant check answers an unrouted request with 403
	// auth.forbidden before authAdmin runs.
	mux.Handle("/v1/admin/erase", srv.TenantRouted(layers.EraseHandler()))
	if cfg.webUI {
		mux.Handle("/app/", http.StripPrefix("/app/", http.FileServer(http.FS(web.Assets()))))
		// Spec: §13.10. The root redirect lives inside this block, so it
		// exists exactly where the UI exists. The pattern is the exact-root
		// form: a bare "/" is already held by the meta-tool catch-all below
		// and a second registration panics, and a handler matching the whole
		// "/" subtree would also redirect the retired /ui/ and resurrect it
		// as an alias. Registering the method answers HEAD as well as GET.
		mux.Handle("GET /{$}", http.RedirectHandler("/app/", http.StatusFound))
		log.Printf("web UI mounted at /app/")
		if cfg.webUIAuth {
			// §7.3.4: the browser authentication routes. The enclosing block
			// supplies the web-UI conjunct, and validate() has already run,
			// so no booted process can falsify the oidc-jwt, public-mode,
			// acquisition-value, or redirect-URI conjuncts of the §13.10
			// guard. The registry keeps no session state: the
			// pre-authorization transaction travels with the browser, so any
			// replica serves the callback.
			browserAuth := server.NewBrowserAuthEndpoint(server.BrowserAuthConfig{
				Flow: identity.AuthCodeFlow{
					AuthorizationEndpoint: cfg.webUIOAuthAuthorizationEndpoint,
					TokenURL:              cfg.webUIOAuthTokenEndpoint,
					ClientID:              cfg.webUIOAuthClientID,
					ClientSecret:          cfg.webUIOAuthClientSecret,
					RedirectURI:           cfg.webUIRedirectURI,
					Scopes:                cfg.webUIOAuthScopes,
					// §6.3.4: the redirect asks the IdP for the canonical
					// audience, which is the first entry of the set LoadConfig
					// resolved from PODIUM_OAUTH_AUDIENCE or from the
					// identity_provider.audience config-file key. Reading the
					// environment variable here would send an empty audience
					// on a registry configured through registry.yaml.
					Audience: canonicalAudience(cfg.oauthAudiences),
					Client:   outbound.Default().Client(cryptoprofile.Identity, outbound.WithTimeout(cfg.webUIOAuthExchangeTimeout)),
				},
				TransactionTTL: cfg.webUIAuthTransactionTTL,
			})
			mux.Handle(server.PathWebUISignIn, browserAuth.SignInHandler())
			mux.Handle(server.PathWebUICallback, browserAuth.CallbackHandler())
			mux.Handle(server.PathWebUISignOut, browserAuth.SignOutHandler())
			log.Printf("web UI browser sign-in mounted at %s", server.PathWebUISignIn)
		}
		// §7.3.4: the posture read is mounted on the web UI alone rather than
		// on the browser flow, because a registry serving the UI with no
		// browser flow is the deployment whose page has to learn not to offer
		// sign-in.
		mux.Handle(server.PathWebUISession, srv.TenantRoutedNoReject(server.SessionPosture{
			IdentityProviderConfigured: cfg.hasIdentityProvider(),
			PublicMode:                 cfg.publicMode,
			BrowserAuthEnabled:         cfg.webUIAuth,
			Identity:                   layerIdentity,
			// §7.3.4: the method value binds the endpoint's own authAdmin,
			// the closure WithAdminAuth installed above, so the reported
			// capability and the enforced gate are one expression. Hoisting
			// that closure into a variable and evaluating it here would let
			// the two drift apart. Both read the tenant §6.3.1 routes the
			// request to, so manage_any_layer is false for an unrouted
			// request on a multi-tenant registry. The mount uses
			// TenantRoutedNoReject because §7.3.4 answers every posture
			// request 200, so an organization that names no tenant leaves
			// the request unrouted rather than refused. A single-tenant
			// registry installs no router, and the wrapper returns the
			// posture handler unchanged there.
			Capabilities: layers.Capabilities,
		}.Handler()))
	}
	if mreg != nil {
		// §13.8 Prometheus scrape endpoint. operationName("/metrics") is "", so
		// the latency observer does not record scrapes against any meta-tool.
		mountMetrics(mux, mreg.Handler(), cfg)
	}
	mux.Handle("/", srv.Handler())

	// The §8.3 sink and the §8.2 scrubber are opened before the §13.4 rewrite
	// above, which emits through them. They are shared from here by the anchor
	// scheduler, the retention scheduler, the read-only probe transition
	// events, the §8.1 meta-tool emission hook on the registry, and the
	// reingest runner's audit emitter.
	//
	// §8.4 optional sampling for high-volume low-sensitivity events
	// (e.g. domain.loaded at 10%). Built from PODIUM_AUDIT_SAMPLE_RATES;
	// nil when unset, in which case every event is kept.
	auditSampler := audit.NewSampler(cfg.auditSampleRates)
	// §8.1/§8.3: the stream is the registry's own sink for catalogue events
	// (the metadata store persists no audit stream), so the §8.4 retention
	// scheduler below, which enforces against the same stream's file
	// destination, ages out registry-owned catalogue events.
	var baseEmitter core.AuditEmitter
	if auditSink != nil {
		baseEmitter = auditEmitterFor(auditSink, scrubber, auditSampler)
	}
	// §4.7.8: the core emitter counts each meta-tool event before the §8.4
	// sampler can drop it.
	emitter := wrapAuditVolume(auditMeter, registry.TenantFor, baseEmitter)
	// §13.8 Metric content: no metric reads the audit stream. The
	// visibility.denied event is emitted only for an ID that exists, so a
	// counter driven by it would tell a reader of /metrics which hidden IDs
	// exist; the not-found observer above drives the counter instead.
	registry = registry.WithAudit(emitter)
	if auditSink != nil {
		// spec §8.1: the same §8.3 sink records the HTTP-boundary events —
		// admin.granted (grants handler) and layer.config_changed /
		// layer.user_registered (layer endpoint) — so every audit stream
		// shares one §8.6 hash chain.
		server.WithAudit(countedSink)(srv)
		layers.WithAudit(countedSink)
		// §8.5 erasure rewrites the file destination's chain in place, so the
		// layer endpoint also takes the stream when its list names a file;
		// nil otherwise, so the endpoint appends user.erased through the
		// WithAudit sink.
		if stream.File() != nil {
			layers.WithEraseSink(stream)
		}
	}

	// §7.3.1: wire the ingest-pipeline driver so the manual reingest and
	// inbound-webhook triggers run the pipeline (resolve source provider,
	// lint, hash, store, publish events) instead of only recording intent.
	// It carries the §4.7.2 freeze windows so an active window blocks ingest
	// unless the manual reingest passes break-glass.
	runner := buildReingestRunner(st, srv, cfg, resourcePut, countedSink, scrubber, ingestSigner, mreg, auditMeter, useVectorOutbox, collocatedVec)
	layers.WithReingestRunner(runner)
	// Spec: §4.7.11 (Re-evaluation) — a register or an update that changes a
	// layer's trust policy re-evaluates the layer's links and requests an
	// ingest cycle of the layer under the new policy.
	// §4.7.8: the final audit-volume flush is deferred before the wait for
	// the requested ingest cycles below, so it runs after that wait and
	// after the HTTP drain, and stores the events those cycles and the
	// drained requests emitted; the writers wait and the store closes,
	// deferred earlier, run after it.
	finalAuditVolumeFlush := startAuditVolume(writersCtx, cfg.auditVolume, st, auditMeter, clock.Real{}, writers)
	defer finalAuditVolumeFlush()
	requested := newReingestQueue(ctx, func(ctx context.Context, lc store.LayerConfig) error {
		_, err := runner(ctx, lc, nil)
		return err
	})
	// The requested cycles end with ctx; the shutdown waits for them within
	// the drain deadline, before the store closes.
	defer requested.wait(cfg.shutdown.deadline())
	layers.WithTrustPolicyChange(trustPolicyChangeHook(st, cfg.ingestAttest, countedSink, scrubber, requested.request))

	// §9: fire a §9.1 operational notification when the reingest path above fails
	// to ingest a layer. Reuses the same NotificationProvider wired into the
	// registry so an operator is alerted on an ingest-failure regardless of which
	// trigger (manual reingest or inbound webhook) hit it.
	if notifier != nil {
		layers.WithNotifier(server.NotificationFunc(adaptNotifier(notifier)))
	}

	// §4.7.2: when ingest routes embedding through the transactional outbox
	// (external vector backend), start the drain worker that embeds and writes
	// pending rows to the backend, publishes the outbox-depth gauge, and emits
	// vector.outbox_lagging when the backend falls behind.
	// The drain writes the store and the vector backend, so it runs as a
	// background writer the shutdown waits for (§13.12).
	if useVectorOutbox {
		startVectorOutboxWorker(writersCtx, cfg, st, vecProvider, embedProvider, mreg, auditSink, tenantID, overlapOutboxHook(registry), rekeyDrain(registry, cfg.vectorOutboxBatch, time.Duration(cfg.vectorRekeyTimeout)*time.Second), writers)
	}
	// §7.3.1: the startup pass computes the artifacts the startup ingest
	// stored, in the background and at once, and the periodic sweep then
	// computes artifacts with missing or stale overlap records on every
	// replica. This is the one call, after every bootstrap layer. The passes
	// write overlap records, so the shutdown waits for them before it closes
	// the store (§13.12).
	startOverlapSweep(writersCtx, cfg.semanticOverlap, st, registry, writers)
	startWebhookDispatcher(writersCtx, webhookWorker, writers)
	finalUsageFlush := startUsageCounts(writersCtx, cfg.usage, st, usageCounter, clock.Real{}, writers)
	// §7.6: every replica runs the change-event retention sweep; it deletes
	// a prefix of the log, so concurrent sweeps agree.
	startChangeEventRetention(writersCtx, cfg.changeEvents, st, writers)
	defer finalUsageFlush()

	// §8.6 local chain-head anchoring: with PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS
	// above 0 and a file destination, a goroutine signs the chain head with the
	// dedicated anchor key at PODIUM_AUDIT_SIGNING_KEY_PATH, loaded and checked
	// above, and appends audit.anchored. Operators monitor audit.anchored and
	// audit.anchor_failed.
	var reAnchor func(context.Context)
	if anchoringOn {
		startAnchorScheduler(ctx, cfg, stream, anchorKey)
		reAnchor = newReAnchor(stream, anchorKey)
	}
	// §8.6: an erasure that rewrites the chain moves its head the same way a
	// retention pass does, so the erase handler re-anchors through the same
	// closure with the request context.
	if reAnchor != nil {
		layers.WithAfterErase(reAnchor)
	}

	// §8.6 audit-integrity verification: a goroutine re-verifies the hash
	// chain on a cadence and records an audit.gap_detected event (plus an
	// operator alert) on any break, so an out-of-band edit that breaks the
	// chain is detected and surfaced to SIEM at runtime. Enabled by default
	// (PODIUM_AUDIT_VERIFY_INTERVAL_SECONDS defaults to one hour); set the
	// interval to 0 to disable.
	if cfg.auditVerifyInterval > 0 {
		startVerifyScheduler(ctx, cfg, stream)
	}

	// §8.4 audit-event retention: a goroutine truncates the audit log on
	// a cadence using the configured retention policies (the §8.4 1-year
	// default for event metadata, plus the §8.4 query-text window).
	// Enabled by default (PODIUM_AUDIT_RETENTION_INTERVAL_SECONDS defaults
	// to one day); set the interval to 0 to disable.
	if cfg.auditRetentionInterval > 0 {
		startRetentionScheduler(ctx, cfg, stream, reAnchor)
	}

	// §8.4 store retention: when PODIUM_STORE_RETENTION_INTERVAL_SECONDS
	// > 0, a goroutine purges deprecated artifact versions past the
	// 90-day window and hard-deletes soft-deleted layers past the 30-day
	// recovery window.
	if cfg.storeRetentionInterval > 0 {
		purgeReport.rewrite = registry
		purgeReport.shutdownDeadline = writers.deadline
		startStoreRetentionScheduler(writersCtx, cfg, purgeReport, replicaID, writers)
	}

	// §13.2.1 read-only probe: ping the metadata store on a tick
	// and flip the shared mode tracker after Failures consecutive
	// errors. Disabled when failures threshold is 0. Mode
	// transitions write registry.read_only_entered /
	// registry.read_only_exited events to the audit sink.
	if cfg.readOnlyProbeFailures > 0 {
		auditEnter := readOnlyEnterCallback(auditSink, tenantID, "store_probe_failed")
		auditExit := readOnlyExitCallback(auditSink, tenantID)
		probe := &server.ReadOnlyProbe{
			Store:    st,
			Tracker:  mode,
			TenantID: tenantID,
			Interval: time.Duration(cfg.readOnlyProbeInterval) * time.Second,
			Failures: cfg.readOnlyProbeFailures,
			OnEnter: func() {
				log.Printf("registry entered read_only mode after %d probe failures", cfg.readOnlyProbeFailures)
				auditEnter()
			},
			OnExit: func() {
				log.Printf("registry exited read_only mode")
				auditExit()
			},
		}
		go func() {
			if err := probe.Run(ctx); err != nil && err != context.Canceled {
				log.Printf("read-only probe stopped: %v", err)
			}
		}()
	}

	// §13.8 OpenTelemetry: install the W3C TraceContext propagator and, when
	// PODIUM_TRACING (or an OTLP endpoint) is configured, the trace exporter.
	// Off by default; the propagator is installed regardless so inbound
	// traceparent extraction works. Wrap the handler with otelhttp so each
	// request opens a server span named by the operation, with the incoming
	// W3C context as its parent. The shutdown flushes the exporter on exit.
	shutdownTracing, terr := tracing.Init(context.Background(), "podium-registry")
	if terr != nil {
		return fmt.Errorf("tracing: %w", terr)
	}
	defer flushTracing(shutdownTracing, tracingFlushTimeout)
	// §6.3.4: the browser-origin gate wraps the boot mux, so every layer
	// write, webhook ingest, and erase the mux registers ahead of the
	// catch-all passes it once. Installed inside Server.Handler() it would
	// cover the catch-all alone and miss exactly the writes it exists to
	// protect.
	// §13.10: the security headers wrap the gate, so a refusal the gate
	// writes carries them too. Installed inside the gate they would be
	// absent from exactly the responses a cross-site attempt produces.
	// §7.2 Response caching: the layer, erase, webhook, and web UI routes the
	// boot mux registers ahead of the catch-all are identity-dependent too, so
	// the private cache policy wraps the whole mux rather than srv.Handler()
	// alone.
	// §7.2.3: the client version floor sits outside the browser-origin
	// gate and every route the boot mux registers, so it runs before
	// authentication and tenant routing and a refused request reaches no
	// handler. It sits inside the security headers and the private cache
	// policy, so a refusal carries both.
	handler := otelhttp.NewHandler(server.SecurityHeaders(server.PrivateCaching(cfg.clientFloor.policy.Middleware(server.BrowserOriginGate(mux)))), "podium-registry",
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
			if op := server.OperationName(r.URL.Path); op != "" {
				return op
			}
			return r.Method + " " + r.URL.Path
		}),
	)

	httpServer := &http.Server{
		Addr:              cfg.bind,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	// spec: §13.2.2 / §13.10 — when public mode is engaged, emit the
	// documented warning banner to stderr at startup so operators see that
	// authentication is skipped and that a non-loopback bind requires
	// --allow-public-bind.
	emitStartupBanner(os.Stderr, cfg.publicMode)
	// Every startup refusal above has had its chance, so a bind that could not
	// be satisfied is reported here, which is where it surfaced when the
	// listener was opened by http.Server.ListenAndServe. The exception is a
	// start unmigratedStoreGoverned covers with no §13.4 completion record,
	// whose bind failure refuseUnrecordedIngest returns before the bootstrap
	// ingest.
	if bindErr != nil {
		return fmt.Errorf("serve: bind %s: %w", configuredBind, bindErr)
	}
	// §13.8 Protecting /metrics: the separate metrics listener is bound after
	// every startup refusal, as the main listener's bind failure is reported.
	var metricsHandler http.Handler
	if mreg != nil {
		metricsHandler = mreg.Handler()
	}
	stopMetrics, err := startMetricsListener(cfg, metricsHandler)
	if err != nil {
		return err
	}
	defer stopMetrics()
	// cfg.bind is the address the listener actually holds, resolved at the bind
	// above, so this line reports an ephemeral port rather than the zero the
	// operator configured.
	drain.arm(func() { log.Printf("podium-server listening on %s (mode=%s)", cfg.bind, cfg.modeBanner()) })
	return serveUntilShutdown(ctx, stop, httpServer, ln, cfg.shutdown.deadline(), drain.draining)
}

// serveUntilShutdown runs srv until ctx is cancelled, then stops accepting
// connections and drains the in-flight requests. The background daemons share
// ctx and stop with it. stop() restores the default signal handler so a second
// SIGINT or SIGTERM aborts a stuck drain and terminates the process. It returns
// nil on a clean drain, an error wrapping srv.Shutdown's if the drain times
// out, or srv.Serve's error when the accept loop stops on its own. The caller
// opens the listener, so a bind failure is reported before this runs. It
// wraps srv's handler to count the requests in flight, so a drain that stops
// at the deadline logs the method and path of each request still running.
// While draining reports true, which is the §13.12 drain delay that precedes
// the cancellation of ctx, every response carries Connection: close; a nil
// draining never marks one.
//
// Spec: §13.12 (PODIUM_SHUTDOWN_TIMEOUT, PODIUM_SHUTDOWN_DRAIN_DELAY)
func serveUntilShutdown(ctx context.Context, stop func(), srv *http.Server, ln net.Listener, drain time.Duration, draining func() bool) error {
	inflight := &inflightRequests{}
	handler := srv.Handler
	if handler == nil {
		handler = http.DefaultServeMux
	}
	srv.Handler = inflight.wrap(closeWhileDraining(draining, handler))
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()
	select {
	case err := <-serveErr:
		return err
	case <-ctx.Done():
		stop()
		log.Printf("podium-server shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), drain)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			logStoppedDrain(err, inflight.still())
			return fmt.Errorf("shutdown: drain the requests in flight: %w", err)
		}
		return nil
	}
}

// logStoppedDrain logs the requests still running when the drain stopped at
// the shutdown deadline. A drain can also stop on a connection that carries
// no request a handler is serving, such as one still sending its request
// headers, so the line says so when no request is running.
//
// Spec: §13.12 (PODIUM_SHUTDOWN_TIMEOUT)
func logStoppedDrain(err error, running []string) {
	if !errors.Is(err, context.DeadlineExceeded) {
		return
	}
	if len(running) == 0 {
		log.Printf("shutdown: stopped waiting at the %s deadline for connections still open with no request being handled", shutdownTimeoutEnv)
		return
	}
	log.Printf("shutdown: stopped waiting at the %s deadline for requests still in flight: %s",
		shutdownTimeoutEnv, strings.Join(running, ", "))
}

// emitStartupBanner writes the §13.2.2 / §13.10 public-mode warning to w
// when public mode is engaged. The text is copied verbatim from §13.10
// (including the ⚠ glyph and indentation) so the startup banner matches
// the documented contract. When public mode is off it writes nothing.
func emitStartupBanner(w io.Writer, publicMode bool) {
	if !publicMode {
		return
	}
	_, _ = fmt.Fprintln(w, "⚠  PUBLIC MODE: all artifacts visible to all callers without authentication.")
	_, _ = fmt.Fprintln(w, "   Bound to 127.0.0.1 by default; pass --allow-public-bind to bind a non-loopback address.")
}

type Config struct {
	bind       string
	publicMode bool
	// allowPublicBind is the §13.10 escape hatch (--allow-public-bind /
	// PODIUM_ALLOW_PUBLIC_BIND). Public mode refuses a non-loopback bind
	// unless this is set.
	allowPublicBind bool
	// allowIdentityProviderRemoval is the §13.10 acknowledgement
	// (--allow-identity-provider-removal /
	// PODIUM_ALLOW_IDENTITY_PROVIDER_REMOVAL) that a registry which ran with
	// verified identity now starts without a request-time verifier. It is
	// meant for one start, which clears the record; it has no registry.yaml
	// key for that reason.
	allowIdentityProviderRemoval bool
	// webUI mounts the §13.10 single-page web UI at /app/ and redirects the
	// root to it (--web-ui /
	// PODIUM_WEB_UI). webUIAllowPublicBind (--web-ui-allow-public-bind /
	// PODIUM_WEB_UI_ALLOW_PUBLIC_BIND) is the escape hatch that, together with
	// a configured identity provider, lets the UI bind a non-loopback address.
	webUI                bool
	webUIAllowPublicBind bool
	// webUIAuth enables the §6.3.4 browser acquisition flow (--web-ui-auth /
	// PODIUM_WEB_UI_AUTH). It is the one enablement key: it decides whether
	// the §7.3.4 authentication routes are mounted and whether the oidc-jwt
	// verifier reads __Host-podium_session. The remaining browser-flow keys
	// are environment-only, because one of them is a client credential and a
	// credential passed on the command line is readable from the process
	// table, so the whole acquisition set is kept off it.
	webUIAuth bool
	// webUIAuthTransactionTTL is the sign-in window
	// (--web-ui-auth-transaction-ttl / PODIUM_WEB_UI_AUTH_TRANSACTION_TTL),
	// carried as __Host-podium_auth's Max-Age (§7.3.4). Read as a Go
	// duration; an unset, unparsable, or non-positive value takes the
	// 10-minute default §7.3.4 fixes.
	webUIAuthTransactionTTL time.Duration
	// The §6.3.4 acquisition values. The registry refuses to start with the
	// browser flow enabled and any of them empty.
	webUIOAuthClientID              string
	webUIOAuthClientSecret          string
	webUIRedirectURI                string
	webUIOAuthAuthorizationEndpoint string
	webUIOAuthTokenEndpoint         string
	// webUIOAuthScopes is the scope set the sign-in redirect sends
	// (PODIUM_WEB_UI_OAUTH_SCOPES). It defaults to
	// "openid profile email groups" rather than to "openid" alone, because a
	// token issued without the scope that carries the group claim carries
	// none and every group-scoped visibility decision narrows silently for a
	// browser caller.
	webUIOAuthScopes []string
	// webUIOAuthExchangeTimeout bounds the callback's token-endpoint request
	// (PODIUM_WEB_UI_OAUTH_EXCHANGE_TIMEOUT). An unset, unparsable, or
	// non-positive value takes the 10-second default, because a zero
	// http.Client.Timeout is no deadline at all and the registry's own
	// http.Server carries ReadHeaderTimeout alone.
	webUIOAuthExchangeTimeout time.Duration
	// migrationObjectReadTimeout bounds each object-storage read the §13.4
	// first-start stored-value rewrite makes, each one the sign-stored-rows
	// command makes, and each one the §13.4 stored-row admission check makes
	// before a load is served
	// (PODIUM_MIGRATION_OBJECT_READ_TIMEOUT, §13.12). Environment only; there
	// is no registry.yaml key. An unset, unparsable, or non-positive value
	// takes the 30-second default, because run's context carries no deadline
	// and the object-store providers set none of their own.
	migrationObjectReadTimeout time.Duration
	// signMode is the §13.10 ingest-signing selection (--sign /
	// PODIUM_SIGN). The accepted values are "registry-key" and "none". An
	// empty value resolves to "registry-key", which signs every accepted
	// manifest with a registry-managed Ed25519 key (§4.7.9); "none" turns
	// signing off.
	signMode         string
	identityProvider string
	// oauthAudiences is the §6.3.3 accepted-audience set. A token satisfies
	// the required `aud` check when its claim carries at least one member,
	// and admission under any entry carries the same effective view, grants,
	// and audit identity. Both registry-process JWT verifiers read the whole
	// set: the oidc-jwt verifier over the caller's forwarded token, and the
	// injected-session-token verifier over the runtime-signed token. The
	// first entry is canonical and is the audience the registry asks for
	// when it initiates a flow itself (§6.3.4). A set that resolves to no
	// entry refuses startup under both providers rather than leaving `aud`
	// unchecked. Sourced from the comma-separated PODIUM_OAUTH_AUDIENCE or
	// from the identity_provider.audience config-file key, which accepts a
	// scalar and a sequence.
	oauthAudiences []string
	// oauthAuthorizationEndpoint is the §6.3 / §13.12 identity-provider
	// authorization endpoint (PODIUM_OAUTH_AUTHORIZATION_ENDPOINT or the
	// registry.yaml identity_provider.authorization_endpoint). Surfaced via
	// `config show`; the device-code clients consume the same value.
	oauthAuthorizationEndpoint string
	// idpGroupMapping is the §6.3.1 IdpGroupMapping adapter: a registry-
	// side table rewriting OIDC group-claim values to layer group names
	// for IdPs without SCIM. Nil or empty passes groups through unchanged.
	// Sourced from PODIUM_IDP_GROUP_MAPPING.
	idpGroupMapping *identity.IdpGroupMapping
	// idpGroupMappingStrict is PODIUM_IDP_GROUP_MAPPING_STRICT: the table
	// drops a claim value with no entry instead of passing it through.
	// LoadConfig applies it to idpGroupMapping; the field keeps the setting
	// for `config show` and for the refusal of a strict setting with no table.
	idpGroupMappingStrict bool
	// idpGroupMappingErr records why PODIUM_IDP_GROUP_MAPPING did not
	// resolve to a table, for (*Config).validate to report as
	// config.invalid_idp_group_mapping. The failure is deferred rather
	// than returned at the parse site because LoadConfig has no error
	// channel and also serves `podium config show --server`
	// (cmd/podium/config.go:62), which stays usable on a malformed value.
	idpGroupMappingErr error
	// configFileErr records why registry.yaml could not be read or decoded,
	// for (*Config).validate to refuse the start with. It is deferred for the
	// same reason as idpGroupMappingErr, and it names the file and line only.
	configFileErr error
	// oauthIssuer is the §6.3.3 / §13.12 OIDC issuer URL for the oidc-jwt
	// provider (PODIUM_OAUTH_ISSUER or identity_provider.issuer). The registry
	// derives the JWKS from ${issuer}/.well-known/openid-configuration and
	// validates the forwarded token's iss against this value or against the
	// access_token_issuer that same document publishes. Must use https.
	oauthIssuer string
	// oauthTokenHeader is the §6.3.3 / §13.12 header the oidc-jwt provider reads
	// the forwarded JWT from (PODIUM_OAUTH_TOKEN_HEADER or
	// identity_provider.token_header). Default Authorization; the value is parsed
	// as "Bearer <token>" regardless of header name.
	oauthTokenHeader string
	// oauthSubjectClaim is the §6.3.3 / §13.12 claim the oidc-jwt provider reads
	// as the caller's subject (PODIUM_OAUTH_SUBJECT_CLAIM or
	// identity_provider.subject_claim). When set, the registry reads that claim
	// alone and rejects a token that does not carry it; empty reads "sub".
	oauthSubjectClaim string
	// oauthGroupsClaim is the §6.3.3 / §13.12 claim the oidc-jwt provider reads
	// for group membership (PODIUM_OAUTH_GROUPS_CLAIM or
	// identity_provider.groups_claim). Empty reads "groups". The values are
	// rewritten by the §6.3.1 IdpGroupMapping adapter before they are matched
	// against a layer's groups: filter.
	oauthGroupsClaim string
	// oauthJWKSCacheTTLSeconds is the §13.12 max age in seconds of the cached
	// issuer JWKS for oidc-jwt (PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS or
	// identity_provider.jwks_cache_ttl_seconds). Non-positive means the §13.12
	// default of 300.
	oauthJWKSCacheTTLSeconds int
	// jwksStaleGrace is the §6.3.3 / §13.12 grace past the cache TTL during
	// which oidc-jwt keeps verifying against the cached JWKS while every
	// refresh fails (PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS or
	// identity_provider.jwks_stale_grace_seconds), with the refusal validate
	// returns for a value outside 0 to 86400.
	jwksStaleGrace jwksStaleGraceConfig
	// trustedProxySecret is the §6.3.3 / §13.12 shared secret the trusted-headers
	// provider matches against the X-Podium-Proxy-Secret request header
	// (PODIUM_TRUSTED_PROXY_SECRET, environment only). Empty honors the identity
	// headers on every request.
	trustedProxySecret string
	// acceptUnverifiedEmail is the §4.6 / §13.12 opt-out that records a token's
	// email claim whatever email_verified holds (PODIUM_ACCEPT_UNVERIFIED_EMAIL
	// or identity_provider.accept_unverified_email). Read under oidc-jwt and
	// injected-session-token; false keeps an unverified email out of users:
	// and SCIM member matching.
	acceptUnverifiedEmail bool
	// expectedOrganization is the §6.3.3 / §13.12 organization value every
	// caller of a single-tenant registry must carry (PODIUM_EXPECTED_ORGANIZATION
	// or identity_provider.expected_organization). Empty admits every caller
	// the identity provider authenticates; validate refuses it on a
	// multi-tenant registry.
	expectedOrganization string
	// operatorToken is PODIUM_OPERATOR_TOKEN (§13.12, environment only): the
	// shared secret that admits a re-embed or overlap rebuild pass in public
	// mode (§13.10). Empty refuses both passes there.
	operatorToken string
	// metricsToken is PODIUM_METRICS_TOKEN (§13.8, environment only): the
	// bearer token /metrics requires on whichever listener serves it. Empty
	// requires none.
	metricsToken string
	// metricsAddr is PODIUM_METRICS_ADDR (§13.8, environment only): the bind
	// address of a separate listener that serves /metrics alone. Empty keeps
	// the endpoint on the main listener under the loopback rule.
	metricsAddr string
	// multiTenant enables §6.3.1 per-request tenant routing (PODIUM_MULTI_TENANT):
	// the registry binds to a no-data tenant and resolves each request's tenant
	// from the caller's organization. validate refuses it without a
	// request-time identity verifier (§6.3.1).
	multiTenant bool
	// operatorAdmins is the §4.7.1 list of identities granted the instance
	// operator role at boot (PODIUM_OPERATOR_ADMINS). An operator provisions
	// tenants at runtime over the /v1/admin/tenants API; the registry no longer
	// provisions tenants from configuration beyond the default org.
	operatorAdmins []string
	storeType      string
	sqlitePath     string
	postgresDSN    string
	objectStore    string
	filesystemRoot string
	publicURL      string
	// publicURLFromBind records that publicURL was derived from the configured
	// bind rather than set by the operator. A bind that resolves a port of 0 to
	// an ephemeral one has to redo that derivation once the address is known.
	publicURLFromBind bool
	presignTTL        time.Duration
	s3Endpoint        string
	s3Region          string
	s3Bucket          string
	s3AccessKey       string
	s3SecretKey       string
	// s3ForcePathStyle maps to §13.12 PODIUM_S3_FORCE_PATH_STYLE. TLS is
	// derived from the PODIUM_S3_ENDPOINT URL scheme (§13.12 documents the
	// endpoint as a URL), so there is no separate use-SSL knob.
	s3ForcePathStyle bool
	// Vector + embedding (§4.7).
	vectorBackend     string
	embeddingProvider string
	// embeddingProviderExplicit records whether the operator explicitly chose
	// an EmbeddingProvider (PODIUM_EMBEDDING_PROVIDER set, or registry.yaml
	// embedding.type) as opposed to inheriting the per-mode default. §9.1 / §4.7:
	// a self-embedding backend honors an explicit provider as an
	// override of its hosted model, but a defaulted provider is not an override.
	embeddingProviderExplicit bool
	embeddingModel            string
	openaiAPIKey              string
	// openaiBaseURL / openaiOrg mirror §13.12 PODIUM_OPENAI_BASE_URL /
	// PODIUM_OPENAI_ORG. Sourced from env or registry.yaml's
	// embedding_provider.base_url / org and passed to the openai embedder.
	openaiBaseURL        string
	openaiOrg            string
	voyageAPIKey         string
	cohereAPIKey         string
	ollamaURL            string
	pgvectorDSN          string
	pgvectorSetupTimeout int // seconds the pgvector schema setup may take at open (default 60)
	pineconeKey          string
	pineconeHost         string
	pineconeIndex        string
	pineconeNS           string
	// pineconeControlPlane overrides the Pinecone control-plane base URL used
	// to auto-resolve PODIUM_PINECONE_HOST from the index name (§13.12). Empty uses the real control plane (https://api.pinecone.io);
	// it exists for tests and private Pinecone deployments. Sourced from
	// PODIUM_PINECONE_CONTROL_PLANE.
	pineconeControlPlane string
	weaviateURL          string
	weaviateKey          string
	weaviateColl         string
	qdrantURL            string
	qdrantKey            string
	qdrantColl           string
	// vectorInferenceModel captures the §13.12 self-embedding model name
	// (PODIUM_PINECONE_INFERENCE_MODEL / PODIUM_WEAVIATE_VECTORIZER /
	// PODIUM_QDRANT_INFERENCE_MODEL, or vector_backend.inference_model). The
	// self-embedding wiring itself is tracked separately; the
	// value is parsed and surfaced so a config-file deployment is not silently
	// dropped.
	vectorInferenceModel string
	// semanticOverlap is the §7.3.1 semantic overlap check configuration from
	// PODIUM_LINT_SEMANTIC_OVERLAP, PODIUM_LINT_SEMANTIC_SIMILARITY, and
	// PODIUM_LINT_SEMANTIC_NEIGHBORS. They are environment variables only
	// (§13.12), so registry.yaml carries no key for them.
	semanticOverlap lint.SemanticConfig
	// usage is the §8.7 usage-count configuration from
	// PODIUM_USAGE_FLUSH_INTERVAL, PODIUM_USAGE_RETENTION_DAYS, and
	// PODIUM_USAGE_MAX_CLIENT_KEYS.
	usage usageConfig
	// changeEvents is the §7.6 change-event log configuration from
	// PODIUM_CHANGE_EVENT_POLL_INTERVAL and PODIUM_CHANGE_EVENT_RETENTION.
	changeEvents changeEventConfig
	// auditVolume is the §4.7.8 audit-volume flush configuration from
	// PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL.
	auditVolume auditVolumeConfig
	// clientFloor is the §7.2.3 client version floor resolved from the
	// built-in minimums, PODIUM_CLIENT_MIN_VERSIONS or client_min_versions,
	// and PODIUM_CLIENT_UPGRADE_MESSAGE or client_upgrade_message.
	clientFloor clientFloorConfig
	// shutdown is the §13.12 PODIUM_SHUTDOWN_TIMEOUT shutdown deadline.
	shutdown shutdownConfig
	// drainDelay is the §13.12 PODIUM_SHUTDOWN_DRAIN_DELAY that precedes the
	// shutdown.
	drainDelay drainDelayConfig
	// replicaName is the §13.1.3 holder name from PODIUM_REPLICA_NAME.
	replicaName replicaNameConfig
	// sessionPins is the §13.12 PODIUM_SESSION_PIN_LIMIT and
	// PODIUM_SESSION_PIN_IDLE_TIMEOUT bound of the §4.7.6 session pins.
	sessionPins sessionPinConfig
	// gitFetch is the §13.12 PODIUM_GIT_FETCH_TIMEOUT deadline of one Git
	// snapshot (§7.3.1), from the environment or the registry.yaml
	// git_fetch_timeout key.
	gitFetch gitFetchConfig
	// layerTrust is the §13.12 PODIUM_LAYER_TRUST_DEFAULT, the mode an empty
	// layer trust_mode resolves to (§4.7.11).
	layerTrust layerTrustDefault
	// gitFetchDepth is the §13.12 PODIUM_GIT_FETCH_DEPTH starting depth of
	// each call of the Git source (§7.3.1 Git fetch), from the environment or
	// the registry.yaml git_fetch_depth key.
	gitFetchDepth gitFetchDepthConfig
	// scimMaxBody is the §13.12 PODIUM_SCIM_MAX_BODY_BYTES body limit of the
	// §6.3.1 SCIM receiver.
	scimMaxBody bodyLimit
	// requestMaxBody is the §13.12 PODIUM_REQUEST_MAX_BODY_BYTES limit on
	// every other request body the registry reads (§7.2.1).
	requestMaxBody bodyLimit
	// attestation is the §4.7.11 Sigstore instance configuration: the
	// sigstore.instances key, PODIUM_ATTESTATION_TRUSTED_ROOT_FILE, and the
	// refresh settings of the public-good root, with the root files read.
	attestation attestationConfig
	// bootstrapReqs is the §13.12 PODIUM_LAYER_TRUST_REQUIREMENTS_FILE of
	// the layers PODIUM_LAYER_PATH bootstraps.
	bootstrapReqs bootstrapRequirements
	// trustFloor is the §13.12 PODIUM_LAYER_TRUST_FLOOR_FILE or trust_floor
	// key: the §4.7.11 trust floor of a single-tenant registry's org.
	trustFloor trustFloorSetting
	// ingestAttest is the §4.7.11 ingest verification every cycle runs,
	// built once the instances are loaded.
	ingestAttest *ingest.AttestationConfig
	// sigstoreMirror and sigstoreTUFRoot replace the Sigstore TUF
	// repository of the public-good refresh and the TUF root.json it starts
	// from. They have no setting: only an in-process test sets them, so a
	// production binary always refreshes from tuf.DefaultMirror under the
	// root.json that sigstore-go embeds.
	sigstoreMirror  string
	sigstoreTUFRoot []byte
	// §4.6 default visibility for newly-registered layers when no
	// explicit visibility is supplied. One of "public" |
	// "organization" | "private". Defaults to "private" so
	// admin-defined layers don't leak by accident.
	defaultLayerVisibility string
	// §4.7.8/§7.3.1 deployment default for the per-identity
	// user-defined-layer cap. It applies to tenants whose max_user_layers
	// is zero, and zero here selects server.DefaultMaxUserLayers (3).
	// envInt clamps negative input to 0, so this value never disables the
	// cap.
	maxUserLayers int
	// §13.10 sandbox-profile ingest gate. enforceSandboxProfile is set by
	// PODIUM_ENFORCE_SANDBOX_PROFILE=true; when true the registry refuses to
	// ingest an artifact whose sandbox_profile cannot be honored by the local
	// host. hostSandboxes is the locally-enforceable set (PODIUM_HOST_SANDBOXES,
	// default unrestricted). Off by default so standalone treats
	// sandbox_profile as informational.
	enforceSandboxProfile bool
	hostSandboxes         []string
	// §13.2.1 read-only mode probe.
	readOnlyProbeFailures int
	readOnlyProbeInterval int
	// §8.6 local chain-head anchoring.
	auditLogPath        string
	auditSigningKeyPath string
	auditAnchorInterval int
	// auditSchema is the §8.6 PODIUM_AUDIT_SCHEMA setting: 0 when unset and
	// audit.SchemaVersion2 when set to 2. auditSchemaErr refuses any other
	// value with config.invalid.
	auditSchema    int
	auditSchemaErr error
	// notificationSMTPTLS is the §13.12 PODIUM_NOTIFICATION_SMTP_TLS mode of
	// the email notification provider. notificationSMTPTLSErr refuses a
	// value that names neither mode with config.invalid.
	notificationSMTPTLS    notification.SMTPTLSMode
	notificationSMTPTLSErr error
	// cryptoProfile is the §13.12 PODIUM_CRYPTO_PROFILE and
	// PODIUM_CRYPTO_EXCEPTIONS of the process. cryptoProfileErr refuses a
	// value the two settings do not admit with config.invalid.
	cryptoProfile    cryptoprofile.Settings
	cryptoProfileErr error
	// §8.6 audit-integrity verification. auditVerifyInterval > 0 enables a
	// goroutine that re-verifies the hash chain on a cadence and records an
	// audit.gap_detected event on any break ("Detection of gaps is
	// automated and alerted").
	auditVerifyInterval int
	// §8.4 audit-event retention enforcement.
	auditRetentionInterval   int
	auditRetentionMaxAgeDays int
	// §8.4 optional per-event-type sampling keep-rates (e.g.
	// domain.loaded -> 0.1). Empty disables sampling (every event kept).
	auditSampleRates map[audit.EventType]float64
	// §8.4 store retention sweeps. storeRetentionInterval > 0 enables a
	// goroutine that purges deprecated artifact versions and expired
	// soft-deleted layers on a cadence; it defaults to one day so the
	// windows are enforced out of the box (set the interval to 0 to
	// disable). The day windows default to the §8.4 table (90 days for
	// deprecated versions, 30 days for the owner-unregistered-layer recovery
	// window).
	storeRetentionInterval  int
	deprecatedRetentionDays int
	layerRecoveryDays       int
	// §8.2 query-text PII scrub config. Default-on (Enabled nil); sourced
	// from PODIUM_PII_REDACTION and registry.yaml's pii_redaction block.
	piiRedaction audit.PIIRedactionConfig
	// §4.7.8 and §13.12 deployment defaults for the search QPS and
	// materialization rate limits; a tenant whose own value is zero takes
	// them, and 0 sets no deployment default.
	searchQPSLimit       int
	materializeRateLimit int
	// §4.7.8 audit-volume quota: the per-tenant maximum number of audit
	// events per UTC day. When exceeded, new auditable writes (reingest /
	// inbound webhook) are refused with quota.audit_volume_exceeded. This is
	// the §4.7.8 and §13.12 deployment default, which applies to a tenant
	// whose own audit_volume_per_day is zero. 0 sets no deployment default,
	// and a tenant's positive value is still enforced.
	auditVolumePerDay int64
	// §4.7.2 vector-outbox drain worker tuning (external backends only).
	vectorOutboxInterval int // poll interval seconds (default 5)
	vectorOutboxBatch    int // rows drained per pass (default 50)
	vectorOutboxLagDepth int // depth that trips vector.outbox_lagging (default 100)
	vectorOutboxLagAge   int // oldest-row age seconds that trips it (default 300)
	vectorRekeyTimeout   int // seconds one re-key drain entry may take (default 30)
	// §4.7 / §13.12 PODIUM_VECTOR_SEARCH_MAX_ROWS: the most vector rows one
	// search reads while it widens its window (default 1000).
	vectorSearchMaxRows int
	// §13.10 standalone bootstrap layer path. When non-empty,
	// Run() opens the filesystem registry at the path, ingests
	// every resolved layer, and persists a store.LayerConfig per
	// layer so the §7.3.1 layer endpoints see them.
	layerPath string
	// §13.1.1 evaluation-stack bootstrap admins. Comma- or
	// space-separated user IDs seeded as tenant admins at boot, so the
	// docker-compose evaluation stack arrives at a state where an admin
	// exists (the "creates the first tenant and admin user, configurable
	// via env vars" responsibility of the bootstrap step). Sourced from
	// PODIUM_BOOTSTRAP_ADMINS. Idempotent: re-seeding an existing grant is
	// a no-op.
	bootstrapAdmins []string
	// §4.6 declarative admin-defined layer list from registry.yaml's
	// `layers:` block. Each entry is seeded as a store.LayerConfig at
	// startup; local sources are also ingested. Config-file-only.
	declaredLayers []yamlLayerEntry
	// §4.7.2 org-level freeze windows from registry.yaml's `freeze_windows:`
	// block. Enforced on the §7.3.1 manual reingest and inbound-webhook
	// ingest paths; an active window rejects with ingest.frozen unless the
	// manual reingest passes break-glass. Config-file-only.
	freezeWindows []ingest.FreezeWindow
	// §13.12 / §4.5.5 tenant-scope discovery rendering defaults from
	// registry.yaml's `discovery:` block. Applied to the registry as
	// core.DiscoveryDefaults; config-file-only.
	discovery yamlDiscovery
	// §4.5.5 allow_per_domain_overrides gate. nil leaves the default
	// (true); a tenant sets it false to disable per-domain DOMAIN.md
	// discovery overrides registry-wide and have lint warn on them.
	allowPerDomainOverrides *bool
	// §3.5 expose_scope_preview tenant gate. nil leaves the default
	// (true); a tenant sets it false so GET /v1/scope/preview answers
	// 403 config.scope_preview_disabled. Sourced from PODIUM_EXPOSE_SCOPE_PREVIEW
	// or registry.yaml's tenant.expose_scope_preview.
	exposeScopePreview *bool
	// fileKeys maps the name `podium config show --server` prints for a
	// setting to the registry.yaml key whose value applyYAML applied to it.
	// Settings reports such a value's source as that key. Spec: §13.12.
	fileKeys map[string]string
}

// discoveryDefaults converts the parsed registry.yaml discovery block
// into the core tenant-default knobs.
func (c *Config) discoveryDefaults() core.DiscoveryDefaults {
	return core.DiscoveryDefaults{
		MaxDepth:              c.discovery.MaxDepth,
		NotableCount:          c.discovery.NotableCount,
		FoldBelowArtifacts:    c.discovery.FoldBelowArtifacts,
		TargetResponseTokens:  c.discovery.TargetResponseTokens,
		FoldPassthroughChains: c.discovery.FoldPassthroughChains,
	}
}

// allowPerDomain resolves the §4.5.5 allow_per_domain_overrides gate,
// defaulting to true when the tenant did not set it.
func (c *Config) allowPerDomain() bool {
	return c.allowPerDomainOverrides == nil || *c.allowPerDomainOverrides
}

// Setting names one resolved field together with the env var (or
// fallback) it came from. `podium config show` consumes this.
type Setting struct {
	Name   string
	Value  string
	Source string
}

// Settings returns a deterministic view of the resolved configuration with
// the source of each value: the environment variable that set it,
// "registry.yaml:<key>" when the file set it, or "default". Secrets are
// redacted.
//
// Spec: §13.12
func (c *Config) Settings() []Setting {
	source := c.settingSource
	redact := func(s string) string {
		if s == "" {
			return ""
		}
		return "<redacted>"
	}
	return append([]Setting{
		{"bind", c.bind, source("bind", "PODIUM_BIND")},
		{"public_mode", boolStr(c.publicMode), source("public_mode", "PODIUM_PUBLIC_MODE")},
		{"allow_public_bind", boolStr(c.allowPublicBind), source("allow_public_bind", "PODIUM_ALLOW_PUBLIC_BIND")},
		{"allow_identity_provider_removal", boolStr(c.allowIdentityProviderRemoval), source("allow_identity_provider_removal", "PODIUM_ALLOW_IDENTITY_PROVIDER_REMOVAL")},
		{"identity_provider", c.identityProvider, source("identity_provider", "PODIUM_IDENTITY_PROVIDER")},
		{"oauth_audience", strings.Join(c.oauthAudiences, ","), source("oauth_audience", "PODIUM_OAUTH_AUDIENCE")},
		{"identity_provider.authorization_endpoint", c.oauthAuthorizationEndpoint, source("identity_provider.authorization_endpoint", "PODIUM_OAUTH_AUTHORIZATION_ENDPOINT")},
		{"identity_provider.issuer", c.oauthIssuer, source("identity_provider.issuer", "PODIUM_OAUTH_ISSUER")},
		{"identity_provider.token_header", orDefault(c.oauthTokenHeader, defaultTokenHeader), source("identity_provider.token_header", "PODIUM_OAUTH_TOKEN_HEADER")},
		{"identity_provider.subject_claim", orDefault(c.oauthSubjectClaim, identity.DefaultSubjectClaim), source("identity_provider.subject_claim", "PODIUM_OAUTH_SUBJECT_CLAIM")},
		{"identity_provider.groups_claim", orDefault(c.oauthGroupsClaim, identity.DefaultGroupsClaim), source("identity_provider.groups_claim", "PODIUM_OAUTH_GROUPS_CLAIM")},
		{"identity_provider.jwks_cache_ttl_seconds", intDisplay("PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS", intStr(c.effectiveJWKSCacheTTLSeconds())), source("identity_provider.jwks_cache_ttl_seconds", "PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS")},
		{jwksStaleGraceKey, c.jwksStaleGrace.display(), c.jwksStaleGrace.source},
		{"trusted_proxy_secret", redact(c.trustedProxySecret), source("trusted_proxy_secret", "PODIUM_TRUSTED_PROXY_SECRET")},
		{"operator_token", redact(c.operatorToken), source("operator_token", "PODIUM_OPERATOR_TOKEN")},
		{"multi_tenant", boolStr(c.multiTenant), source("multi_tenant", "PODIUM_MULTI_TENANT")},
		{"operator_admins", strings.Join(c.operatorAdmins, ","), source("operator_admins", "PODIUM_OPERATOR_ADMINS")},
		{"idp_group_mapping", idpGroupMappingStr(c.idpGroupMapping), source("idp_group_mapping", "PODIUM_IDP_GROUP_MAPPING")},
		{"identity_provider.accept_unverified_email", boolStr(c.acceptUnverifiedEmail), source("identity_provider.accept_unverified_email", "PODIUM_ACCEPT_UNVERIFIED_EMAIL")},
		{"identity_provider.expected_organization", c.expectedOrganization, source("identity_provider.expected_organization", "PODIUM_EXPECTED_ORGANIZATION")},
		{"idp_group_mapping_strict", boolStr(c.idpGroupMappingStrict), source("idp_group_mapping_strict", "PODIUM_IDP_GROUP_MAPPING_STRICT")},
		{"store.type", c.storeType, source("store.type", "PODIUM_REGISTRY_STORE")},
		{"store.sqlite_path", c.sqlitePath, source("store.sqlite_path", "PODIUM_SQLITE_PATH")},
		{"store.postgres_dsn", redact(c.postgresDSN), source("store.postgres_dsn", "PODIUM_POSTGRES_DSN")},
		{"object_store.type", c.objectStore, source("object_store.type", "PODIUM_OBJECT_STORE")},
		{"object_store.filesystem_root", c.filesystemRoot, source("object_store.filesystem_root", "PODIUM_FILESYSTEM_ROOT")},
		{"object_store.s3_endpoint", c.s3Endpoint, source("object_store.s3_endpoint", "PODIUM_S3_ENDPOINT")},
		{"object_store.s3_bucket", c.s3Bucket, source("object_store.s3_bucket", "PODIUM_S3_BUCKET")},
		{"object_store.s3_region", c.s3Region, source("object_store.s3_region", "PODIUM_S3_REGION")},
		{"object_store.s3_force_path_style", boolStr(c.s3ForcePathStyle), source("object_store.s3_force_path_style", "PODIUM_S3_FORCE_PATH_STYLE")},
		{"vector_backend", c.vectorBackend, c.embeddingSource("vector_backend", "PODIUM_VECTOR_BACKEND")},
		{"vector_backend.index", c.pineconeIndex, source("vector_backend.index", "PODIUM_PINECONE_INDEX")},
		{"vector_backend.namespace", c.pineconeNS, source("vector_backend.namespace", "PODIUM_PINECONE_NAMESPACE")},
		{"vector_backend.inference_model", c.vectorInferenceModel, source("vector_backend.inference_model", "PODIUM_PINECONE_INFERENCE_MODEL", "PODIUM_WEAVIATE_VECTORIZER", "PODIUM_QDRANT_INFERENCE_MODEL")},
		{"embedding_provider", c.embeddingProviderDisplay(), c.embeddingSource("embedding_provider", "PODIUM_EMBEDDING_PROVIDER")},
		{"embedding_model", c.effectiveEmbeddingModel(), c.embeddingModelSource()},
		{"layers.default_visibility", c.defaultLayerVisibility, source("layers.default_visibility", "PODIUM_DEFAULT_LAYER_VISIBILITY")},
		{"layers.max_user_layers", c.maxUserLayersDisplay(), source("layers.max_user_layers", "PODIUM_MAX_USER_LAYERS")},
		{"sandbox_profile.enforced", boolStr(c.enforceSandboxProfile), source("sandbox_profile.enforced", "PODIUM_ENFORCE_SANDBOX_PROFILE")},
		{"sandbox_profile.host_sandboxes", strings.Join(c.hostSandboxes, ","), source("sandbox_profile.host_sandboxes", "PODIUM_HOST_SANDBOXES")},
		{"layers.path", c.layerPath, source("layers.path", "PODIUM_LAYER_PATH")},
		{gitFetchTimeoutKey, c.gitFetch.display(), c.gitFetch.source},
		{"layers.trust_default", c.layerTrust.display(), c.layerTrust.source},
		{"layers.trust_requirements_file", c.bootstrapReqs.path, source("layers.trust_requirements_file", layerTrustRequirementsFileEnv)},
		{"layers.trust_floor", c.trustFloor.display(), c.trustFloor.origin()},
		{gitFetchDepthKey, c.gitFetchDepth.display(), c.gitFetchDepth.source},
		{"scim.max_body_bytes", c.scimMaxBody.display(), c.scimMaxBody.source},
		{"request.max_body_bytes", c.requestMaxBody.display(), c.requestMaxBody.source},
		{"shutdown.drain_delay", c.drainDelay.display(), c.drainDelay.source},
		{"shutdown.timeout", c.shutdown.display(), c.shutdown.source},
		{"replica_name", c.replicaName.display(), c.replicaName.source},
		{"session_pins.limit", c.sessionPins.limitDisplay(), c.sessionPins.limitSource},
		{"session_pins.idle_timeout", c.sessionPins.idleDisplay(), c.sessionPins.idleSource},
		{clientMinVersionsKey, c.clientFloor.minimumsDisplay(), c.clientFloor.minSource},
		{clientUpgradeMessageKey, c.clientFloor.messageDisplay(), c.clientFloor.msgSource},
		{"tenant.expose_scope_preview", boolStr(c.exposeScopePreview == nil || *c.exposeScopePreview), source("tenant.expose_scope_preview", "PODIUM_EXPOSE_SCOPE_PREVIEW")},
		{"read_only.probe_failures", intDisplay("PODIUM_READONLY_PROBE_FAILURES", intStr(c.readOnlyProbeFailures)), source("read_only.probe_failures", "PODIUM_READONLY_PROBE_FAILURES")},
		{"read_only.probe_interval_seconds", intDisplay("PODIUM_READONLY_PROBE_INTERVAL", intStr(c.readOnlyProbeInterval)), source("read_only.probe_interval_seconds", "PODIUM_READONLY_PROBE_INTERVAL")},
		{"openai_api_key", redact(c.openaiAPIKey), source("openai_api_key", "OPENAI_API_KEY")},
		{"voyage_api_key", redact(c.voyageAPIKey), source("voyage_api_key", "VOYAGE_API_KEY")},
		{"cohere_api_key", redact(c.cohereAPIKey), source("cohere_api_key", "COHERE_API_KEY")},
		{"ollama_url", c.ollamaURL, source("ollama_url", "PODIUM_OLLAMA_URL")},
		{"pii_redaction.enabled", boolStr(c.piiRedaction.Active()), source("pii_redaction.enabled", "PODIUM_PII_REDACTION")},
	}, append(append(append(c.usage.settings(), c.changeEvents.settings()...), c.auditVolume.settings()...), c.attestationSettings(source)...)...)
}

// settingName names the setting a value came from for a refusal message:
// the source settingSource reports, or env when the value is a default, so
// the message names the setting an operator would set.
//
// Spec: §13.12
func (c *Config) settingName(name, env string) string {
	if source := c.settingSource(name, env); source != "default" {
		return source
	}
	return env
}

// settingSource is the source `podium config show --server` prints for the
// setting it names: the registry.yaml key applyYAML applied to it, else the
// first of envs set to a non-empty value, else default. The file key is
// checked first because applyYAML replaces an environment value that left
// its field at the zero value, such as PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS=0,
// and the value shown is then the file's.
//
// Spec: §13.12
func (c *Config) settingSource(name string, envs ...string) string {
	if key, ok := c.fileKeys[name]; ok {
		return fileSource(key)
	}
	for _, env := range envs {
		if envValue(env) != "" {
			return env
		}
	}
	return "default"
}

// embeddingSource is the source of the vector backend and the embedding
// provider. PODIUM_NO_EMBEDDINGS sets both to none over every other source,
// and their variable set to the empty string is an explicit choice that
// keeps the per-mode default away, so it is the source of the empty value.
//
// Spec: §9.1, §13.12
func (c *Config) embeddingSource(name, env string) string {
	if isTrue(envValue("PODIUM_NO_EMBEDDINGS")) {
		return "PODIUM_NO_EMBEDDINGS"
	}
	if _, fromFile := c.fileKeys[name]; !fromFile {
		if _, set := os.LookupEnv(env); set {
			return env
		}
	}
	return c.settingSource(name, env)
}

// orDefault is s, or def when s is empty: the value a setting whose empty
// value selects a default takes effect with.
func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// effectiveJWKSCacheTTLSeconds is the §13.12 JWKS cache TTL the oidc-jwt
// verifier uses: a non-positive setting selects the default.
func (c *Config) effectiveJWKSCacheTTLSeconds() int {
	if c.oauthJWKSCacheTTLSeconds <= 0 {
		return int(identity.DefaultJWKSCacheTTL / time.Second)
	}
	return c.oauthJWKSCacheTTLSeconds
}

// maxUserLayersDisplay is the §7.3.1 deployment default cap on user-defined
// layers as it takes effect: 0 selects server.DefaultMaxUserLayers. A value
// that is not an integer of 0 or more refuses the start (§13.12), and the row
// shows it marked invalid.
//
// Spec: §13.12
func (c *Config) maxUserLayersDisplay() string {
	effective := intStr(c.maxUserLayers)
	if c.maxUserLayers == 0 {
		effective = intStr(server.DefaultMaxUserLayers)
	}
	return intDisplay("PODIUM_MAX_USER_LAYERS", effective)
}

// backendEmbeds reports whether the vector backend embeds the text itself:
// it self-embeds and no explicit embedding provider overrides it, so
// openVectorAndEmbedder builds no embedder.
//
// Spec: §9.1, §13.12
func (c *Config) backendEmbeds() bool {
	if !c.vectorSelfEmbeds() {
		return false
	}
	return !c.embeddingProviderExplicit || c.embeddingProvider == "" || c.embeddingProvider == "none"
}

// embeddingProviderDisplay is the embedding provider in effect. On a backend
// that embeds itself no provider is built, so the row says so instead of
// naming the per-mode default.
func (c *Config) embeddingProviderDisplay() string {
	if c.backendEmbeds() {
		return "none (vector backend embeds)"
	}
	return c.embeddingProvider
}

// builtinModelEnv names the per-provider model variable of each built-in
// embedding provider, which openEmbedder reads ahead of embedding_model.
var builtinModelEnv = map[string]string{
	"openai": "PODIUM_OPENAI_MODEL",
	"voyage": "PODIUM_VOYAGE_MODEL",
	"cohere": "PODIUM_COHERE_MODEL",
	"ollama": "PODIUM_OLLAMA_MODEL",
}

// effectiveEmbeddingModel is the model the registry embeds with: the
// backend's inference model when the backend embeds, else the selected
// built-in provider's per-provider variable, embedding_model, or the
// provider's own default. Another provider shows embedding_model as set.
//
// Spec: §13.12
func (c *Config) effectiveEmbeddingModel() string {
	if c.backendEmbeds() {
		return c.vectorInferenceModel
	}
	env, ok := builtinModelEnv[c.embeddingProvider]
	if !ok {
		return c.embeddingModel
	}
	m := c.embeddingModelFor(env)
	switch c.embeddingProvider {
	case "openai":
		return embedding.OpenAI{Model_: m}.Model()
	case "voyage":
		return embedding.Voyage{Model_: m}.Model()
	case "cohere":
		return embedding.Cohere{Model_: m}.Model()
	}
	return embedding.Ollama{Model_: m}.Model()
}

// embeddingModelSource is the source of effectiveEmbeddingModel: the
// per-provider variable when it is set, because it wins over the file key.
//
// Spec: §13.12
func (c *Config) embeddingModelSource() string {
	if c.backendEmbeds() {
		return c.settingSource("vector_backend.inference_model", "PODIUM_PINECONE_INFERENCE_MODEL", "PODIUM_WEAVIATE_VECTORIZER", "PODIUM_QDRANT_INFERENCE_MODEL")
	}
	if env, ok := builtinModelEnv[c.embeddingProvider]; ok && envValue(env) != "" {
		return env
	}
	return c.settingSource("embedding_model", "PODIUM_EMBEDDING_MODEL")
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func intStr(n int) string {
	return strconv.Itoa(n)
}

// idpGroupMappingStr renders the §6.3.1 group-mapping table for `config
// show`: the entry count, or "" when no mapping is configured. The raw
// claim→group pairs are not printed so the output stays compact.
func idpGroupMappingStr(m *identity.IdpGroupMapping) string {
	if m == nil || m.Empty() {
		return ""
	}
	return intStr(m.Len()) + " mappings"
}

func LoadConfig() *Config {
	c := &Config{
		bind:                 envDefault("PODIUM_BIND", "127.0.0.1:8080"),
		publicMode:           isTrue(envValue("PODIUM_PUBLIC_MODE")),
		allowPublicBind:      isTrue(envValue("PODIUM_ALLOW_PUBLIC_BIND")),
		webUI:                isTrue(envValue("PODIUM_WEB_UI")),
		webUIAllowPublicBind: isTrue(envValue("PODIUM_WEB_UI_ALLOW_PUBLIC_BIND")),
		// §6.3.4 browser acquisition flow. The two duration reads clamp
		// rather than reuse envInt, which passes a literal 0 through.
		webUIAuth:                       isTrue(envValue("PODIUM_WEB_UI_AUTH")),
		webUIAuthTransactionTTL:         envPositiveDuration("PODIUM_WEB_UI_AUTH_TRANSACTION_TTL", defaultWebUIAuthTransactionTTL),
		webUIOAuthClientID:              envValue("PODIUM_WEB_UI_OAUTH_CLIENT_ID"),
		webUIOAuthClientSecret:          envValue("PODIUM_WEB_UI_OAUTH_CLIENT_SECRET"),
		webUIRedirectURI:                envValue("PODIUM_WEB_UI_REDIRECT_URI"),
		webUIOAuthAuthorizationEndpoint: envValue("PODIUM_WEB_UI_OAUTH_AUTHORIZATION_ENDPOINT"),
		webUIOAuthTokenEndpoint:         envValue("PODIUM_WEB_UI_OAUTH_TOKEN_ENDPOINT"),
		webUIOAuthScopes:                envScopeSet("PODIUM_WEB_UI_OAUTH_SCOPES", defaultWebUIOAuthScopes),
		webUIOAuthExchangeTimeout:       envPositiveDuration("PODIUM_WEB_UI_OAUTH_EXCHANGE_TIMEOUT", defaultWebUIOAuthExchangeTimeout),
		migrationObjectReadTimeout:      envPositiveDuration("PODIUM_MIGRATION_OBJECT_READ_TIMEOUT", objectstore.DefaultReadTimeout),
		signMode:                        envValue("PODIUM_SIGN"),
		allowIdentityProviderRemoval:    isTrue(envValue("PODIUM_ALLOW_IDENTITY_PROVIDER_REMOVAL")),
		identityProvider:                envValue("PODIUM_IDENTITY_PROVIDER"),
		oauthAudiences:                  identity.NormalizeAudiences(splitCSVTrim(envValue("PODIUM_OAUTH_AUDIENCE"))),
		oauthAuthorizationEndpoint:      envValue("PODIUM_OAUTH_AUTHORIZATION_ENDPOINT"),
		oauthIssuer:                     envValue("PODIUM_OAUTH_ISSUER"),
		oauthTokenHeader:                envValue("PODIUM_OAUTH_TOKEN_HEADER"),
		oauthSubjectClaim:               envValue("PODIUM_OAUTH_SUBJECT_CLAIM"),
		oauthGroupsClaim:                envValue("PODIUM_OAUTH_GROUPS_CLAIM"),
		oauthJWKSCacheTTLSeconds:        envInt("PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS", 0),
		jwksStaleGrace:                  resolveJWKSStaleGrace(envValue(jwksStaleGraceEnv), ""), // applyYAML re-resolves a registry.yaml value
		trustedProxySecret:              envValue("PODIUM_TRUSTED_PROXY_SECRET"),
		operatorToken:                   envValue("PODIUM_OPERATOR_TOKEN"),
		metricsToken:                    envValue("PODIUM_METRICS_TOKEN"),
		metricsAddr:                     envValue("PODIUM_METRICS_ADDR"),
		acceptUnverifiedEmail:           isTrue(envValue("PODIUM_ACCEPT_UNVERIFIED_EMAIL")),
		expectedOrganization:            strings.TrimSpace(envValue("PODIUM_EXPECTED_ORGANIZATION")),
		multiTenant:                     isTrue(envValue("PODIUM_MULTI_TENANT")),
		operatorAdmins:                  parseBootstrapAdmins(envValue("PODIUM_OPERATOR_ADMINS")),
		storeType:                       envDefault("PODIUM_REGISTRY_STORE", "sqlite"),
		sqlitePath:                      envValue("PODIUM_SQLITE_PATH"),
		postgresDSN:                     envValue("PODIUM_POSTGRES_DSN"),
		objectStore:                     envDefault("PODIUM_OBJECT_STORE", "filesystem"),
		filesystemRoot:                  envValue("PODIUM_FILESYSTEM_ROOT"),
		publicURL:                       envValue("PODIUM_PUBLIC_URL"),
		s3Endpoint:                      envValue("PODIUM_S3_ENDPOINT"),
		// §13.12 marks PODIUM_S3_REGION required for s3; no implicit default
		// so a missing region is named by validate() rather than
		// silently replaced by us-east-1.
		s3Region:         envValue("PODIUM_S3_REGION"),
		s3Bucket:         envValue("PODIUM_S3_BUCKET"),
		s3AccessKey:      envValue("PODIUM_S3_ACCESS_KEY_ID"),
		s3SecretKey:      envValue("PODIUM_S3_SECRET_ACCESS_KEY"),
		s3ForcePathStyle: isTrue(envValue("PODIUM_S3_FORCE_PATH_STYLE")),
		// §4.7 vector + embedding.
		vectorBackend:        envValue("PODIUM_VECTOR_BACKEND"),
		embeddingProvider:    envValue("PODIUM_EMBEDDING_PROVIDER"),
		embeddingModel:       envValue("PODIUM_EMBEDDING_MODEL"),
		openaiAPIKey:         envValue("OPENAI_API_KEY"),
		openaiBaseURL:        envValue("PODIUM_OPENAI_BASE_URL"),
		openaiOrg:            envValue("PODIUM_OPENAI_ORG"),
		voyageAPIKey:         envValue("VOYAGE_API_KEY"),
		cohereAPIKey:         envValue("COHERE_API_KEY"),
		ollamaURL:            envDefault("PODIUM_OLLAMA_URL", "http://localhost:11434"),
		pgvectorDSN:          envFirst("PODIUM_PGVECTOR_DSN", "PODIUM_POSTGRES_DSN"),
		pgvectorSetupTimeout: envInt("PODIUM_PGVECTOR_SETUP_TIMEOUT_SECONDS", 60),
		pineconeKey:          envValue("PODIUM_PINECONE_API_KEY"),
		pineconeHost:         envValue("PODIUM_PINECONE_HOST"),
		pineconeIndex:        envValue("PODIUM_PINECONE_INDEX"),
		// §13.12 Pinecone control-plane override (test/private use).
		pineconeControlPlane: envValue("PODIUM_PINECONE_CONTROL_PLANE"),
		// Read raw here; the §13.12 "default" namespace fallback
		// is applied after applyYAML so env > registry.yaml > default holds.
		pineconeNS:  envValue("PODIUM_PINECONE_NAMESPACE"),
		weaviateURL: envValue("PODIUM_WEAVIATE_URL"),
		weaviateKey: envValue("PODIUM_WEAVIATE_API_KEY"),
		// §13.12 marks the collection required for weaviate-cloud/qdrant-cloud;
		// no implicit default so validate() names a missing one.
		weaviateColl: envValue("PODIUM_WEAVIATE_COLLECTION"),
		qdrantURL:    envValue("PODIUM_QDRANT_URL"),
		qdrantKey:    envValue("PODIUM_QDRANT_API_KEY"),
		qdrantColl:   envValue("PODIUM_QDRANT_COLLECTION"),
		// §7.3.1 / §13.12: an invalid value keeps its default and logs a
		// warning naming the variable, as the other PODIUM_LINT_* values do.
		semanticOverlap: lint.SemanticConfigFromEnv(envValue, log.Printf),
		usage:           usageConfigFromEnv(envValue),
		changeEvents:    changeEventConfigFromEnv(envValue),
		auditVolume:     auditVolumeConfigFromEnv(envValue),
		shutdown:        shutdownConfigFromEnv(envValue),
		replicaName:     replicaNameFromEnv(envValue),
		sessionPins:     sessionPinConfigFromEnv(envValue),
		// §13.12 self-embedding model (parsed/surfaced).
		vectorInferenceModel: envFirst("PODIUM_PINECONE_INFERENCE_MODEL", "PODIUM_WEAVIATE_VECTORIZER", "PODIUM_QDRANT_INFERENCE_MODEL"),
		// §4.6 + §13.2.1. The default visibility is resolved after applyYAML
		// (a standalone deployment defaults to public; see below).
		defaultLayerVisibility: envValue("PODIUM_DEFAULT_LAYER_VISIBILITY"),
		// §4.7.8/§7.3.1 deployment default for the user-defined-layer cap (0 selects 3).
		maxUserLayers: envInt("PODIUM_MAX_USER_LAYERS", 0),
		// §13.10 sandbox-profile ingest gate. Off unless flipped to
		// standard-mode behavior; hostSandboxes defaults to unrestricted.
		enforceSandboxProfile: isTrue(envValue("PODIUM_ENFORCE_SANDBOX_PROFILE")),
		hostSandboxes:         splitCSVTrim(envDefault("PODIUM_HOST_SANDBOXES", "unrestricted")),
		// §13.2.1 read-only probe. Sentinel -1 means "unset by env" so the
		// registry.yaml overlay and the spec defaults below can distinguish an
		// absent value from an explicit 0 (which disables the probe). The
		// failure threshold defaults to 3 and the interval to 5 s so the
		// documented automatic fallback runs out of the box.
		readOnlyProbeFailures: envInt("PODIUM_READONLY_PROBE_FAILURES", -1),
		readOnlyProbeInterval: envInt("PODIUM_READONLY_PROBE_INTERVAL", -1),
		// §8.6 audit anchoring.
		auditLogPath:        envValue("PODIUM_AUDIT_LOG_PATH"),
		auditSigningKeyPath: envValue("PODIUM_AUDIT_SIGNING_KEY_PATH"),
		auditAnchorInterval: envInt("PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS", 0),
		// §8.6 audit-integrity verification. Defaults to one hour so gap
		// detection is automated out of the box; set
		// PODIUM_AUDIT_VERIFY_INTERVAL_SECONDS=0 to disable.
		auditVerifyInterval: envInt("PODIUM_AUDIT_VERIFY_INTERVAL_SECONDS", 3600),
		// §8.4 audit-event retention enforcement. The interval defaults to
		// one day so the §8.4 1-year metadata default applies out of the
		// box; set PODIUM_AUDIT_RETENTION_INTERVAL_SECONDS=0 to disable.
		auditRetentionInterval:   envInt("PODIUM_AUDIT_RETENTION_INTERVAL_SECONDS", 86400),
		auditRetentionMaxAgeDays: envInt("PODIUM_AUDIT_RETENTION_MAX_AGE_DAYS", 365),
		// §8.4 optional sampling, e.g. PODIUM_AUDIT_SAMPLE_RATES="domain.loaded=0.1".
		auditSampleRates: parseAuditSampleRates(envValue("PODIUM_AUDIT_SAMPLE_RATES")),
		// §8.4 store retention sweeps (deprecated-version + layer-recovery
		// purge). The interval defaults to one day so the §8.4 "90 days after
		// the deprecation flag is set" and "30 days" (owner-unregistered layer)
		// windows are enforced out of the box, matching the audit-retention
		// scheduler; set PODIUM_STORE_RETENTION_INTERVAL_SECONDS=0 to disable.
		storeRetentionInterval:  envInt("PODIUM_STORE_RETENTION_INTERVAL_SECONDS", 86400),
		deprecatedRetentionDays: envInt("PODIUM_DEPRECATED_RETENTION_DAYS", 90),
		layerRecoveryDays:       envInt("PODIUM_LAYER_RECOVERY_DAYS", 30),
		// §8.2 query-text scrub: default-on, disabled with PODIUM_PII_REDACTION=false.
		piiRedaction: audit.PIIRedactionConfig{Enabled: envBoolPtr("PODIUM_PII_REDACTION")},
		// §4.7.8 rate limits.
		searchQPSLimit:       envInt("PODIUM_QUOTA_SEARCH_QPS", 0),
		materializeRateLimit: envInt("PODIUM_QUOTA_MATERIALIZE_RATE", 0),
		auditVolumePerDay:    envInt64("PODIUM_QUOTA_AUDIT_VOLUME_PER_DAY", 0),
		vectorOutboxInterval: envInt("PODIUM_VECTOR_OUTBOX_INTERVAL_SECONDS", 5),
		vectorOutboxBatch:    envInt("PODIUM_VECTOR_OUTBOX_BATCH", 50),
		vectorOutboxLagDepth: envInt("PODIUM_VECTOR_OUTBOX_LAG_DEPTH", 100),
		vectorOutboxLagAge:   envInt("PODIUM_VECTOR_OUTBOX_LAG_AGE_SECONDS", 300),
		vectorRekeyTimeout:   envInt("PODIUM_VECTOR_REKEY_TIMEOUT_SECONDS", 30),
		vectorSearchMaxRows:  envInt("PODIUM_VECTOR_SEARCH_MAX_ROWS", core.DefaultVectorSearchMaxRows),

		// §13.10 standalone bootstrap layer path.
		layerPath: envValue("PODIUM_LAYER_PATH"),
		// §13.1.1 evaluation-stack bootstrap admins.
		bootstrapAdmins: parseBootstrapAdmins(envValue("PODIUM_BOOTSTRAP_ADMINS")),
		// §3.5 scope-preview tenant gate (nil = default true).
		exposeScopePreview: envBoolPtr("PODIUM_EXPOSE_SCOPE_PREVIEW"),
	}
	// §8.6, §13.12: PODIUM_AUDIT_SCHEMA is read as set, so a value with
	// surrounding white space is refused rather than read as 2.
	c.auditSchema, c.auditSchemaErr = audit.ParseSchemaSetting(os.Getenv("PODIUM_AUDIT_SCHEMA"))
	c.notificationSMTPTLS, c.notificationSMTPTLSErr = parseNotificationSMTPTLS()
	// §13.12 (Cryptography profile): an empty PODIUM_CRYPTO_PROFILE is
	// refused rather than read as unset, so the raw value is read.
	c.cryptoProfile, c.cryptoProfileErr = cryptoprofile.FromEnv(os.LookupEnv)
	// §13.10 ~/.podium/registry.yaml: load and overlay onto env-
	// derived defaults. Env values keep precedence per applyYAML. A file that
	// cannot be read or does not decode is carried to validate, which refuses
	// the start: starting on the defaults would drop the configured identity
	// provider, layers, and store settings (§13.12).
	fileGitFetchTimeout, fileGitFetchDepth := "", ""
	var fileSigstore yamlSigstore
	var fileTrustFloor, fileClientMinVersions yaml.Node
	fileClientUpgradeMessage := ""
	if y, err := readYAMLConfig(); err != nil {
		c.configFileErr = err
	} else {
		applyYAML(c, y)
		if y != nil {
			fileGitFetchTimeout = y.GitFetchTimeout
			fileGitFetchDepth = y.GitFetchDepth
			fileSigstore = y.Sigstore
			fileTrustFloor = y.TrustFloor
			fileClientMinVersions = y.ClientMinVersions
			fileClientUpgradeMessage = y.ClientUpgradeMessage
		}
	}
	c.clientFloor = resolveClientFloor(envValue, fileClientMinVersions, fileClientUpgradeMessage, builtinClientMinimums())
	c.gitFetch = resolveGitFetchTimeout(envValue(source.FetchTimeoutSetting), fileGitFetchTimeout)
	c.layerTrust = resolveLayerTrustDefault(envValue(layerTrustDefaultEnv))
	c.gitFetchDepth = resolveGitFetchDepth(envValue(source.FetchDepthSetting), fileGitFetchDepth)
	c.scimMaxBody = resolveSCIMMaxBody(envValue(scimMaxBodyEnv))
	c.requestMaxBody = resolveRequestMaxBody(envValue(requestMaxBodyEnv))
	// §4.7.11: the Sigstore instances and their root files, read now so a
	// root file that cannot be read refuses the start before any ingest. A
	// relative trusted_root resolves beside registry.yaml.
	c.attestation = resolveAttestation(envValue, fileSigstore, filepath.Dir(registryYAMLPath()), clock.Real{}.Now())
	c.bootstrapReqs = resolveBootstrapRequirements(envValue(layerTrustRequirementsFileEnv), c.trustInstanceKnown)
	// §4.7.11: the trust floor of a single-tenant registry, checked against
	// the instances resolved above.
	c.trustFloor = resolveTrustFloor(envValue(layerTrustFloorFileEnv), fileTrustFloor, c.multiTenant, c.trustInstanceKnown)
	// §13.12: the Pinecone namespace prefix defaults to "default"
	// when neither the env var nor registry.yaml set it.
	if c.pineconeNS == "" {
		c.pineconeNS = "default"
	}
	// §13.2.1: apply the spec defaults once env and registry.yaml
	// have had their say. A negative failure threshold means neither set it,
	// so the documented automatic fallback engages (probe every 5 s, flip
	// after three consecutive failures). An explicit 0 from env or yaml keeps
	// the probe disabled.
	if c.readOnlyProbeFailures < 0 {
		c.readOnlyProbeFailures = 3
	}
	// §13.12 / §13.10: the drain delay's default depends on the topology, and
	// registry.yaml can select the store, so it is resolved after the overlay.
	c.drainDelay = resolveDrainDelay(envValue(shutdownDrainDelayEnv), c.storeType != "postgres")
	if c.readOnlyProbeInterval <= 0 {
		c.readOnlyProbeInterval = 5
	}
	// §9.1 / §13.10: realize the per-deployment-mode defaults for the
	// RegistrySearchProvider and EmbeddingProvider rows. A zero-config standard
	// deployment defaults to pgvector + openai; a standalone deployment defaults
	// to sqlite-vec + ollama, the same SQLite file holding manifests and
	// vectors. Explicit env / registry.yaml values keep precedence. The operator
	// opts out to BM25-only with PODIUM_NO_EMBEDDINGS=true (the spec's
	// --no-embeddings fallback) or by setting either variable to "none".
	if isTrue(envValue("PODIUM_NO_EMBEDDINGS")) {
		c.vectorBackend, c.embeddingProvider = "none", "none"
	} else {
		standard := c.storeType == "postgres"
		// Apply the per-mode default only when the operator made no explicit
		// choice. An explicitly empty env var (§13.12: "Setting it to the
		// empty string disables embedding generation; search degrades to
		// BM25-only") and a registry.yaml value both count as explicit and
		// keep precedence over the default.
		if _, set := os.LookupEnv("PODIUM_VECTOR_BACKEND"); !set && c.vectorBackend == "" {
			if standard {
				c.vectorBackend = "pgvector"
			} else {
				c.vectorBackend = "sqlite-vec"
			}
		}
		_, embedSet := os.LookupEnv("PODIUM_EMBEDDING_PROVIDER")
		// §9.1 / §4.7: an explicit choice is the env var being set
		// (even to the empty string, which §13.12 reads as "disable embedding
		// generation") or a registry.yaml value (already merged into
		// c.embeddingProvider). Capture it before the per-mode default is
		// applied so a self-embedding backend can distinguish an operator
		// override from an inherited default.
		c.embeddingProviderExplicit = embedSet || c.embeddingProvider != ""
		if !embedSet && c.embeddingProvider == "" {
			if standard {
				c.embeddingProvider = "openai"
			} else {
				c.embeddingProvider = "ollama"
			}
		}
	}
	// §13.10 / §13.12: when no explicit default visibility was
	// supplied (env or registry.yaml), a standalone deployment (no identity
	// provider) defaults endpoint-registered layers to `public`, matching the
	// §13.10 standalone default; once an identity provider gates access, the
	// default is `private` so admin-defined layers do not leak by accident.
	if c.defaultLayerVisibility == "" {
		if !c.hasIdentityProvider() {
			c.defaultLayerVisibility = "public"
		} else {
			c.defaultLayerVisibility = "private"
		}
	}
	// §6.3.1 / §13.12 IdpGroupMapping: parse the registry-side group-mapping
	// table from PODIUM_IDP_GROUP_MAPPING ("oktaGroupOID=finance,..."). A
	// non-empty setting that does not resolve to a table is refused by
	// validate rather than dropped, because a table the registry ignored
	// would leave every §4.6 `groups:` filter evaluating raw claim values.
	// The guard tests the raw value rather than envValue, the one exception to
	// the white-space rule (§13.12): a whitespace-only setting reaches the parser,
	// resolves to an empty table, and is refused alongside a separators-only one.
	if spec := os.Getenv("PODIUM_IDP_GROUP_MAPPING"); spec != "" {
		m, err := identity.ParseIdpGroupMapping(spec)
		switch {
		case err != nil:
			c.idpGroupMappingErr = err
		case m.Empty():
			c.idpGroupMappingErr = fmt.Errorf("PODIUM_IDP_GROUP_MAPPING=%q resolves to no claim=group entry", spec)
		default:
			c.idpGroupMapping = m
		}
	}
	// §6.3.1 / §13.12: strict mode drops a claim value the table does not
	// map. With no table, strict mode would drop every group, so validate
	// refuses that combination instead of starting with groups: filters
	// that admit no token-carried membership.
	strict, strictErr := strictBool("PODIUM_IDP_GROUP_MAPPING_STRICT")
	c.idpGroupMappingStrict = strict
	switch {
	case strictErr != nil:
		// A misspelled value of this security setting is refused rather
		// than read as off, which would start the registry permissive. The
		// table's own refusal, when it has one, is reported first.
		if c.idpGroupMappingErr == nil {
			c.idpGroupMappingErr = strictErr
		}
	case !c.idpGroupMappingStrict:
	case c.idpGroupMapping != nil:
		c.idpGroupMapping = c.idpGroupMapping.WithStrict(true)
	case c.idpGroupMappingErr == nil:
		c.idpGroupMappingErr = errors.New("PODIUM_IDP_GROUP_MAPPING_STRICT is set but PODIUM_IDP_GROUP_MAPPING configures no claim=group table")
	}
	if c.sqlitePath == "" {
		home, err := os.UserHomeDir()
		if err == nil {
			c.sqlitePath = filepath.Join(home, ".podium", "standalone", "podium.db")
		}
	}
	if c.filesystemRoot == "" {
		home, err := os.UserHomeDir()
		if err == nil {
			c.filesystemRoot = filepath.Join(home, ".podium", "standalone", "objects")
		}
	}
	if v := envValue("PODIUM_PRESIGN_TTL_SECONDS"); v != "" {
		if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
			c.presignTTL = time.Duration(secs) * time.Second
		}
	}
	if c.presignTTL <= 0 {
		c.presignTTL = objectstore.DefaultPresignTTL
	}
	if c.publicURL == "" {
		c.publicURL = "http://" + c.bind
		c.publicURLFromBind = true
	}
	return c
}

// ConfigFileError reports why registry.yaml could not be read or decoded, or
// nil when it was read or is absent. `podium config show --server` prints it,
// because the settings it shows then come from the environment and defaults
// alone. The error names the file and line only.
//
// Spec: §13.12
func (c *Config) ConfigFileError() error { return c.configFileErr }

// SettingErrors reports the refusals validate returns for settings that
// Settings shows, such as a PODIUM_GIT_FETCH_TIMEOUT that is not a duration
// above zero or a PODIUM_GIT_FETCH_DEPTH outside its range. `podium config
// show --server` prints them, because Settings marks such a value invalid and
// the registry refuses to start with it.
//
// Spec: §13.12
func (c *Config) SettingErrors() []error {
	var errs []error
	for _, err := range []error{c.gitFetch.err, c.gitFetchDepth.err, c.jwksStaleGrace.err, c.scimMaxBody.err, c.requestMaxBody.err, c.shutdown.err, c.drainDelay.err, c.replicaName.err, c.sessionPins.limitErr, c.sessionPins.idleErr, c.auditSchemaErr, c.notificationSMTPTLSErr, c.cryptoProfileErr} {
		if err != nil {
			errs = append(errs, err)
		}
	}
	errs = append(errs, whiteSpaceErrors()...)
	errs = append(errs, numericEnvErrors()...)
	if c.layerTrust.err != nil {
		errs = append(errs, c.layerTrust.err)
	}
	if c.bootstrapReqs.err != nil {
		errs = append(errs, c.bootstrapReqs.err)
	}
	if c.trustFloor.err != nil {
		errs = append(errs, c.trustFloor.err)
	}
	if err := c.idpGroupMappingError(); err != nil {
		errs = append(errs, err)
	}
	if err := c.defaultLayerVisibilityError(); err != nil {
		errs = append(errs, err)
	}
	errs = append(errs, c.clientFloor.errs()...)
	errs = append(errs, c.usage.errs()...)
	errs = append(errs, c.changeEvents.errs()...)
	if c.auditVolume.setting.err != nil {
		errs = append(errs, c.auditVolume.setting.err)
	}
	return append(errs, c.attestation.errs...)
}

// defaultLayerVisibilityError is the config.invalid refusal of a default
// layer visibility off the list, or nil. validate returns it and
// SettingErrors reports it.
//
// §13.12: the default layer visibility is public, organization, or private.
// An earlier release also accepted users on the register path and stamped
// the registrant's subject on an admin-defined layer, where §4.6 matches it
// by email as well; any value off the list is refused so a stale setting is
// named rather than read as private.
//
// Spec: §13.12
func (c *Config) defaultLayerVisibilityError() error {
	switch c.defaultLayerVisibility {
	case "", "public", "organization", "private":
		return nil
	}
	return fmt.Errorf("config.invalid: PODIUM_DEFAULT_LAYER_VISIBILITY (default_layer_visibility) must be public, organization, or private, got %q", c.defaultLayerVisibility)
}

// idpGroupMappingError is the config.invalid_idp_group_mapping refusal of the
// group-mapping settings, or nil when they resolve. validate returns it and
// SettingErrors reports it, so `podium config show --server` warns about the
// setting the registry refuses to start with.
//
// Spec: §6.3.1, §13.12
func (c *Config) idpGroupMappingError() error {
	if c.idpGroupMappingErr == nil {
		return nil
	}
	return fmt.Errorf("config.invalid_idp_group_mapping: %w", c.idpGroupMappingErr)
}

// strictBool reads the boolean environment variable key, accepting the
// spellings isTrue accepts as on and false, 0, no, off, or an unset or empty
// value as off, without regard to letter case or surrounding white space. Any
// other value is an error naming the variable and the value.
func strictBool(key string) (bool, error) {
	v := envValue(key)
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1", "yes", "on":
		return true, nil
	case "", "false", "0", "no", "off":
		return false, nil
	}
	return false, fmt.Errorf("%s=%q is not a boolean; use true or false", key, v)
}

func (c *Config) validate() error {
	// §13.12: a registry.yaml that exists but cannot be read or decoded
	// refuses the start before any other check, because every value below
	// may have been meant to come from it.
	if c.configFileErr != nil {
		return c.configFileErr
	}
	// §13.12: a security variable of white space alone refuses the start
	// before any check reads it as unset, which would relax the setting.
	if errs := whiteSpaceErrors(); len(errs) > 0 {
		return errs[0]
	}
	// §13.12 (Cryptography profile): a profile or an exception entry the
	// settings do not admit refuses the start before any check reads them.
	if c.cryptoProfileErr != nil {
		return c.cryptoProfileErr
	}
	// §6.3 / §13.10: an unrecognized PODIUM_IDENTITY_PROVIDER refuses the
	// start ahead of the identity and bind checks below, each of which would
	// otherwise read the mistyped value as a configured provider.
	if err := identityProviderLabelGuard(c.identityProvider, c.identityProviderSource()); err != nil {
		return err
	}
	startup := server.StartupConfig{
		PublicMode:             c.publicMode,
		IdentityProvider:       c.identityProvider,
		IdentityProviderSource: c.identityProviderSource(),
		Bind:                   c.bind,
		AllowPublicBind:        c.allowPublicBind,
		WebUI:                  c.webUI,
		WebUIAllowPublicBind:   c.webUIAllowPublicBind,
		// §6.3.4: the browser flow's enablement key and the values C3's
		// startup guard validates against it.
		WebUIAuth:                       c.webUIAuth,
		WebUIAuthTransactionTTL:         c.webUIAuthTransactionTTL,
		WebUIOAuthClientID:              c.webUIOAuthClientID,
		WebUIOAuthClientSecret:          c.webUIOAuthClientSecret,
		WebUIRedirectURI:                c.webUIRedirectURI,
		WebUIOAuthAuthorizationEndpoint: c.webUIOAuthAuthorizationEndpoint,
		WebUIOAuthTokenEndpoint:         c.webUIOAuthTokenEndpoint,
		WebUIOAuthScopes:                c.webUIOAuthScopes,
		WebUIOAuthExchangeTimeout:       c.webUIOAuthExchangeTimeout,
		TrustedProxySecret:              c.trustedProxySecret,
		MultiTenant:                     c.multiTenant,
	}
	if err := startup.Validate(); err != nil {
		return err
	}
	// §6.3.1: a multi-tenant registry routes by verified identity, so refuse a
	// configuration with no verifier before any backend opens. The guard runs
	// after StartupConfig.Validate, so every refusal Validate returns keeps
	// precedence (§13.10).
	if err := multiTenantVerifierGuard(c.multiTenant, c.publicMode, c.identityProvider, c.identityProviderSource(), c.publicModeSource()); err != nil {
		return err
	}
	if err := expectedOrganizationGuard(c.multiTenant, c.expectedOrganization); err != nil {
		return err
	}
	// §13.10 signing: --sign / PODIUM_SIGN accepts "registry-key" and "none",
	// and an empty value resolves to "registry-key". Anything else is refused
	// at startup so a typo is named rather than silently read as a mode.
	switch c.signMode {
	case "", "registry-key", "none":
	default:
		return fmt.Errorf("config.invalid_sign_mode: PODIUM_SIGN must be registry-key or none, got %q", c.signMode)
	}
	if err := c.defaultLayerVisibilityError(); err != nil {
		return err
	}
	// §6.3.1 / §13.12: a non-empty PODIUM_IDP_GROUP_MAPPING that does not
	// resolve to a table, and a PODIUM_IDP_GROUP_MAPPING_STRICT that is
	// unrecognized or has no table, fail startup under every identity
	// provider.
	if err := c.idpGroupMappingError(); err != nil {
		return err
	}
	if c.storeType == "postgres" && c.postgresDSN == "" {
		return fmt.Errorf("PODIUM_POSTGRES_DSN is required when PODIUM_REGISTRY_STORE=postgres")
	}
	// §13.12: "The registry refuses to start when a backend is selected but
	// its required values are missing, naming the missing keys in the error."
	if missing := c.missingBackendValues(); len(missing) > 0 {
		return fmt.Errorf("missing required configuration for the selected backend(s): %s",
			strings.Join(missing, ", "))
	}
	if c.publicMode {
		if err := operatorTokenError(c.operatorToken); err != nil {
			return err
		}
	}
	if metricsEnabled() {
		if err := metricsSettingsError(c.metricsToken, c.metricsAddr); err != nil {
			return err
		}
	}
	if c.shutdown.err != nil {
		return c.shutdown.err
	}
	if c.drainDelay.err != nil {
		return c.drainDelay.err
	}
	if c.replicaName.err != nil {
		return c.replicaName.err
	}
	// §13.12: PODIUM_AUDIT_SCHEMA takes 2 or no value.
	if c.auditSchemaErr != nil {
		return c.auditSchemaErr
	}
	// §13.12: PODIUM_NOTIFICATION_SMTP_TLS takes opportunistic or required,
	// whichever notification provider is selected.
	if c.notificationSMTPTLSErr != nil {
		return c.notificationSMTPTLSErr
	}
	if c.sessionPins.limitErr != nil {
		return c.sessionPins.limitErr
	}
	if c.sessionPins.idleErr != nil {
		return c.sessionPins.idleErr
	}
	if c.usage.err != nil {
		return c.usage.err
	}
	if c.changeEvents.err != nil {
		return c.changeEvents.err
	}
	if c.auditVolume.setting.err != nil {
		return c.auditVolume.setting.err
	}
	if err := c.clientFloor.err(); err != nil {
		return err
	}
	if c.gitFetch.err != nil {
		return c.gitFetch.err
	}
	if c.gitFetchDepth.err != nil {
		return c.gitFetchDepth.err
	}
	// §13.12: a stale-JWKS grace outside 0 to 86400 refuses the start under
	// every provider rather than falling back to the default, which would
	// widen how long a withdrawn signing key keeps verifying.
	if c.jwksStaleGrace.err != nil {
		return c.jwksStaleGrace.err
	}
	if c.scimMaxBody.err != nil {
		return c.scimMaxBody.err
	}
	// §13.12: a request body limit that is not a positive integer refuses
	// the start, as the SCIM limit does.
	if c.requestMaxBody.err != nil {
		return c.requestMaxBody.err
	}
	// §13.12: an integer or duration variable that does not parse, or lies
	// outside its range, refuses the start rather than taking the default.
	if errs := numericEnvErrors(); len(errs) > 0 {
		return errs[0]
	}
	// §4.7.11: an unreadable root file, an invalid sigstore.instances entry,
	// and a refresh setting §13.12 does not admit refuse the start.
	if err := c.attestation.err(); err != nil {
		return err
	}
	// §4.7.11, §7.3.1: an invalid trust default and a declared layer whose
	// trust policy breaks a rule refuse the start with
	// config.invalid_layer_trust. The declared check runs after the instance
	// check above, because it reads the configured instances.
	if c.layerTrust.err != nil {
		return c.layerTrust.err
	}
	// §4.6, §7.3.1: a declared layer whose id breaks the layer ID rule
	// refuses the start with config.invalid.
	if err := c.declaredLayerIDErr(); err != nil {
		return err
	}
	if err := c.declaredLayerTrustErr(); err != nil {
		return err
	}
	if c.bootstrapReqs.err != nil {
		return c.bootstrapReqs.err
	}
	// §4.7.11, §13.12: a floor setting the registry cannot use, and a floor
	// setting on a multi-tenant registry, refuse the start.
	if c.trustFloor.err != nil {
		return c.trustFloor.err
	}
	return c.semanticOverlapGuard()
}

// operatorTokenError validates a public-mode registry's PODIUM_OPERATOR_TOKEN.
// The token has no effect outside public mode, so validate calls it only
// there. A short token is refused rather than accepted as a guessable secret,
// and its length is counted in characters, as the refusal states, so a value
// of a few multi-byte characters cannot pass on its byte count. No request
// header can carry whitespace or a control character, so a token holding one,
// such as the trailing newline a secret file often ends with, would match no
// request and refuse every write. An unset token is valid: public mode then
// refuses every operation the token admits.
//
// Spec: §13.12, §7.3.1
func operatorTokenError(token string) error {
	return sharedTokenError("PODIUM_OPERATOR_TOKEN", token)
}

// sharedTokenError applies the operator-token rules to the shared secret that
// the variable name carries: at least server.MinOperatorTokenLength characters
// and no whitespace or control character. An unset token is valid.
//
// Spec: §13.12, §13.8 (Protecting /metrics)
func sharedTokenError(name, token string) error {
	if token != "" && utf8.RuneCountInString(token) < server.MinOperatorTokenLength {
		return fmt.Errorf("config.invalid: %s must be at least %d characters", name, server.MinOperatorTokenLength)
	}
	if strings.IndexFunc(token, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return fmt.Errorf("config.invalid: %s must not contain whitespace or control characters", name)
	}
	return nil
}

// semanticOverlapGuard refuses a start that turns the §7.3.1 semantic overlap
// check on with no embedding source: an empty PODIUM_EMBEDDING_PROVIDER with a
// backend that does not self-embed. The check reads the vectors search
// writes, and that configuration writes none. "none", which
// PODIUM_NO_EMBEDDINGS selects, disables the provider the same way the empty
// string does, so it is refused on the same terms.
//
// Spec: §7.3.1, §13.12
func (c *Config) semanticOverlapGuard() error {
	if !c.semanticOverlap.Enabled || c.vectorSelfEmbeds() {
		return nil
	}
	if c.embeddingProvider != "" && c.embeddingProvider != "none" {
		return nil
	}
	return fmt.Errorf("config.invalid: PODIUM_LINT_SEMANTIC_OVERLAP=on needs an embedding source, but PODIUM_EMBEDDING_PROVIDER is %q and the vector backend does not self-embed; set PODIUM_EMBEDDING_PROVIDER, select a self-embedding backend, or set PODIUM_LINT_SEMANTIC_OVERLAP=off", c.embeddingProvider)
}

// missingBackendValues returns the env-var names that a selected backend
// requires but that resolved empty. §13.12 makes a configured-but-incomplete
// backend a hard startup error; the warn-and-disable path in Run
// is reserved for the explicit none/unset selection, for an unknown backend
// name, and for a fully-configured backend that is merely unreachable at
// runtime (search then degrades to BM25 per §13.12). An embedding provider
// set to the empty string is an intentional disable, not a selection, so it
// is not checked here.
func (c *Config) missingBackendValues() []string {
	var missing []string
	req := func(present bool, key string) {
		if !present {
			missing = append(missing, key)
		}
	}
	switch c.objectStore {
	case "s3":
		req(c.s3Bucket != "", "PODIUM_S3_BUCKET")
		// §13.12 marks the region required for s3.
		req(c.s3Region != "", "PODIUM_S3_REGION")
	}
	switch c.vectorBackend {
	case "pinecone":
		req(c.pineconeKey != "", "PODIUM_PINECONE_API_KEY")
		// The host is auto-resolved from the index name (§13.12), so either
		// the host or the index locates the backend.
		req(c.pineconeHost != "" || c.pineconeIndex != "", "PODIUM_PINECONE_INDEX")
	case "weaviate-cloud":
		req(c.weaviateURL != "", "PODIUM_WEAVIATE_URL")
		req(c.weaviateKey != "", "PODIUM_WEAVIATE_API_KEY")
		// §13.12 marks the collection required for weaviate-cloud.
		req(c.weaviateColl != "", "PODIUM_WEAVIATE_COLLECTION")
	case "qdrant-cloud":
		req(c.qdrantURL != "", "PODIUM_QDRANT_URL")
		req(c.qdrantKey != "", "PODIUM_QDRANT_API_KEY")
		// §13.12 marks the collection required for qdrant-cloud.
		req(c.qdrantColl != "", "PODIUM_QDRANT_COLLECTION")
	case "pgvector":
		req(c.pgvectorDSN != "", "PODIUM_PGVECTOR_DSN")
	}
	// §9.1 / §13.12: an embedder is built, and so its
	// per-provider API key is required, unless the selected backend genuinely
	// self-embeds. A storage-only backend (pgvector, sqlite-vec) cannot
	// self-embed even with a stray *_INFERENCE_MODEL set, so gate on
	// vectorSelfEmbeds() rather than on the inference-model string alone.
	// §9.1 / §4.7: even on a self-embedding backend, an explicit
	// EmbeddingProvider override is built and needs its key.
	if !c.vectorSelfEmbeds() || c.embeddingProviderExplicit {
		switch c.embeddingProvider {
		case "openai":
			req(c.openaiAPIKey != "", "OPENAI_API_KEY")
		case "voyage":
			req(c.voyageAPIKey != "", "VOYAGE_API_KEY")
		case "cohere":
			req(c.cohereAPIKey != "", "COHERE_API_KEY")
		}
	}
	return missing
}

// hasIdentityProvider reports whether the configuration names an identity
// provider. The empty value and "none" name none, and every decision that
// depends on it (the admin arm, the default layer visibility, the session
// posture, the start banner, and the unauthenticated re-embed) reads this
// predicate, as the loopback-bind refusal does.
//
// Spec: §13.10 (Loopback bind without an identity provider)
func (c *Config) hasIdentityProvider() bool {
	return server.ConfiguresIdentityProvider(c.identityProvider)
}

func (c *Config) modeBanner() string {
	if c.publicMode {
		return "public"
	}
	if c.hasIdentityProvider() {
		return c.identityProvider
	}
	return "standalone"
}

func openStore(c *Config) (store.Store, error) {
	switch c.storeType {
	case "sqlite":
		dir := filepath.Dir(c.sqlitePath)
		_ = os.MkdirAll(dir, 0o755)
		return store.OpenSQLite(c.sqlitePath)
	case "memory":
		// §13.12 lists only postgres | sqlite; `memory` is an undocumented
		// test affordance. Warn so an operator who selects it in a real
		// process knows it persists nothing.
		log.Printf("warning: PODIUM_REGISTRY_STORE=memory is a non-durable test backend; it persists nothing across restarts")
		return store.NewMemory(), nil
	case "postgres":
		return store.OpenPostgres(c.postgresDSN)
	}
	return nil, fmt.Errorf("unknown PODIUM_REGISTRY_STORE: %s", c.storeType)
}

// openObjectStoreOrNil opens the configured §7.2 object store, logging
// and returning nil when it is disabled or fails to open. The same
// instance backs the ingest-time resource upload, the load_artifact
// data plane, and the §13.9 readiness probe, so it is opened once in Run
// and threaded everywhere.
func openObjectStoreOrNil(c *Config) objectstore.Provider {
	objStore, err := openObjectStore(c)
	if err != nil {
		log.Printf("warning: object store disabled: %v", err)
		return nil
	}
	return objStore
}

// bootstrapOptions builds the base server options for the already-opened
// object store (nil when disabled). The store is opened in Run so the
// ingest-time resource upload and the §13.9 readiness probe share the
// same instance.
func bootstrapOptions(c *Config, objStore objectstore.Provider) []server.Option {
	out := []server.Option{}
	if c.publicMode {
		out = append(out, server.WithPublicMode(), server.WithOperatorToken(c.operatorToken))
	}
	out = append(out, server.WithUsageRetentionDays(c.usage.retentionDays),
		// §7.6: how often this replica reads the change-event log for the
		// events other replicas recorded.
		server.WithChangeEventPollInterval(c.changeEvents.pollInterval),
		// §7.2.1: every meta-tool and admin route reads its body under
		// PODIUM_REQUEST_MAX_BODY_BYTES; the SCIM receiver keeps its own.
		server.WithMaxRequestBodyBytes(c.requestMaxBody.bytes))
	// §4.7: a registry that configures no identity provider, or one in
	// §13.10 public mode, authenticates no caller, so no caller can hold
	// the per-tenant admin role and the re-embed endpoint would be
	// unreachable. In public mode authorizeOperatorPass then requires the
	// operator token, as the LayerEndpoint admin callback does.
	if c.publicMode || !c.hasIdentityProvider() {
		out = append(out, server.WithUnauthenticatedReembed())
	}
	if objStore != nil {
		out = append(out, server.WithObjectStore(objStore, c.publicURL, c.presignTTL))
	}
	return out
}

// vectorSelfEmbeds reports whether the selected vector backend embeds text
// server-side (§13.12): a cloud backend with an inference-model /
// vectorizer configured. The local backends (pgvector, sqlite-vec) cannot
// self-embed, so a stray inference model with one of those is ignored and
// the normal embedding-provider path applies.
func (c *Config) vectorSelfEmbeds() bool {
	if c.vectorInferenceModel == "" {
		return false
	}
	switch c.vectorBackend {
	case "pinecone", "weaviate-cloud", "qdrant-cloud":
		return true
	}
	return false
}

// embeddingSettings collects the resolved §9.1 EmbeddingProvider settings
// a registered custom provider may read. The map is wire-serializable per
// §9.3 so a future out-of-process provider receives the same inputs.
func (c *Config) embeddingSettings() map[string]string {
	return map[string]string{
		"model":      c.embeddingModel,
		"openai_key": c.openaiAPIKey,
		"voyage_key": c.voyageAPIKey,
		"cohere_key": c.cohereAPIKey,
		"ollama_url": c.ollamaURL,
	}
}

// vectorSettings collects the resolved §9.1 RegistrySearchProvider
// settings a registered custom backend may read. The map is wire-
// serializable per §9.3.
func (c *Config) vectorSettings() map[string]string {
	return map[string]string{
		"pgvector_dsn":    c.pgvectorDSN,
		"sqlite_path":     c.sqlitePath,
		"pinecone_key":    c.pineconeKey,
		"pinecone_host":   c.pineconeHost,
		"pinecone_index":  c.pineconeIndex,
		"namespace":       c.pineconeNS,
		"weaviate_url":    c.weaviateURL,
		"weaviate_key":    c.weaviateKey,
		"collection":      c.weaviateColl,
		"qdrant_url":      c.qdrantURL,
		"qdrant_key":      c.qdrantKey,
		"inference_model": c.vectorInferenceModel,
	}
}

// openVectorAndEmbedder returns the configured §4.7 hybrid-search
// pieces. Returns (nil, nil, nil) when vector search is disabled
// (operator left PODIUM_VECTOR_BACKEND unset / set to "none").
//
// §13.12: when the selected backend self-embeds, the embedding
// provider is optional; the backend is opened with no local dimension and a
// nil embedder is returned so the registry sends raw text on Put/Query.
//
// §9.1 / §4.7: an explicitly-configured EmbeddingProvider overrides
// the backend's hosted model even when the backend self-embeds. The embedder
// is built and the backend is opened at the embedder's dimension, so the
// core's override path (queryVector / upsertVector prefer a present embedder)
// embeds locally and writes vectors instead of sending raw text. A defaulted
// provider, or an explicit "none"/empty, is not an override and leaves the
// backend self-embedding.
func openVectorAndEmbedder(c *Config) (vector.Provider, embedding.Provider, error) {
	if c.vectorSelfEmbeds() {
		if c.embeddingProviderExplicit {
			emb, err := openEmbedder(c)
			if err != nil {
				return nil, nil, err
			}
			if emb != nil {
				v, err := openVectorBackend(c, emb.Dimensions())
				if err != nil {
					return nil, nil, err
				}
				return v, emb, nil
			}
		}
		v, err := openVectorBackend(c, 0)
		if err != nil {
			return nil, nil, err
		}
		return v, nil, nil
	}
	emb, err := openEmbedder(c)
	if err != nil {
		return nil, nil, err
	}
	if emb == nil {
		return nil, nil, nil
	}
	v, err := openVectorBackend(c, emb.Dimensions())
	if err != nil {
		return nil, nil, err
	}
	return v, emb, nil
}

// embeddingModelFor resolves the §13.12 model name for a built-in provider.
// The per-provider env var (e.g. PODIUM_OPENAI_MODEL) wins; otherwise it falls
// back to c.embeddingModel, which already carries the generic
// PODIUM_EMBEDDING_MODEL env var or the registry.yaml embedding_provider.model
// key. An empty result leaves the provider's hardcoded default model in force.
// spec: §13.12 (the config-file model: key takes effect for the
// built-in providers, not just the per-provider env vars).
func (c *Config) embeddingModelFor(perProviderEnv string) string {
	if v := envValue(perProviderEnv); v != "" {
		return v
	}
	return c.embeddingModel
}

// openEmbedder honors §13 per-provider model env vars
// (PODIUM_OPENAI_MODEL, PODIUM_VOYAGE_MODEL, PODIUM_COHERE_MODEL,
// PODIUM_OLLAMA_MODEL). The generic PODIUM_EMBEDDING_MODEL and the
// registry.yaml embedding_provider.model key (both captured in
// c.embeddingModel) act as a cross-provider fallback when the per-provider
// variable isn't set.
func openEmbedder(c *Config) (embedding.Provider, error) {
	// §9.1/§9.2: consult the process-global embedding.Default registry first
	// so a custom EmbeddingProvider imported into a source build (via
	// embedding.Default.Register) is selectable by PODIUM_EMBEDDING_PROVIDER
	// without editing this switch. The built-in providers fall through.
	if p, ok, err := embedding.Default.New(c.embeddingProvider, c.embeddingSettings()); err != nil {
		return nil, err
	} else if ok {
		return p, nil
	}
	switch c.embeddingProvider {
	case "", "none":
		return nil, nil
	case "openai":
		if c.openaiAPIKey == "" {
			return nil, fmt.Errorf("OPENAI_API_KEY required for openai embedder")
		}
		return embedding.OpenAI{
			APIKey:  c.openaiAPIKey,
			Model_:  c.embeddingModelFor("PODIUM_OPENAI_MODEL"),
			BaseURL: c.openaiBaseURL,
			Org:     c.openaiOrg,
		}, nil
	case "voyage":
		if c.voyageAPIKey == "" {
			return nil, fmt.Errorf("VOYAGE_API_KEY required for voyage embedder")
		}
		return embedding.Voyage{
			APIKey: c.voyageAPIKey,
			Model_: c.embeddingModelFor("PODIUM_VOYAGE_MODEL"),
		}, nil
	case "cohere":
		if c.cohereAPIKey == "" {
			return nil, fmt.Errorf("COHERE_API_KEY required for cohere embedder")
		}
		return embedding.Cohere{
			APIKey: c.cohereAPIKey,
			Model_: c.embeddingModelFor("PODIUM_COHERE_MODEL"),
		}, nil
	case "ollama":
		return embedding.Ollama{
			BaseURL: c.ollamaURL,
			Model_:  c.embeddingModelFor("PODIUM_OLLAMA_MODEL"),
		}, nil
	}
	return nil, fmt.Errorf("unknown PODIUM_EMBEDDING_PROVIDER: %s", c.embeddingProvider)
}

func openVectorBackend(c *Config, dim int) (vector.Provider, error) {
	// §9.1/§9.2: consult the process-global vector.Default registry first so
	// a custom RegistrySearchProvider imported into a source build (via
	// vector.Default.Register) is selectable by PODIUM_VECTOR_BACKEND without
	// editing this switch. The built-in backends fall through.
	if p, ok, err := vector.Default.New(c.vectorBackend, c.vectorSettings(), dim); err != nil {
		return nil, err
	} else if ok {
		return p, nil
	}
	if c.vectorBackend == "memory" {
		// §13.12 lists pgvector | sqlite-vec | pinecone | weaviate-cloud |
		// qdrant-cloud; `memory` is an undocumented test affordance. Warn so
		// an operator who selects it knows it persists nothing.
		log.Printf("warning: PODIUM_VECTOR_BACKEND=memory is a non-durable test backend; it persists nothing across restarts")
	}
	// §13.12 self-embedding leaves InferenceModel empty for
	// storage-only mode. The built-in backends are constructed by the shared
	// vector.OpenBuiltin factory so the overlay path (§6.4.1) selects the
	// same set the same way.
	return vector.OpenBuiltin(c.vectorBackend, c.backendConfig(), dim)
}

// backendConfig projects the resolved vector configuration into the shared
// vector.BackendConfig consumed by vector.OpenBuiltin.
func (c *Config) backendConfig() vector.BackendConfig {
	return vector.BackendConfig{
		PgVectorDSN:          c.pgvectorDSN,
		PgVectorSetupTimeout: time.Duration(c.pgvectorSetupTimeout) * time.Second,
		SQLitePath:           c.sqlitePath,
		PineconeKey:          c.pineconeKey,
		PineconeHost:         c.pineconeHost,
		PineconeIndex:        c.pineconeIndex,
		PineconeNS:           c.pineconeNS,
		PineconeControlPlane: c.pineconeControlPlane,
		WeaviateURL:          c.weaviateURL,
		WeaviateKey:          c.weaviateKey,
		WeaviateColl:         c.weaviateColl,
		QdrantURL:            c.qdrantURL,
		QdrantKey:            c.qdrantKey,
		QdrantColl:           c.qdrantColl,
		InferenceModel:       c.vectorInferenceModel,
	}
}

// openObjectStore returns the configured §13.10 object-storage
// backend, or (nil, nil) when the standalone deployment runs without
// one (resources stay inline regardless of size).
func openObjectStore(c *Config) (objectstore.Provider, error) {
	switch c.objectStore {
	case "", "filesystem":
		_ = os.MkdirAll(c.filesystemRoot, 0o755)
		return objectstore.Open(c.filesystemRoot)
	case "s3":
		if c.s3Bucket == "" {
			return nil, fmt.Errorf("PODIUM_S3_BUCKET is required when PODIUM_OBJECT_STORE=s3")
		}
		// §13.12: the endpoint is a URL; its scheme selects TLS (https on,
		// http off), and an unset endpoint defaults to AWS S3 over TLS.
		host, useSSL := objectstore.ParseS3Endpoint(c.s3Endpoint)
		return objectstore.NewS3(objectstore.S3Config{
			Endpoint:        host,
			Bucket:          c.s3Bucket,
			Region:          c.s3Region,
			AccessKeyID:     c.s3AccessKey,
			SecretAccessKey: c.s3SecretKey,
			UseSSL:          useSSL,
			ForcePathStyle:  c.s3ForcePathStyle,
		})
	case "none":
		return nil, nil
	}
	return nil, fmt.Errorf("unknown PODIUM_OBJECT_STORE: %s", c.objectStore)
}

func envDefault(key, def string) string {
	if v := envValue(key); v != "" {
		return v
	}
	return def
}

func isTrue(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "1", "yes", "on":
		return true
	}
	return false
}

// envBoolPtr reads a tri-state boolean env var: unset yields nil (leave
// the default), a truthy value yields &true, anything else yields &false.
func envBoolPtr(key string) *bool {
	v := envValue(key)
	if v == "" {
		return nil
	}
	b := isTrue(v)
	return &b
}
