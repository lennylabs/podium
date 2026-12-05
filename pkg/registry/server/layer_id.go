package server

import (
	"net/http"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/layer/layerid"
	"github.com/lennylabs/podium/pkg/store"
)

// layerIDConstraint is the details.constraint of a §7.3.1 refusal under the
// §4.6 layer ID rule.
const layerIDConstraint = "layer_id"

// refuseRegisteredID writes the §7.3.1 refusal of a register request whose
// id breaks the §4.6 layer ID rule and reports whether it refused. The
// message states the rule and carries no part of the ID.
//
// Spec: §7.3.1 (Layer IDs), §4.6 (Layer IDs)
func refuseRegisteredID(w http.ResponseWriter, id string) bool {
	if layerid.Valid(id) {
		return false
	}
	writeErrorDetails(w, http.StatusBadRequest, "registry.invalid_argument", layerid.Rule,
		map[string]any{"constraint": layerIDConstraint})
	return true
}

// refuseStoredInvalidID writes the §7.3.1 refusal of an update, reorder,
// reingest, or restore that names a stored layer whose ID breaks the §4.6
// layer ID rule, and reports whether it refused. A release before the rule
// stored such layers; the registry serves nothing from them, and unregister
// is the one write that takes them.
//
// Spec: §7.3.1 (Layer IDs), §4.6 (Stored layers whose ID breaks the rule)
func refuseStoredInvalidID(w http.ResponseWriter, cfg store.LayerConfig) bool {
	return refuseInvalidID(w, cfg, "the registry serves nothing from it, and podium layer unregister removes it")
}

// refuseRestoreInvalidID writes the §7.3.1 refusal of a restore of a
// soft-deleted layer whose ID breaks the §4.6 layer ID rule. The layer is
// already unregistered, so the message names what happens to it rather than
// the unregister.
//
// Spec: §7.3.1 (Layer IDs)
func refuseRestoreInvalidID(w http.ResponseWriter, cfg store.LayerConfig) bool {
	return refuseInvalidID(w, cfg, "a restore would return a layer the registry serves nothing from, and the layer is erased when its recovery window ends")
}

func refuseInvalidID(w http.ResponseWriter, cfg store.LayerConfig, consequence string) bool {
	if layerid.Valid(cfg.ID) {
		return false
	}
	writeErrorDetails(w, http.StatusBadRequest, "registry.invalid_argument",
		"the layer's ID breaks the layer ID rule ("+layerid.Rule+"); "+consequence,
		map[string]any{"constraint": layerIDConstraint})
	return true
}

// listedTo reports whether the §7.3.1 layer read returns cfg to the caller.
// A caller that reads the whole list sees every layer. A layer whose ID breaks
// the §4.6 rule is returned besides only to the owner of a user-defined layer,
// whatever its visibility admits, because the owner and a tenant admin are the
// callers who can unregister it. Every other layer is returned to the callers
// it is visible to under §4.6. The write refusals for a layer the caller
// cannot see read the same predicate.
//
// Spec: §7.3.1 (Layer read visibility), §4.6 (Stored layers whose ID breaks
// the rule)
func (e *LayerEndpoint) listedTo(r *http.Request, tenantID string, whole bool, caller layer.Identity, cfg store.LayerConfig) bool {
	if whole {
		return true
	}
	if !layerid.Valid(cfg.ID) {
		return cfg.UserDefined && caller.IsAuthenticated && caller.Sub != "" && caller.Sub == cfg.Owner
	}
	return e.callerSees(r.Context(), tenantID, caller, cfg)
}
