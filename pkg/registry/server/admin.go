package server

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
)

// handleAdminGrants serves §4.7.2 admin-grant CRUD:
//
//	POST   /v1/admin/grants  body: {user_id}
//	DELETE /v1/admin/grants?user_id=...
//
// Both routes require an authenticated admin caller. The check
// runs through core.AdminAuthorize so public-mode and anonymous
// requests are rejected with auth.forbidden.
func (s *Server) handleAdminGrants(w http.ResponseWriter, r *http.Request) {
	if err := s.requireAdmin(r); err != nil {
		writeError(w, http.StatusForbidden, "auth.forbidden", err.Error())
		return
	}
	// spec: §13.2.1 — admin grants are a write endpoint, so they are
	// rejected in read-only mode with registry.read_only, consistent with
	// the other /v1 administrative write handlers. Both routes below mutate
	// the store, so the check runs before the method switch.
	if rejectIfReadOnly(w, s.mode) {
		return
	}
	switch r.Method {
	case http.MethodPost:
		var body struct {
			UserID string `json:"user_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
			return
		}
		if body.UserID == "" {
			writeError(w, http.StatusBadRequest, "registry.invalid_argument", "user_id is required")
			return
		}
		if err := s.core.GrantAdmin(r.Context(), body.UserID); err != nil {
			writeUnavailable(w, r, err)
			return
		}
		// spec §8.1: record admin.granted with the acting admin as caller,
		// the affected user as target, and the add action in context.
		// The tenant label is the one withAuditMetaMiddleware resolved
		// through auditTenant, so an unrouted request records none.
		emitAuditEvent(s.auditSink, r, s.identity(r), audit.EventAdminGranted, body.UserID,
			map[string]string{"action": "grant"})
		writeJSON(w, http.StatusCreated, map[string]string{"user_id": body.UserID})
	case http.MethodDelete:
		userID := r.URL.Query().Get("user_id")
		if userID == "" {
			writeError(w, http.StatusBadRequest, "registry.invalid_argument", "user_id is required")
			return
		}
		if err := s.core.RevokeAdmin(r.Context(), userID); err != nil {
			writeUnavailable(w, r, err)
			return
		}
		// spec §8.1: an admin grant being revoked emits admin.granted with
		// the revoke action recorded in context. The tenant label follows the
		// same auditTenant rule as the grant.
		emitAuditEvent(s.auditSink, r, s.identity(r), audit.EventAdminGranted, userID,
			map[string]string{"action": "revoke"})
		w.WriteHeader(http.StatusNoContent)
	default:
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
	}
}

// handleAdminShowEffective serves §4.6.1 GET /v1/admin/show-effective?user_id=...
// returning the per-layer visibility for the named target. Admin-
// only because the visibility config is itself sensitive.
func (s *Server) handleAdminShowEffective(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
		return
	}
	if err := s.requireAdmin(r); err != nil {
		writeError(w, http.StatusForbidden, "auth.forbidden", err.Error())
		return
	}
	userID := r.URL.Query().Get("user_id")
	if userID == "" {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", "user_id is required")
		return
	}
	groups := r.URL.Query()["group"]
	target := layer.Identity{
		Sub: userID, Groups: groups, IsAuthenticated: true,
	}
	rows, err := s.core.ShowEffective(r.Context(), target)
	// core.ShowEffective returns a nil error on every path today: a store
	// failure while reading the layer list falls back to the §4.6 fallback
	// list inside resolveLayers. The arm stays so that an error the core
	// starts returning reaches the client as an opaque 5xx.
	// TestInternalFailure_ShowEffectiveFallsBackWithoutTheStore pins the
	// fallback.
	if err != nil {
		writeUnavailable(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user_id": userID,
		"groups":  groups,
		"layers":  rows,
	})
}

// errAdminUnevaluable is the refusal requireAdmin returns when the admin
// check itself fails. Its message is fixed because the callers write the
// error to the client, and the underlying store error can name internal
// detail, such as the schema ID a multi-tenant registry derives for a request
// that resolves to no tenant.
var errAdminUnevaluable = errors.New("admin authorization could not be evaluated")

// requireAdmin enforces admin auth on the caller. Tests bypass via
// WithIdentityResolver; production wires the JWT-decoded identity. A check
// that cannot be evaluated denies the request: the store error is logged and
// the caller receives errAdminUnevaluable.
func (s *Server) requireAdmin(r *http.Request) error {
	id := s.identity(r)
	if err := s.core.AdminAuthorize(r.Context(), id); err != nil {
		if errors.Is(err, core.ErrForbidden) {
			return err
		}
		log.Printf("admin authorization for %q in tenant %q: %q", id.Sub, s.core.TenantFor(r.Context()), err.Error())
		return errAdminUnevaluable
	}
	return nil
}
