package serverboot

import (
	"context"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
)

// auditEmitterFor adapts the §8.3 registry stream to the core.AuditEmitter so
// every meta-tool call surfaces in the audit log and every other destination
// of the stream. It carries the §8.1
// trace id and structured caller attributes (email, groups, public-mode
// network, and the public_mode flag) from the per-request audit metadata
// the server's identity middleware attached to the context, together with the
// §8.1 tenant label the middleware resolved and the §8.1 caller.client the
// middleware parsed from the X-Podium-Client header. A context with no
// metadata records no tenant and no client.
//
// Before each write it applies the two §8.2 redaction surfaces: manifest-
// declared field redaction (RedactFields keyed by the event's RedactKeys)
// and default-on query-text scrubbing (scrubber.ScrubEvent over the search
// query). A nil scrubber disables query-text scrubbing.
//
// The §8.4 sampler is consulted first: when an event type carries a
// configured keep-rate (e.g. domain.loaded at 10%), the emitter drops the
// event before it enters the hash chain. A nil sampler keeps every event.
func auditEmitterFor(sink audit.Sink, scrubber *audit.PIIScrubber, sampler *audit.Sampler) core.AuditEmitter {
	return func(ctx context.Context, e core.AuditEvent) {
		if !sampler.Keep(audit.EventType(e.Type)) {
			return
		}
		fields := e.Context
		if len(e.RedactKeys) > 0 {
			fields = audit.RedactFields(fields, e.RedactKeys)
		}
		ev := audit.Event{
			Type:           audit.EventType(e.Type),
			Caller:         e.Caller,
			Target:         e.Target,
			Context:        fields,
			ResolvedLayers: e.ResolvedLayers,
			ResultSize:     e.ResultSize,
		}
		ev = scrubber.ScrubEvent(ev)
		if m, ok := server.AuditMetaFromContext(ctx); ok {
			ev.TraceID = m.TraceID
			ev.PublicMode = m.PublicMode
			ev.Tenant = m.Tenant
			// caller.client is event metadata copied after the sampler
			// decision, so the §8.4 keep-rate stays keyed on the event type
			// alone and the client never influences what is kept.
			// Spec: §8.1
			ev.CallerClient = m.Client
			if m.PublicMode {
				ev.CallerNetwork = &audit.CallerNetwork{SourceIP: m.SourceIP, ForwardedUser: m.ForwardedUser}
			} else {
				ev.CallerEmail = m.Email
				ev.CallerGroups = m.Groups
			}
		}
		_ = sink.Append(ctx, ev)
	}
}

// wrapAuditVolume wraps next so every emitted audit event counts against the
// §4.7.8 daily audit-volume budget of the emitting request's tenant, which
// tenantOf resolves from the call's context. It records first, before the
// §8.4 sampler in next can drop the event, then delegates to next (which may
// be nil when no sink is configured, in which case the event is counted and
// dropped). A request that resolves to no tenant, which a multi-tenant
// registry binds to the never-provisioned multiTenantUnrouted, counts against
// none.
//
// Spec: §4.7.8
func wrapAuditVolume(meter *server.AuditVolumeMeter, tenantOf func(context.Context) string, next core.AuditEmitter) core.AuditEmitter {
	return func(ctx context.Context, e core.AuditEvent) {
		if t := tenantOf(ctx); t != multiTenantUnrouted {
			meter.Record(t)
		}
		if next != nil {
			next(ctx, e)
		}
	}
}

// auditVolumeSink counts every event appended through it against the §4.7.8
// daily audit-volume budget of the event's tenant, then appends it to the
// wrapped sink. The registry hands it to the paths that emit an event for a
// request outside the core emitter: the HTTP-boundary events (admin grants,
// tenant management, layer writes) and the ingest events of a reingest and of
// a trust policy or trust floor change. Those events carry their tenant in
// Tenant, which is empty for a request that resolves to no tenant, and an
// empty tenant counts against none. A refused append still counts, because
// the event was emitted.
//
// Spec: §4.7.8
type auditVolumeSink struct {
	audit.Sink
	meter *server.AuditVolumeMeter
}

// Append counts e against its tenant and appends it to the wrapped sink.
func (s auditVolumeSink) Append(ctx context.Context, e audit.Event) error {
	s.meter.Record(e.Tenant)
	return s.Sink.Append(ctx, e)
}

// countAuditVolume returns sink wrapped in an auditVolumeSink, or nil for a
// nil sink, so a path with no configured sink still emits nothing.
func countAuditVolume(sink audit.Sink, meter *server.AuditVolumeMeter) audit.Sink {
	if sink == nil {
		return nil
	}
	return auditVolumeSink{Sink: sink, meter: meter}
}
