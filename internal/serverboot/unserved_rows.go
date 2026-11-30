package serverboot

import (
	"context"
	"fmt"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// unservedPasses are the row kinds the unserved-row pass reaches. The edges
// follow the versions, because the pass gives an edge that names no layer the
// layer of a stored version of its from artifact.
var unservedPasses = []store.UnservedRows{
	store.UnservedManifestRows,
	store.UnservedDependencyRows,
}

// tombstoneUnservedRows runs the pass that tombstones the rows an earlier
// release left served: a row of a layer the store holds soft-deleted takes
// the layer's unregister time, so a restore serves it again, and a row of a
// layer the store does not hold takes now, so the purge deletes it at the end
// of the recovery window. Each start runs it after seeding the declared and
// --layer-path layers, and each store retention sweep runs it again, so a row
// a replica of an earlier release writes during a rolling upgrade, or after a
// rollback, is handled at the next sweep. The pass is idempotent, and it logs
// the counts of a kind only when it changed a row of it.
//
// Spec: §8.4
func tombstoneUnservedRows(ctx context.Context, st store.Store, now time.Time, logf func(string, ...any)) error {
	for _, rows := range unservedPasses {
		n, err := st.TombstoneUnservedRows(ctx, rows, now)
		if err != nil {
			return fmt.Errorf("unserved %s: %w", rows, err)
		}
		if n == (store.UnservedCount{}) {
			continue
		}
		line := fmt.Sprintf("unserved %s: soft-deleted %d row(s) of an unregistered layer with the layer's unregister time and %d row(s) of a layer the store does not hold",
			rows, n.OnUnregisteredLayer, n.WithoutLayer)
		if rows == store.UnservedDependencyRows {
			line += fmt.Sprintf("; gave %d edge(s) that named no layer the layer of their artifact and deleted %d such edge(s) whose artifact is not stored",
				n.LegacyLayered, n.LegacyDeleted)
		}
		logf("%s", line)
	}
	return tombstoneUnservedDomainsOnce(ctx, st, now, logf)
}

// tombstoneUnservedDomainsOnce runs, once per store, the pass over the
// DOMAIN.md records, and records its completion under
// store.DataMigrationUnservedDomains so no later start runs it again.
//
// Spec: §8.4
func tombstoneUnservedDomainsOnce(ctx context.Context, st store.Store, now time.Time, logf func(string, ...any)) error {
	rows := store.UnservedDomainRows
	applied, err := st.DataMigrationApplied(ctx, store.DataMigrationUnservedDomains)
	if err != nil {
		return fmt.Errorf("unserved %s: read data-migration marker: %w", rows, err)
	}
	if applied {
		return nil
	}
	n, err := st.TombstoneUnservedRows(ctx, rows, now)
	if err != nil {
		return fmt.Errorf("unserved %s: %w", rows, err)
	}
	logf("unserved %s: soft-deleted %d row(s) of an unregistered layer with the layer's unregister time and %d row(s) of a layer the store does not hold",
		rows, n.OnUnregisteredLayer, n.WithoutLayer)
	if err := st.SetDataMigrationApplied(ctx, store.DataMigrationUnservedDomains, true); err != nil {
		return fmt.Errorf("unserved %s: record completion: %w", rows, err)
	}
	return nil
}
