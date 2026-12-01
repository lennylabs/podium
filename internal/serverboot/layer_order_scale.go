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
// which then rewrites the declared orders. The store claims the marker and
// multiplies in one transaction, so a pass that fails changes nothing and a
// pass another start already claimed does nothing.
//
// Spec: §7.3.1 (Declared layers)
func scaleLayerOrders(ctx context.Context, st store.Store, logf func(string, ...any)) error {
	n, ran, err := st.ScaleLayerOrders(ctx)
	if err != nil {
		return fmt.Errorf("layer order scale: %w", err)
	}
	if ran {
		logf("layer order scale: multiplied the order of %d stored layer(s) by %d", n, store.LayerOrderStep)
	}
	return nil
}
