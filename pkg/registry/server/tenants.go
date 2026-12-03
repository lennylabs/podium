package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// This file serves the §7.3.3 tenant-management API under /v1/admin/tenants.
// Every endpoint is operator-authorized (§4.7.1 Operator role) and available
// only on a multi-tenant registry; the mutating endpoints are write endpoints
// under §13.2.1. The routes bypass per-request tenant routing (see
// withTenantRouting) so an operator reaches requireOperator regardless of the
// caller's organization value.

// tenantQuotaOut is the response quota with concrete values.
type tenantQuotaOut struct {
	StorageBytes      int64 `json:"storage_bytes"`
	SearchQPS         int   `json:"search_qps"`
	MaterializeRate   int   `json:"materialize_rate"`
	AuditVolumePerDay int64 `json:"audit_volume_per_day"`
	MaxUserLayers     int   `json:"max_user_layers"`
}

// tenantOut is the §7.3.3 tenant object every endpoint returns.
type tenantOut struct {
	ID                 string         `json:"id"`
	Name               string         `json:"name"`
	Quota              tenantQuotaOut `json:"quota"`
	ExposeScopePreview *bool          `json:"expose_scope_preview,omitempty"`
	Active             bool           `json:"active"`
	floorOut
}

// floorOut is the §4.7.11 tenant trust floor as the §7.3.3 tenant object
// and the §7.3.1 trust floor read report it. An empty mode is "", and an
// empty list is null, as the layer object reports trust_require_types.
type floorOut struct {
	TrustFloorMode         string                   `json:"trust_floor_mode"`
	TrustFloorRequireTypes []string                 `json:"trust_floor_require_types"`
	TrustFloorSigners      []store.TrustFloorSigner `json:"trust_floor_signers"`
}

// floorToWire returns f in the reported form. Clone turns an empty list
// into nil, which encodes as null.
//
// Spec: §7.3.3, §7.3.1 (Trust floor read)
func floorToWire(f store.TrustFloor) floorOut {
	floor := f.Clone()
	return floorOut{
		TrustFloorMode:         floor.Mode,
		TrustFloorRequireTypes: floor.RequireTypes,
		TrustFloorSigners:      floor.Signers,
	}
}

// tenantUpdateOut is the PATCH response: the tenant object, and when the
// body carried a floor member, the live layers whose trust policy is
// invalid under the merged record (§7.3.3).
type tenantUpdateOut struct {
	tenantOut
	InvalidLayers *[]core.InvalidTrustLayer `json:"invalid_layers,omitempty"`
}

func tenantToWire(t store.Tenant) tenantOut {
	return tenantOut{
		ID:   t.ID,
		Name: t.Name,
		Quota: tenantQuotaOut{
			StorageBytes:      t.Quota.StorageBytes,
			SearchQPS:         t.Quota.SearchQPS,
			MaterializeRate:   t.Quota.MaterializeRate,
			AuditVolumePerDay: t.Quota.AuditVolumePerDay,
			MaxUserLayers:     t.Quota.MaxUserLayers,
		},
		ExposeScopePreview: t.ExposeScopePreview,
		Active:             t.Active,
		floorOut:           floorToWire(t.TrustFloor),
	}
}

// tenantQuotaIn is the request-body quota. Each sub-field is nullable so an
// explicit 0 is distinguished from omission (§4.7.8 gives 0 a meaning).
type tenantQuotaIn struct {
	StorageBytes      *int64 `json:"storage_bytes"`
	SearchQPS         *int   `json:"search_qps"`
	MaterializeRate   *int   `json:"materialize_rate"`
	AuditVolumePerDay *int64 `json:"audit_volume_per_day"`
	MaxUserLayers     *int   `json:"max_user_layers"`
}

// applyTo overlays the present sub-fields onto q, preserving every omitted
// sub-field at its current value.
func (in tenantQuotaIn) applyTo(q store.Quota) store.Quota {
	if in.StorageBytes != nil {
		q.StorageBytes = *in.StorageBytes
	}
	if in.SearchQPS != nil {
		q.SearchQPS = *in.SearchQPS
	}
	if in.MaterializeRate != nil {
		q.MaterializeRate = *in.MaterializeRate
	}
	if in.AuditVolumePerDay != nil {
		q.AuditVolumePerDay = *in.AuditVolumePerDay
	}
	if in.MaxUserLayers != nil {
		q.MaxUserLayers = *in.MaxUserLayers
	}
	return q
}

// errOperatorUnevaluable is the refusal requireOperator returns when the
// operator check itself fails. Its message is fixed because the caller writes
// it to the client, and the store error can name the database host or a
// schema.
//
// Spec: §6.10 (Internal failures)
var errOperatorUnevaluable = errors.New("operator authorization could not be evaluated")

// requireOperator enforces the §4.7.1 instance operator role on the caller. A
// check that cannot be evaluated denies the request: the store error is
// logged and the caller receives errOperatorUnevaluable.
func (s *Server) requireOperator(r *http.Request) error {
	id := s.identity(r)
	if err := s.core.OperatorAuthorize(r.Context(), id); err != nil {
		if errors.Is(err, core.ErrForbidden) {
			return err
		}
		log.Printf("operator authorization for %q: %q", id.Sub, err.Error())
		return errOperatorUnevaluable
	}
	return nil
}

// tenantAdminGate runs the §7.3.3 preamble shared by every tenant-management
// endpoint: it rejects when the registry is not multi-tenant
// (registry.tenant_management_unavailable, regardless of operator
// authorization, §4.7.1), then requires operator authorization. It returns
// false and writes the error when the request must not proceed.
func (s *Server) tenantAdminGate(w http.ResponseWriter, r *http.Request) bool {
	if s.tenantRouter == nil {
		writeError(w, http.StatusNotFound, "registry.tenant_management_unavailable",
			"Tenant management requires a multi-tenant registry started with PODIUM_MULTI_TENANT.")
		return false
	}
	if err := s.requireOperator(r); err != nil {
		writeError(w, http.StatusForbidden, "auth.forbidden", err.Error())
		return false
	}
	return true
}

// handleTenantList serves GET /v1/admin/tenants (§7.3.3): the cross-org list,
// operator-only, available in read-only mode.
func (s *Server) handleTenantList(w http.ResponseWriter, r *http.Request) {
	if !s.tenantAdminGate(w, r) {
		return
	}
	tenants, err := s.core.ListTenants(r.Context())
	if err != nil {
		writeUnavailable(w, r, err)
		return
	}
	out := make([]tenantOut, 0, len(tenants))
	for _, t := range tenants {
		out = append(out, tenantToWire(t))
	}
	writeJSON(w, http.StatusOK, map[string]any{"tenants": out})
}

// handleTenantCreate serves POST /v1/admin/tenants (§7.3.3). Idempotent:
// re-creating an already-provisioned name returns 200 with the existing
// tenant; a new tenant returns 201.
func (s *Server) handleTenantCreate(w http.ResponseWriter, r *http.Request) {
	if !s.tenantAdminGate(w, r) {
		return
	}
	if rejectIfReadOnly(w, s.mode) {
		return
	}
	var body struct {
		Name               string         `json:"name"`
		Quota              *tenantQuotaIn `json:"quota"`
		ExposeScopePreview *bool          `json:"expose_scope_preview"`
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return
	}
	if strings.TrimSpace(body.Name) == "" {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", "name is required")
		return
	}
	// Spec: §7.3.3, §4.7.11 (Tenant trust floor) — the floor a create
	// carries meets the floor rules before anything is stored; a re-create
	// of a provisioned name changes no floor.
	if err := repeatedFloorMember(raw); err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return
	}
	fp, err := decodeFloorPatch(members)
	if err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return
	}
	floor := fp.applyTo(store.TrustFloor{})
	if err := s.checkFloor(floor); err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return
	}
	var quota store.Quota
	if body.Quota != nil {
		quota = body.Quota.applyTo(quota)
	}
	t, created, err := s.core.ProvisionTenant(r.Context(), body.Name, quota, body.ExposeScopePreview, floor)
	if err != nil {
		writeTenantCreateError(w, r, body.Name, err)
		return
	}
	status, action := http.StatusOK, "create_existing"
	if created {
		status, action = http.StatusCreated, "create"
	}
	// Spec: §8.1 — tenant.managed records no tenant (Decision 4 of proposal
	// 0051). withTenantRouting passes /v1/admin/tenants through unrouted, so
	// the shared label rule yields "" even when the operator's org names a
	// provisioned tenant.
	emitAuditEvent(s.auditSink, r, s.identity(r), audit.EventTenantManaged, t.ID,
		map[string]string{"action": action, "name": t.Name})
	writeJSON(w, status, tenantToWire(t))
}

// writeTenantCreateError maps a failed tenant creation to the §6.10 envelope.
// A creation that §13.4 refuses, because the tenant's key-migration parts
// must change the store, answers 409 config.layer_keys_migration_required with
// retryable: false, because a retry is refused the same way until an operator
// runs layer-keys migrate. Any other failure is 500 registry.unavailable.
//
// Spec: §7.3.3, §6.10, §13.4 (Key migrations)
func writeTenantCreateError(w http.ResponseWriter, r *http.Request, name string, err error) {
	var required *store.KeyMigrationRequiredError
	if !errors.As(err, &required) {
		writeUnavailable(w, r, err)
		return
	}
	writeError(w, http.StatusConflict, "config.layer_keys_migration_required", fmt.Sprintf(
		"the creation of tenant %q must run key-migration parts that change the store, which a tenant creation does not do, so it wrote no tenant; with the store backed up, run podium-server layer-keys migrate, or podium admin layer-keys migrate, and create the tenant again. Parts that must change: %s",
		name, required.PartList()))
}

// handleTenantUpdate serves PATCH /v1/admin/tenants/{id} (§7.3.3). It reads the
// current tenant and overlays only the supplied fields: a present key is
// applied (including expose_scope_preview: null, which clears the gate), an
// omitted key is preserved. It does not change the name.
//
// The write is conditional on the record the handler read, so a PATCH that
// carries no floor member cannot write back a floor another PATCH changed
// after the read. When the stored record changed, the handler reads it again
// and applies the body to it, up to tenantUpdateAttempts in all.
//
// Spec: §7.3.3, §4.7.11 (Tenant trust floor)
func (s *Server) handleTenantUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.tenantAdminGate(w, r) {
		return
	}
	if rejectIfReadOnly(w, s.mode) {
		return
	}
	id := r.PathValue("id")
	current, err := s.core.GetTenant(r.Context(), id)
	if err != nil {
		s.writeTenantLookupError(w, r, id, err)
		return
	}
	patch, err := decodeTenantPatch(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return
	}
	merged, current, ok := s.writeTenantPatch(w, r, id, current, patch)
	if !ok {
		return
	}
	// Spec: §8.1 — tenant.managed records no tenant (Decision 4 of proposal
	// 0051). withTenantRouting passes /v1/admin/tenants through unrouted, so
	// the shared label rule yields "" even when the operator's org names a
	// provisioned tenant.
	fields := map[string]string{"action": "update"}
	changed := floorEventFields(current.TrustFloor, merged.TrustFloor)
	for k, v := range changed {
		fields[k] = v
	}
	emitAuditEvent(s.auditSink, r, s.identity(r), audit.EventTenantManaged, id, fields)
	out := tenantUpdateOut{tenantOut: tenantToWire(merged)}
	if changed != nil && s.floorChanged != nil {
		// Spec: §4.7.11 (Re-evaluation) — the floor decides the mode an
		// empty trust_mode resolves to, so its change re-evaluates the
		// tenant's layers.
		s.floorChanged(r.Context(), id, s.identity(r).Sub)
	}
	if patch.floor.carried() || changed != nil {
		// Spec: §7.3.3 — a floor update lists the layers whose policy the
		// merged record makes invalid.
		invalid, err := s.core.InvalidTrustLayers(r.Context(), id)
		if err != nil {
			writeUnavailable(w, r, err)
			return
		}
		out.InvalidLayers = &invalid
	}
	writeJSON(w, http.StatusOK, out)
}

// tenantUpdateAttempts bounds the reads and conditional writes of one
// tenant PATCH.
const tenantUpdateAttempts = 5

// writeTenantPatch applies patch to current and writes the result only while
// the stored tenant still holds current, rereading and reapplying on a
// change. It returns the record written and the record the write was
// conditional on, or writes the refusal and reports false: 400 for a floor
// that breaks a rule, the lookup error for an unknown tenant or a failed
// store call, and 503 registry.unavailable when the record changed on every
// attempt, having stored nothing.
func (s *Server) writeTenantPatch(w http.ResponseWriter, r *http.Request, id string, current store.Tenant, patch tenantPatch) (store.Tenant, store.Tenant, bool) {
	for attempt := 1; ; attempt++ {
		merged := patch.applyTo(current)
		// Spec: §7.3.3, §4.7.11 (Tenant trust floor) — the merged floor meets
		// the floor rules before the record is written.
		if err := s.checkFloor(merged.TrustFloor); err != nil {
			writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
			return store.Tenant{}, store.Tenant{}, false
		}
		err := s.core.UpdateTenantIf(r.Context(), merged, current)
		switch {
		case err == nil:
			return merged, current, true
		case !errors.Is(err, store.ErrTenantChanged):
			s.writeTenantLookupError(w, r, id, err)
			return store.Tenant{}, store.Tenant{}, false
		case attempt == tenantUpdateAttempts:
			writeError(w, http.StatusServiceUnavailable, "registry.unavailable",
				fmt.Sprintf("tenant %s changed during each of %d attempts of this update; nothing was stored, so send it again", id, tenantUpdateAttempts))
			return store.Tenant{}, store.Tenant{}, false
		}
		if current, err = s.core.GetTenant(r.Context(), id); err != nil {
			s.writeTenantLookupError(w, r, id, err)
			return store.Tenant{}, store.Tenant{}, false
		}
	}
}

// tenantPatch is a decoded PATCH body: each member it carries, by presence.
type tenantPatch struct {
	quota  *tenantQuotaIn
	espSet bool
	esp    *bool
	active *bool
	floor  floorPatch
}

// decodeTenantPatch decodes a PATCH body into a presence map, so an omitted
// field is preserved while a present field (including
// expose_scope_preview: null) is applied, and refuses a repeated floor
// member.
func decodeTenantPatch(body io.Reader) (tenantPatch, error) {
	b, err := io.ReadAll(body)
	if err != nil {
		return tenantPatch{}, err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return tenantPatch{}, err
	}
	var p tenantPatch
	if q, ok := raw["quota"]; ok {
		var qin tenantQuotaIn
		if err := json.Unmarshal(q, &qin); err != nil {
			return tenantPatch{}, fmt.Errorf("quota: %w", err)
		}
		p.quota = &qin
	}
	if esp, ok := raw["expose_scope_preview"]; ok {
		if err := json.Unmarshal(esp, &p.esp); err != nil {
			return tenantPatch{}, fmt.Errorf("expose_scope_preview: %w", err)
		}
		p.espSet = true
	}
	if a, ok := raw["active"]; ok {
		var v bool
		if err := json.Unmarshal(a, &v); err != nil {
			return tenantPatch{}, fmt.Errorf("active: %w", err)
		}
		p.active = &v
	}
	if err := repeatedFloorMember(b); err != nil {
		return tenantPatch{}, err
	}
	if p.floor, err = decodeFloorPatch(raw); err != nil {
		return tenantPatch{}, err
	}
	return p, nil
}

// applyTo overlays the carried members onto t.
func (p tenantPatch) applyTo(t store.Tenant) store.Tenant {
	if p.quota != nil {
		t.Quota = p.quota.applyTo(t.Quota)
	}
	if p.espSet {
		t.ExposeScopePreview = p.esp
	}
	if p.active != nil {
		t.Active = *p.active
	}
	t.TrustFloor = p.floor.applyTo(t.TrustFloor.Clone())
	return t
}

// handleTenantDeactivate serves DELETE /v1/admin/tenants/{id} (§7.3.3). Soft:
// the tenant stops resolving while its data persists (§4.7.1).
func (s *Server) handleTenantDeactivate(w http.ResponseWriter, r *http.Request) {
	if !s.tenantAdminGate(w, r) {
		return
	}
	if rejectIfReadOnly(w, s.mode) {
		return
	}
	id := r.PathValue("id")
	if err := s.core.DeactivateTenant(r.Context(), id); err != nil {
		s.writeTenantLookupError(w, r, id, err)
		return
	}
	// Spec: §8.1 — tenant.managed records no tenant (Decision 4 of proposal
	// 0051). withTenantRouting passes /v1/admin/tenants through unrouted, so
	// the shared label rule yields "" even when the operator's org names a
	// provisioned tenant.
	emitAuditEvent(s.auditSink, r, s.identity(r), audit.EventTenantManaged, id,
		map[string]string{"action": "deactivate"})
	w.WriteHeader(http.StatusNoContent)
}

// writeTenantLookupError maps a store error from a tenant lookup or write to
// the §6.10 envelope: an unknown ID is 404 registry.tenant_not_found, anything
// else is 500 registry.unavailable.
func (s *Server) writeTenantLookupError(w http.ResponseWriter, r *http.Request, id string, err error) {
	if errors.Is(err, store.ErrTenantNotFound) {
		writeError(w, http.StatusNotFound, "registry.tenant_not_found", "no tenant with id "+id)
		return
	}
	writeUnavailable(w, r, err)
}
