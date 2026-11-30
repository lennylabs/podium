package serverboot

import (
	"context"
	"fmt"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// unservedPasses are the one-time passes over the rows an earlier release
// left served, each with the marker that records its completion.
var unservedPasses = []struct {
	marker string
	rows   store.UnservedRows
}{
	{store.DataMigrationUnservedManifests, store.UnservedManifestRows},
	{store.DataMigrationUnservedDomains, store.UnservedDomainRows},
}

// tombstoneUnservedRows runs, once per store, the start pass that
// tombstones the rows an earlier release left served: a row of a layer the
// store holds soft-deleted takes the layer's unregister time, so a restore
// serves it again, and a row of a layer the store does not hold takes now, so
// the purge deletes it at the end of the recovery window. It runs after the
// start seeded the declared and --layer-path layers, logs what it
// tombstoned, and records its completion so no later start runs it again.
//
// Spec: §8.4
func tombstoneUnservedRows(ctx context.Context, st store.Store, now time.Time, logf func(string, ...any)) error {
	for _, pass := range unservedPasses {
		applied, err := st.DataMigrationApplied(ctx, pass.marker)
		if err != nil {
			return fmt.Errorf("unserved %s: read data-migration marker: %w", pass.rows, err)
		}
		if applied {
			continue
		}
		n, err := st.TombstoneUnservedRows(ctx, pass.rows, now)
		if err != nil {
			return fmt.Errorf("unserved %s: %w", pass.rows, err)
		}
		logf("unserved %s: soft-deleted %d row(s) of an unregistered layer with the layer's unregister time and %d row(s) of a layer the store does not hold",
			pass.rows, n.OnUnregisteredLayer, n.WithoutLayer)
		if err := st.SetDataMigrationApplied(ctx, pass.marker, true); err != nil {
			return fmt.Errorf("unserved %s: record completion: %w", pass.rows, err)
		}
	}
	return nil
}
