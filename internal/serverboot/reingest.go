package serverboot

import (
	"context"
	"fmt"
	"time"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/layer/source"
	"github.com/lennylabs/podium/pkg/metrics"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
)

// buildReingestRunner returns the §7.3.1 ingest-pipeline driver the layer
// endpoint invokes for the manual reingest and inbound-webhook triggers. It
// resolves the layer's built-in source provider, threads the shared linter,
// resource uploader, event publisher, audit emitter, and the §4.7.2 freeze
// windows, and applies a break-glass grant when the manual reingest path
// supplies one.
func buildReingestRunner(
	st store.Store,
	srv *server.Server,
	cfg *Config,
	resourcePut ingest.ResourcePutFunc,
	auditSink audit.Sink,
	scrubber *audit.PIIScrubber,
	signer ingest.SignerFunc,
	mreg *metrics.Registry,
	auditMeter *server.AuditVolumeMeter,
	useVectorOutbox bool,
	collocatedVec collocatedVectorIngest,
) server.ReingestRunner {
	// Spec: §7.3.1 (Removed artifacts) — one set of cycle locks for the
	// process, shared by the manual reingest and the inbound-webhook trigger,
	// so the cycles of one layer never overlap here.
	cycleLocks := ingest.NewCycleLocks()
	return func(ctx context.Context, lc store.LayerConfig, bg *server.BreakGlass) (*ingest.Result, error) {
		// §4.7.8: refuse a new auditable write once the layer's tenant has
		// spent its daily audit-volume budget. The budget rolls over at the
		// UTC day boundary; reads still serve. The key is the stored layer's
		// tenant: the request's routed tenant on the manual trigger (§7.3.1
		// Tenant selection) and the tenant the URL names on the webhook
		// trigger, which in both cases is the key the emitter records that
		// tenant's events under.
		limit, err := auditVolumeLimit(ctx, st, cfg, lc.TenantID)
		if err != nil {
			countIngest(mreg, err)
			return nil, err
		}
		if !auditMeter.Allow(lc.TenantID, limit) {
			err := fmt.Errorf("%w: tenant %s exceeded its daily audit-volume budget", ingest.ErrAuditVolumeExceeded, lc.TenantID)
			countIngest(mreg, err)
			return nil, err
		}
		gitSource := source.Git{
			FetchTimeout: cfg.gitFetch.timeout,
			FetchDepth:   cfg.gitFetchDepth.depth,
		}
		caller := reingestCaller(ctx)
		opts := ingest.SourceIngestOptions{
			Linter:        ingestLinter(cfg.allowPerDomain()),
			PublishEvent:  srv.PublishEvent,
			ResourcePut:   resourcePut,
			CallerID:      caller,
			FreezeWindows: applyBreakGlass(cfg.freezeWindows, bg),
			// §13.10/§13.2.2: a public-mode deployment enforces the
			// sensitivity floor on the §7.3.1 manual-reingest / inbound-webhook
			// path too, matching the boot ingest paths, so a public reingest
			// cannot smuggle in medium/high artifacts.
			RejectAtOrAbove: publicSensitivityFloor(cfg),
			// §13.10 sandbox-profile ingest gate: PODIUM_ENFORCE_SANDBOX_PROFILE
			// refuses artifacts whose sandbox_profile the host cannot honor on
			// the manual-reingest / inbound-webhook path too.
			EnforceSandboxProfile:      cfg.enforceSandboxProfile,
			EnforceableSandboxProfiles: cfg.hostSandboxes,
			// §13.10/§4.7.9 ingest signing: nil leaves manifests unsigned.
			Signer: signer,
			// §4.7.2: an external vector backend commits a vector_pending row in
			// the same transaction as the manifest; the drain worker reconciles
			// the backend asynchronously so reingest never blocks on it.
			UseVectorOutbox: useVectorOutbox,
			// §4.7 collocated backend (pgvector, sqlite-vec): embed and store
			// each artifact and domain vector in the same reingest transaction so
			// a reingested layer stays semantically searchable. Nil for the
			// outbox / self-embed / no-vector cases.
			Embedder:           collocatedVec.Embedder,
			VectorPut:          collocatedVec.VectorPut,
			DomainVectorPut:    collocatedVec.DomainVectorPut,
			VectorDelete:       collocatedVec.VectorDelete,
			DomainVectorDelete: collocatedVec.DomainVectorDelete,
			// §7.3.1 semantic overlap, computed after the cycle's writes on a
			// collocated backend. Nil when the check is off or the backend is
			// managed, where the outbox write computes it.
			SemanticOverlap: collocatedVec.SemanticOverlap,
			CycleLocks:      cycleLocks,
			// §4.7.11: ingest verification, and the mark reset a manual
			// reingest carries.
			Attestation: cfg.ingestAttest,
			MarkReset:   server.MarkResetFromContext(ctx),
			// §7.3.1 (Removed artifacts): the cycle reads the source type of
			// the layer as its claim finds it, which a start on another
			// replica may have changed since lc was read.
			ProviderFor: func(sourceType string) (source.Provider, error) {
				return sourceProviderFor(sourceType, gitSource)
			},
		}
		if auditSink != nil {
			opts.AuditEmit = ingestAuditEmitter(ctx, auditSink, scrubber, caller, lc.TenantID)
		}
		// The provider is nil because ProviderFor resolves it from the layer as
		// the claim finds it; lc may predate a start that changed the source.
		res, err := ingest.SourceIngestWithOptions(ctx, st, nil, lc, opts)
		countIngest(mreg, err)
		return res, err
	}
}

// auditVolumeLimit resolves the daily audit-volume cap enforced against
// tenantID. A single-tenant registry reads no record and enforces the
// deployment default. A multi-tenant registry reads the tenant's record once
// per reingest, because the runner serves both the routed /v1/layers/reingest
// route and the inbound webhook, which carries no routed record, and both
// triggers resolve the limit the same way. Any read error, a missing record
// included, refuses the reingest.
//
// Spec: §4.7.8, §13.12
func auditVolumeLimit(ctx context.Context, st store.Store, cfg *Config, tenantID string) (int64, error) {
	if !cfg.multiTenant {
		return cfg.auditVolumePerDay, nil
	}
	t, err := st.GetTenant(ctx, tenantID)
	if err != nil {
		return 0, fmt.Errorf("audit volume: read tenant %s: %w", tenantID, err)
	}
	return server.EffectiveLimits(t.Quota, server.QuotaLimits{AuditVolumePerDay: cfg.auditVolumePerDay}).AuditVolumePerDay, nil
}

// countIngest records one §13.8 ingest outcome: a non-nil error increments
// podium_ingest_failure_total, otherwise podium_ingest_success_total. A nil
// metric registry (PODIUM_METRICS=false) makes it a no-op.
func countIngest(mreg *metrics.Registry, err error) {
	if mreg == nil {
		return
	}
	if err != nil {
		mreg.IncIngestFailure()
		return
	}
	mreg.IncIngestSuccess()
}

// sourceProviderFor returns the built-in §4.6 source provider for a layer's
// source type. An unknown type is an invalid config (the runner maps it to
// registry.invalid_argument). gitSource is the Git provider configured with
// the §13.12 PODIUM_GIT_FETCH_TIMEOUT deadline and PODIUM_GIT_FETCH_DEPTH
// starting depth of each call (§7.3.1 Git fetch).
func sourceProviderFor(sourceType string, gitSource source.Git) (source.Provider, error) {
	switch sourceType {
	case "git":
		return gitSource, nil
	case "local":
		return source.Local{}, nil
	default:
		return nil, fmt.Errorf("%w: unknown source type %q", source.ErrInvalidConfig, sourceType)
	}
}

// applyBreakGlass returns a copy of the configured freeze windows with the
// break-glass grant attached when the manual reingest path supplied one. The
// ingest pipeline validates the §4.7.2 dual-signoff (two distinct approvers,
// non-empty justification, ≤24h) before honoring the bypass; an invalid grant
// leaves the window in effect. The approvers are exactly the identities the
// request names: the caller who triggers the reingest is not counted, so the
// request names both approvers.
func applyBreakGlass(windows []ingest.FreezeWindow, bg *server.BreakGlass) []ingest.FreezeWindow {
	if len(windows) == 0 || bg == nil {
		return windows
	}
	approvers := bg.Approvers
	out := make([]ingest.FreezeWindow, len(windows))
	for i, w := range windows {
		w.BreakGlass = true
		w.Justification = bg.Justification
		w.Approvers = approvers
		w.GrantedAt = time.Now().UTC()
		out[i] = w
	}
	return out
}

// reingestCaller resolves the operator identity from the per-request audit
// metadata so emitted §8.1 events name who triggered the ingest. Empty when
// the request carries no identity (anonymous standalone).
func reingestCaller(ctx context.Context) string {
	if m, ok := server.AuditMetaFromContext(ctx); ok {
		return m.Email
	}
	return ""
}

// ingestAuditEmitter adapts the §8.3 sink to ingest.AuditEmitterFunc so the
// pipeline's §8.1 events (artifact.published, layer.ingested,
// layer.history_rewritten, freeze.break_glass) land in the audit log with the
// request's trace id and caller. Each event records tenant, the tenant that owns
// the ingested layer (§8.1). A nil scrubber disables query-text scrubbing.
func ingestAuditEmitter(ctx context.Context, sink audit.Sink, scrubber *audit.PIIScrubber, caller, tenant string) ingest.AuditEmitterFunc {
	traceID := ""
	if m, ok := server.AuditMetaFromContext(ctx); ok {
		traceID = m.TraceID
	}
	return func(eventType, target string, ctxFields map[string]string) {
		ev := audit.Event{
			Type:    audit.EventType(eventType),
			Caller:  caller,
			Target:  target,
			Context: ctxFields,
			TraceID: traceID,
			Tenant:  tenant,
		}
		ev = scrubber.ScrubEvent(ev)
		_ = sink.Append(ctx, ev)
	}
}
