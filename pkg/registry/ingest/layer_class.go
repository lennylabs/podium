package ingest

import (
	"context"
	"fmt"
	"log"
	"sort"

	"github.com/lennylabs/podium/pkg/store"
)

// userDefinedLayers reads the tenant's layer rows, live and soft-deleted, and
// returns the IDs of the user-defined ones. A soft-deleted layer is included
// because its rows still hold their versions and a restore would serve them
// again. A layer with no stored row, such as one a test ingests without
// registering it, is in neither class here and is treated as admin-defined by
// the caller, which is the rule every layer followed before the §4.6 class
// rule. A failed read fails the cycle, because neither the collision check nor
// the takeover can be evaluated without it.
//
// Spec: §4.6 (Collisions)
func userDefinedLayers(ctx context.Context, st store.Store, tenantID string) (map[string]bool, error) {
	live, err := st.ListLayerConfigs(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("ingest: list layers: %w", err)
	}
	deleted, err := st.ListDeletedLayerConfigs(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("ingest: list unregistered layers: %w", err)
	}
	out := map[string]bool{}
	for _, cfg := range append(live, deleted...) {
		if cfg.UserDefined {
			out[cfg.ID] = true
		}
	}
	return out, nil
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

// takeFromUserLayers deletes every row of id that a layer in exempt holds,
// served or soft-deleted, before an admin-defined layer's cycle stores its
// version of id, and drops those rows from rowsByID so the version placement
// and the registry-assigned version see only the rows that remain. A cycle of
// a user-defined layer has no exempt layer and deletes nothing. The deletion
// is logged with both layers so an operator can trace it; the owner of the
// user-defined layer learns of it from the collision its next cycle reports.
//
// Spec: §4.6 (Collisions)
func takeFromUserLayers(ctx context.Context, st store.Store, req Request, id string, rowsByID map[string][]store.ManifestRecord, exempt map[string]bool) error {
	if len(exempt) == 0 {
		return nil
	}
	var kept []store.ManifestRecord
	taken := map[string]bool{}
	for _, row := range rowsByID[id] {
		if exempt[row.Layer] {
			taken[row.Layer] = true
			continue
		}
		kept = append(kept, row)
	}
	if len(taken) == 0 {
		return nil
	}
	layers := make([]string, 0, len(taken))
	for l := range taken {
		layers = append(layers, l)
	}
	sort.Strings(layers)
	if err := st.DeleteArtifactRowsOfLayers(ctx, req.TenantID, id, layers); err != nil {
		return fmt.Errorf("ingest: take %s from user-defined layers: %w", id, err)
	}
	for _, l := range layers {
		log.Printf("ingest: tenant %s layer %s: admin-defined layer takes %q from user-defined layer %q", req.TenantID, req.LayerID, id, l)
	}
	rowsByID[id] = kept
	return nil
}
