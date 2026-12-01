package server

import (
	"context"
	"net"
	"net/http"
	"strings"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
)

// auditMetaKey is the context key under which per-request audit metadata
// (§8.1) is carried from the HTTP boundary to the audit emit path.
type auditMetaKey struct{}

// AuditMeta carries the per-request audit attributes the §8.1 caller-
// identity contract requires but that only exist at the HTTP boundary:
// the W3C trace id, the structured caller identity (email and groups for
// authenticated callers), and the public-mode network attributes (source
// IP and any upstream X-Forwarded-User), and the tenant whose audit stream
// the event belongs to (empty when the request resolves to no tenant). The serverboot audit adapter and
// the server's own write handlers read it from the request context to
// populate the persisted audit event.
//
// spec: §8.1 ("Caller identity in audit events"), §8.1 trace id.
type AuditMeta struct {
	TraceID       string
	Email         string
	Groups        []string
	PublicMode    bool
	SourceIP      string
	ForwardedUser string
	// Tenant is the §8.1 tenant label, resolved by auditTenant. It is empty
	// for an unrouted request on a multi-tenant registry and never holds the
	// podium:unrouted binding.
	Tenant string
	// Client is the §8.1 caller.client attribute parsed from the §7.2.2
	// X-Podium-Client header, or nil when the header is absent or ignored.
	// It is advisory and feeds no access decision.
	Client *audit.CallerClient
}

// auditTenant resolves the §8.1 tenant label for a request-scoped event. On a
// multi-tenant registry it is the §6.3.1-routed tenant, or "" when the request
// resolves to no provisioned tenant. On a single-tenant registry it is bound.
//
// On a multi-tenant registry, which WithTenantRouter marks on the Server and
// WithTenantRouting marks on the layer endpoint, the tenant comes from the
// §6.3.1 routing context. An unrouted request's bound value is the
// podium:unrouted no-data binding, which must never reach a record, so the
// multi-tenant arm ignores bound and a caller may pass a TenantFor result.
//
// Spec: §8.1, §6.3.1
func auditTenant(ctx context.Context, multiTenant bool, bound string) string {
	if !multiTenant {
		return bound
	}
	t, _ := core.TenantFromContext(ctx)
	return t
}

// withAuditMeta returns ctx carrying m so downstream emit paths can
// recover the request's trace id and caller attributes.
func withAuditMeta(ctx context.Context, m AuditMeta) context.Context {
	return context.WithValue(ctx, auditMetaKey{}, m)
}

// AuditMetaFromContext recovers the per-request audit metadata stored by
// the identity middleware. The boolean is false when no metadata was
// attached (for example a non-HTTP caller), in which case the audit event
// carries no trace id or structured caller attributes.
func AuditMetaFromContext(ctx context.Context) (AuditMeta, bool) {
	m, ok := ctx.Value(auditMetaKey{}).(AuditMeta)
	return m, ok
}

// auditMetaFrom builds the per-request audit metadata from the HTTP
// request and the resolved identity. The trace id is taken from a valid
// W3C `traceparent` header when present (§8.1 "W3C Trace Context") and
// otherwise generated so every request-scoped event carries one and both
// audit streams can share it. Email and groups come from the OAuth-token
// identity for authenticated callers; the source IP and X-Forwarded-User
// are captured for public-mode callers per §8.1. The self-reported client
// comes from the X-Podium-Client header for every caller; an absent,
// oversized, or malformed header yields no client and never fails the
// request.
//
// Spec: §7.2.2, §8.1
func auditMetaFrom(r *http.Request, id layer.Identity) AuditMeta {
	m := AuditMeta{
		TraceID:    traceIDFromRequest(r),
		PublicMode: id.IsPublic || !id.IsAuthenticated,
		Client:     audit.ParseClientHeader(r.Header.Get(audit.ClientHeader)),
	}
	if !m.PublicMode {
		m.Email = id.Email
		m.Groups = id.Groups
	} else {
		m.SourceIP = sourceIP(r)
		m.ForwardedUser = r.Header.Get("X-Forwarded-User")
	}
	return m
}

// traceIDFromRequest extracts the 16-byte trace-id from a W3C
// `traceparent` header (`version-traceid-spanid-flags`) when it is
// well-formed, otherwise takes a valid X-Podium-Trace-Id value, and
// otherwise mints a fresh random trace id. A request without a usable
// header still yields a stable id shared by every event emitted while
// serving it. The traceparent wins because it is the trace the request's
// spans belong to; X-Podium-Trace-Id is what the MCP server sends when it
// has no trace context, and it touches no span or sampling decision.
//
// Spec: §8.1
func traceIDFromRequest(r *http.Request) string {
	if tp := r.Header.Get("traceparent"); tp != "" {
		if id := parseTraceparent(tp); id != "" {
			return id
		}
	}
	if id := audit.ValidTraceID(r.Header.Get(audit.TraceIDHeader)); id != "" {
		return id
	}
	return audit.NewTraceID()
}

// parseTraceparent returns the trace-id field of a W3C traceparent header,
// or "" when the header is malformed or carries the all-zero invalid
// trace-id. Only the trace-id (the 32-hex second field) is used; spans are
// not modeled by the registry.
func parseTraceparent(tp string) string {
	parts := strings.Split(tp, "-")
	if len(parts) < 4 {
		return ""
	}
	return audit.ValidTraceID(parts[1])
}

// sourceIP returns the client IP from RemoteAddr, stripping the port.
func sourceIP(r *http.Request) string {
	if r.RemoteAddr == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// callerIdentityString renders the §8.1 caller identity string: the OAuth
// sub-claim for authenticated callers, or "system:public" for public-mode
// and anonymous callers (mirrors core.callerOf so the registry and server
// emit paths agree).
func callerIdentityString(id layer.Identity) string {
	if id.IsPublic || !id.IsAuthenticated || id.Sub == "" {
		return "system:public"
	}
	return id.Sub
}

// withAuditMetaMiddleware wraps next so every request carries the §8.1
// per-request audit metadata (the W3C trace id and the structured caller
// identity) in its context. The core read-event emitter and the HTTP
// write handlers recover it to populate the persisted audit event. It sits
// inside withTenantRouting, so the routed tenant is on the context when the
// §8.1 tenant label is resolved.
func (s *Server) withAuditMetaMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := auditMetaFrom(r, s.identity(r))
		m.Tenant = auditTenant(r.Context(), s.multiTenant, s.core.TenantFor(r.Context()))
		ctx := withAuditMeta(r.Context(), m)
		// Spec: §6.10 (Internal failures) — a log line written below the HTTP
		// boundary, such as a stored-row admission refusal or a SCIM store
		// failure, names the trace ID the response reports.
		ctx = audit.ContextWithTraceID(ctx, m.TraceID)
		// §8.7 usage counts record the request's client name, harness, and
		// purpose from the same advisory value.
		if m.Client != nil {
			ctx = core.ContextWithUsageClient(ctx, m.Client.Name, m.Client.Harness, m.Client.Purpose)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// emitAuditEvent writes one registry audit event to the §8.3 sink with the
// §8.1 caller-identity attributes attached. It reads the per-request audit
// metadata from the context when the identity middleware attached it and
// otherwise derives it from the request directly, so write handlers that
// are not behind the middleware still record a trace id and caller
// network. The §8.1 tenant label comes from the metadata, so a request with
// no attached metadata records no tenant. A nil sink is a no-op.
//
// Spec: §7.2.2, §8.1
func emitAuditEvent(sink audit.Sink, r *http.Request, id layer.Identity, typ audit.EventType, target string, fields map[string]string) {
	if sink == nil {
		return
	}
	m, ok := AuditMetaFromContext(r.Context())
	if !ok {
		m = auditMetaFrom(r, id)
	}
	ev := audit.Event{
		Type:         typ,
		TraceID:      m.TraceID,
		Caller:       callerIdentityString(id),
		Target:       target,
		Context:      fields,
		PublicMode:   m.PublicMode,
		Tenant:       m.Tenant,
		CallerClient: m.Client,
	}
	if m.PublicMode {
		ev.CallerNetwork = &audit.CallerNetwork{SourceIP: m.SourceIP, ForwardedUser: m.ForwardedUser}
	} else {
		ev.CallerEmail = m.Email
		ev.CallerGroups = m.Groups
	}
	_ = sink.Append(r.Context(), ev)
}
