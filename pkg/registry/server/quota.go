package server

import "net/http"

// handleQuota serves §4.7.8 GET /v1/quota. Returns the configured
// tenant's limits plus current usage. Read-only and open to every caller,
// because quota visibility is informational, but the storage usage is the
// tenant's only for a tenant admin: every other caller gets the usage of its
// own visible view, so the figure does not move when content lands in a layer
// the caller cannot see. An admin check that cannot be evaluated reports the
// caller's own view.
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
	tenantWide := s.requireAdmin(r) == nil
	info, err := s.core.Quota(r.Context(), s.identity(r), tenantWide)
	if err != nil {
		writeError(w, http.StatusNotFound, "registry.not_found", err.Error())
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
