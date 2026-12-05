package serverboot

import (
	"context"
	"fmt"

	"github.com/lennylabs/podium/pkg/store"
)

// warnUndeclaredLayers logs one warning line for each registered layer of
// tenantID whose row a start wrote from the declaration and whose ID the
// registry configuration no longer declares. Such a layer stays registered
// with the fields it stores, which an operator who removed its entry from
// registry.yaml may not expect, so the line names it and the command that
// removes it. The marker stays on the row, so the line repeats at each start
// until the layer is unregistered or registered again under its ID.
//
// Spec: §7.3.1 (Declared layers)
func warnUndeclaredLayers(ctx context.Context, st store.Store, tenantID string, cfg *Config, logf func(string, ...any)) error {
	layers, err := st.ListLayerConfigs(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("read the layers of tenant %s: %w", tenantID, err)
	}
	declared := map[string]bool{}
	for _, e := range cfg.declaredLayers {
		declared[e.ID] = true
	}
	for _, l := range layers {
		if l.Declared && !declared[l.ID] {
			id := logLayerID(l.ID)
			logf("warning: layer %s was declared in registry.yaml and no longer is; it stays registered with its stored visibility and source; remove it with `podium layer unregister %s`", id, id)
		}
	}
	return nil
}
