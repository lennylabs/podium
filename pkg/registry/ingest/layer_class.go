package ingest

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/store"
)

// layerClasses reads the tenant's layer rows, live and soft-deleted, and
// returns the IDs of the user-defined ones and of every stored one. A soft-deleted layer is included
// because its rows still hold their versions and a restore would serve them
// again. A layer with no stored row, such as one a test ingests without
// registering it, is in neither class here and is treated as admin-defined by
// the caller, which is the rule every layer followed before the §4.6 class
// rule. A failed read fails the cycle, because neither the collision check nor
// the takeover can be evaluated without it.
//
// Spec: §4.6 (Collisions)
func layerClasses(ctx context.Context, st store.Store, tenantID string) (user, stored map[string]bool, err error) {
	live, err := st.ListLayerConfigs(ctx, tenantID)
	if err != nil {
		return nil, nil, fmt.Errorf("ingest: list layers: %w", err)
	}
	deleted, err := st.ListDeletedLayerConfigs(ctx, tenantID)
	if err != nil {
		return nil, nil, fmt.Errorf("ingest: list unregistered layers: %w", err)
	}
	user, stored = map[string]bool{}, map[string]bool{}
	for _, cfg := range append(live, deleted...) {
		stored[cfg.ID] = true
		if cfg.UserDefined {
			user[cfg.ID] = true
		}
	}
	return user, stored, nil
}

// collisionExempt returns the layers whose rows are no §4.6 collision for a
// cycle of layerID: the user-defined layers when layerID is admin-defined,
// because an admin-defined layer takes the ID from them, and none when layerID
// is user-defined, because a user-defined layer's artifact collides with
// every other layer's.
//
// Spec: §4.6 (Collisions)
func collisionExempt(layerID string, userDefined map[string]bool) map[string]bool {
	if userDefined[layerID] {
		return nil
	}
	return userDefined
}

// recordTakeover reports the §4.6 takeover of id: per user-defined layer it
// took the ID from, one artifact.taken audit event and one log line naming
// the tenant, the artifact, both layers, and the deleted versions. It then
// deletes the vectors of the deleted versions from the search index, before
// the cycle embeds the version it stored, so a failed embedding leaves no
// vector of the user-defined layer's text under a key the admin-defined layer
// now holds. A failed vector delete is logged and does not fail the cycle,
// because the store already holds the takeover.
//
// Spec: §4.6 (Collisions), §8.1
func recordTakeover(ctx context.Context, req Request, id string, taken []store.TakenRow) {
	if len(taken) == 0 {
		return
	}
	byLayer := map[string][]string{}
	for _, r := range taken {
		byLayer[r.Layer] = append(byLayer[r.Layer], r.Version)
	}
	layers := make([]string, 0, len(byLayer))
	for l := range byLayer {
		layers = append(layers, l)
	}
	sort.Strings(layers)
	for _, l := range layers {
		versions := byLayer[l]
		sort.Strings(versions)
		log.Printf("ingest: tenant %s layer %s: admin-defined layer takes %q from user-defined layer %q (versions %s)",
			req.TenantID, req.LayerID, id, l, strings.Join(versions, ","))
		if req.AuditEmit != nil {
			req.AuditEmit(string(audit.EventArtifactTaken), id, map[string]string{
				"layer":      req.LayerID,
				"from_layer": l,
				"versions":   strings.Join(versions, ","),
			})
		}
	}
	if req.VectorDelete == nil {
		return
	}
	for _, r := range taken {
		if err := req.VectorDelete(ctx, req.TenantID, r.Layer, id, r.Version); err != nil {
			log.Printf("ingest: tenant %s: delete the vector of %s@%s after the takeover: %v", req.TenantID, id, r.Version, err)
		}
	}
}

// otherLayerHold reports the layer whose row makes the placed artifact a §4.6
// collision, and whether there is one: a served row of the ID in crossLayer,
// or, for an authored version, any row of the ID in rows at that version that
// another layer holds, served, soft-deleted, or retired. A row of an exempt
// layer holds nothing, because the takeover deletes it. A registry-assigned
// version is chosen above every stored one, so no row holds it.
//
// Spec: §4.6 (Collisions), §7.3.1 (A version another layer holds)
func otherLayerHold(crossLayer, rows []store.ManifestRecord, assigned bool, version, layerID string, exempt map[string]bool) (string, bool) {
	if len(crossLayer) > 0 {
		return crossLayer[0].Layer, true
	}
	if assigned {
		return "", false
	}
	for _, r := range rows {
		if r.Version == version && r.Layer != layerID && !exempt[r.Layer] {
			return r.Layer, true
		}
	}
	return "", false
}
