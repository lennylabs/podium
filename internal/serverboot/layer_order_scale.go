package serverboot

import (
	"context"
	"fmt"

	"github.com/lennylabs/podium/pkg/store"
)

// scaleLayerOrders multiplies the order of every stored layer, live or
// soft-deleted, of every tenant by store.LayerOrderStep, once per store. An
// earlier release seeded declared layers 1..N and placed a registered layer
// ten above the highest order, so seeding the declared layers on the
// reorder's scale without this pass would sort a registered layer below a
// declared one it used to follow. It runs before the declared-layer seed,
// which then rewrites the declared orders, and records its completion.
//
// Spec: §7.3.1 (Declared layers)
func scaleLayerOrders(ctx context.Context, st store.Store, logf func(string, ...any)) error {
	applied, err := st.DataMigrationApplied(ctx, store.DataMigrationLayerOrderScale)
	if err != nil {
		return fmt.Errorf("layer order scale: read data-migration marker: %w", err)
	}
	if applied {
		return nil
	}
	tenants, err := st.ListTenants(ctx)
	if err != nil {
		return fmt.Errorf("layer order scale: list tenants: %w", err)
	}
	n := 0
	for _, t := range tenants {
		live, err := st.ListLayerConfigs(ctx, t.ID)
		if err != nil {
			return fmt.Errorf("layer order scale: list layers of tenant %s: %w", t.ID, err)
		}
		for _, l := range live {
			l.Order *= store.LayerOrderStep
			// The keeping write applies to the registration it read and keeps
			// the visibility, the claim, and the attestation record.
			if err := st.PutLayerConfigKeepingVisibility(ctx, l); err != nil {
				return fmt.Errorf("layer order scale: layer %s: %w", l.ID, err)
			}
			n++
		}
		deleted, err := st.ListDeletedLayerConfigs(ctx, t.ID)
		if err != nil {
			return fmt.Errorf("layer order scale: list deleted layers of tenant %s: %w", t.ID, err)
		}
		for _, l := range deleted {
			// The registration write stores the row as read, its tombstone
			// included, so the layer stays soft-deleted.
			l.Order *= store.LayerOrderStep
			if err := st.PutLayerConfig(ctx, l); err != nil {
				return fmt.Errorf("layer order scale: deleted layer %s: %w", l.ID, err)
			}
			n++
		}
	}
	logf("layer order scale: multiplied the order of %d stored layer(s) by %d", n, store.LayerOrderStep)
	if err := st.SetDataMigrationApplied(ctx, store.DataMigrationLayerOrderScale, true); err != nil {
		return fmt.Errorf("layer order scale: record completion: %w", err)
	}
	return nil
}
