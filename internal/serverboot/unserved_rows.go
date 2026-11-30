package serverboot

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// unservedPasses are the row kinds the unserved-row pass reaches.
var unservedPasses = []store.UnservedRows{
	store.UnservedManifestRows,
	store.UnservedDomainRows,
	store.UnservedDependencyRows,
}

// tombstoneUnservedRows runs the pass over the rows an earlier release left
// served. It first replaces, in each tenant that holds them, the dependency
// edges an earlier release stored with no layer by the edges of the stored
// versions, derived from their manifests. It then tombstones each live row of
// a layer the store holds soft-deleted with the layer's unregister time, so a
// restore serves it again, and each live row of a layer the store does not
// hold with now, so the purge deletes it at the end of the recovery window.
// Each start runs it after seeding the declared and --layer-path layers, and
// each store retention sweep runs it again, so a row a replica of an earlier
// release writes during a rolling upgrade, or after a rollback, is handled at
// the next sweep. The pass is idempotent and logs only what it changed. A
// failure in one tenant or one row kind does not stop the rest; the error it
// returns joins them, and the caller logs it and retries at the next sweep.
//
// Spec: §8.4
func tombstoneUnservedRows(ctx context.Context, st store.Store, now time.Time, logf func(string, ...any)) error {
	errs := []error{rebuildLegacyEdges(ctx, st, logf)}
	for _, rows := range unservedPasses {
		n, err := st.TombstoneUnservedRows(ctx, rows, now)
		if err != nil {
			errs = append(errs, fmt.Errorf("unserved %s: %w", rows, err))
		}
		if n == (store.UnservedCount{}) {
			continue
		}
		logf("unserved %s: soft-deleted %d row(s) of an unregistered layer with the layer's unregister time and %d row(s) of a layer the store does not hold",
			rows, n.OnUnregisteredLayer, n.WithoutLayer)
	}
	return errors.Join(errs...)
}

// rebuildTenantLegacyEdges replaces the tenant's legacy edges by the edges
// derived from its stored versions, when it holds any. The derivation reads
// every stored version of the tenant, so it runs only then.
//
// Spec: §8.4
func rebuildTenantLegacyEdges(ctx context.Context, st store.Store, tenantID string) (store.LegacyEdgeRebuild, error) {
	found, err := st.HasLegacyEdges(ctx, tenantID)
	if err != nil || !found {
		return store.LegacyEdgeRebuild{}, err
	}
	recs, err := st.ListManifestsIncludingDeleted(ctx, tenantID)
	if err != nil {
		return store.LegacyEdgeRebuild{}, err
	}
	return st.RebuildLegacyEdges(ctx, tenantID, ingest.StoredVersionEdges(recs))
}

// startUnservedPass runs the pass at a start and logs a failure instead of
// stopping the start: the failure can be confined to a tenant schema another
// process is creating, and the next store retention sweep retries it.
//
// Spec: §8.4
func startUnservedPass(ctx context.Context, st store.Store, now time.Time, logf func(string, ...any)) {
	if err := tombstoneUnservedRows(ctx, st, now, logf); err != nil {
		logf("warning: %v; the next store retention sweep retries it", err)
	}
}

// rebuildLegacyEdges replaces, in each tenant, the dependency edges an
// earlier release stored with no layer by the edges its stored versions
// record, and logs each tenant it changed.
//
// Spec: §8.4
func rebuildLegacyEdges(ctx context.Context, st store.Store, logf func(string, ...any)) error {
	tenants, err := st.ListTenants(ctx)
	if err != nil {
		return fmt.Errorf("unserved dependencies: list tenants: %w", err)
	}
	var errs []error
	for _, t := range tenants {
		n, err := rebuildTenantLegacyEdges(ctx, st, t.ID)
		if err != nil {
			errs = append(errs, fmt.Errorf("unserved dependencies: tenant %s: %w", t.ID, err))
			continue
		}
		if n != (store.LegacyEdgeRebuild{}) {
			logf("unserved dependencies: tenant %s: deleted %d edge(s) that named no layer and recorded %d edge(s) from the stored versions",
				t.ID, n.Deleted, n.Recorded)
		}
	}
	return errors.Join(errs...)
}
