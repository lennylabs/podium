package server

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
)

// handleQuota serves §4.7.8 GET /v1/quota. Returns the configured
// tenant's limits plus current usage. Read-only and open to every caller,
// because quota visibility is informational, but the storage usage is the
// tenant's only for a tenant admin whose token carries no read scope: every
// other caller gets the usage of its own visible view, so the figure does not
// move when content lands in a layer the caller cannot see, and a scoped token
// learns nothing outside its scope. An admin check that cannot be evaluated
// reports the caller's own view. A usage read that fails answers 503
// registry.unavailable with a fixed message and the trace ID; the store error is logged rather
// than returned, because it can name the database host to an anonymous caller.
//
// The search QPS, materialization rate, and audit volume limits are the ones
// the limiter enforces against this request: the tenant record routing carried
// resolved against the deployment defaults, with no further store read. The
// storage and user-layer values are reported as stored.
//
// Spec: §4.7.8
func (s *Server) handleQuota(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
		return
	}
	id := s.identity(r)
	tenantWide := !layer.ParseScopes(id.Scopes).Active() && s.requireAdmin(r) == nil
	info, err := s.core.Quota(r.Context(), id, tenantWide)
	if errors.Is(err, core.ErrUnavailable) {
		writeInternalFailure(w, r, http.StatusServiceUnavailable, "registry.unavailable", "the registry could not read the tenant's usage",
			fmt.Errorf("quota: tenant %q: %w", s.core.TenantFor(r.Context()), err))
		return
	}
	if err != nil {
		s.writeCoreError(w, r, err)
		return
	}
	limits := info.Limits
	if s.quota != nil {
		eff := s.quota.Limits(tenantQuotaFrom(r.Context()))
		limits.SearchQPS = eff.SearchQPS
		limits.MaterializeRate = eff.MaterializeRate
		limits.AuditVolumePerDay = eff.AuditVolumePerDay
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tenant_id": info.TenantID,
		"limits":    limits,
		"usage": map[string]any{
			"storage_bytes": info.StorageBytes,
			"scope":         info.Scope,
		},
	})
}
