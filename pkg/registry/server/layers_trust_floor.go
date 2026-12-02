package server

import (
	"fmt"
	"net/http"

	"github.com/lennylabs/podium/pkg/layer"
)

// The values of the trust floor read's source member: the tenant object of
// a multi-tenant registry, and the deployment setting of a single-tenant one.
const (
	floorSourceTenant     = "tenant"
	floorSourceDeployment = "deployment"
)

// trustFloorOut is the §7.3.1 trust floor read response.
type trustFloorOut struct {
	Source string `json:"source"`
	floorOut
	LayersInvalidUnderFloor []floorInvalidLayer `json:"layers_invalid_under_floor"`
}

// floorInvalidLayer is one entry of layers_invalid_under_floor.
type floorInvalidLayer struct {
	ID       string              `json:"id"`
	Declared bool                `json:"declared"`
	Reasons  []layer.FloorReason `json:"reasons"`
}

// trustFloor handles GET /v1/layers/trust_floor. The refusals run in the
// order §7.3.1 fixes: a credential that fails verification, a request a
// multi-tenant registry routes to no tenant, and a caller outside the
// §4.7.2 admin arm, each before the floor or any layer is read. The read
// changes nothing, so a read-only registry serves it and it records no
// audit event.
//
// Every caller the admin arm admits reads the tenant's whole list under
// Layer read visibility (readsWholeList is true for it), so the response
// names no layer the list read withholds from that caller without a
// visibility filter of its own.
//
// Spec: §7.3.1 (Trust floor read, Tenant selection, Operator token in public mode)
func (e *LayerEndpoint) trustFloor(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument", "method not allowed: "+r.Method)
		return
	}
	if _, ok := e.verifiedCaller(w, r); !ok {
		return
	}
	tenantID, ok := e.requireTenant(w, r)
	if !ok {
		return
	}
	if !e.admitsAdminArm(r) {
		writeError(w, http.StatusForbidden, "auth.forbidden", "the trust floor read requires the tenant admin role")
		return
	}
	floor, err := e.trustFloors.Floor(r.Context(), tenantID)
	if err != nil {
		writeUnavailable(w, r, fmt.Errorf("read the trust floor of the tenant: %w", err))
		return
	}
	layers, err := e.store.ListLayerConfigs(r.Context(), tenantID)
	if err != nil {
		writeUnavailable(w, r, err)
		return
	}
	out := trustFloorOut{Source: floorSourceDeployment, floorOut: floorToWire(floor), LayersInvalidUnderFloor: []floorInvalidLayer{}}
	if e.multiTenant {
		out.Source = floorSourceTenant
	}
	for _, cfg := range layers {
		reasons := layer.FloorReasons(cfg, floor, e.trustInstances, e.trustDefault)
		if len(reasons) == 0 {
			continue
		}
		out.LayersInvalidUnderFloor = append(out.LayersInvalidUnderFloor,
			floorInvalidLayer{ID: cfg.ID, Declared: e.isDeclared(tenantID, cfg.ID), Reasons: reasons})
	}
	writeJSON(w, http.StatusOK, out)
}
