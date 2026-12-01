package serverboot

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// purgeExpiredRemovals purges, tenant by tenant, the versions and DOMAIN.md
// records soft-deleted before cutoff while their layer stays registered,
// after it deletes their vectors. A row that a §7.3.1 removal, a registration
// over its layer's ID, or the unserved-row pass soft-deleted keeps its vector
// until this purge, and no search reads it in the meantime; deleting the
// vector before the row means no row stored again later under the same key
// is ranked by a vector of earlier content. A tenant whose deletion fails, or whose purge meets a
// backend that did not open, is deferred alone and reported as a deferred
// layer purge; the next sweep retries it.
//
// Spec: §8.4
func (r storeRetention) purgeExpiredRemovals(ctx context.Context, cutoff time.Time) {
	tenants, err := r.st.ListTenants(ctx)
	if err != nil {
		logRetentionErr("purge removed artifacts: list tenants", err)
		return
	}
	purged := 0
	for _, t := range tenants {
		due, err := r.expiredRemovals(ctx, t.ID, cutoff)
		if err != nil {
			logRetentionErr("purge removed artifacts of tenant "+t.ID, err)
			continue
		}
		if layerID, err := r.deleteRemovalVectors(ctx, t.ID, due); err != nil {
			r.deferPurge(ctx, purgeOfRemovedVersions, t.ID, layerID, err)
			continue
		}
		n, err := r.st.PurgeExpiredArtifactRemovals(ctx, t.ID, cutoff)
		if err != nil {
			logRetentionErr("purge removed artifacts of tenant "+t.ID, err)
			continue
		}
		purged += n
	}
	if purged > 0 {
		log.Printf("store retention: purged %d removed artifact version(s)", purged)
	}
}

// expiredRows are the tenant's rows PurgeExpiredArtifactRemovals purges at a
// cutoff whose vectors the sweep deletes first: versions and DOMAIN.md
// records soft-deleted before it, in a layer that is not soft-deleted.
type expiredRows struct {
	versions []store.ManifestRecord
	domains  []store.StoredDomain
}

// expiredRemovals returns the tenant's rows that PurgeExpiredArtifactRemovals
// purges at cutoff.
func (r storeRetention) expiredRemovals(ctx context.Context, tenant string, cutoff time.Time) (expiredRows, error) {
	var due expiredRows
	unregistered, err := r.st.ListDeletedLayerConfigs(ctx, tenant)
	if err != nil {
		return due, fmt.Errorf("list unregistered layers: %w", err)
	}
	skip := make(map[string]bool, len(unregistered))
	for _, cfg := range unregistered {
		skip[cfg.ID] = true
	}
	expired := func(deletedAt *time.Time, layerID string) bool {
		return deletedAt != nil && deletedAt.Before(cutoff) && !skip[layerID]
	}
	manifests, err := r.st.ListManifestsIncludingDeleted(ctx, tenant)
	if err != nil {
		return due, fmt.Errorf("list versions: %w", err)
	}
	for _, m := range manifests {
		if expired(m.DeletedAt, m.Layer) {
			due.versions = append(due.versions, m)
		}
	}
	domains, err := r.st.ListDomainsIncludingDeleted(ctx, tenant)
	if err != nil {
		return due, fmt.Errorf("list DOMAIN.md records: %w", err)
	}
	for _, d := range domains {
		if expired(d.DeletedAt, d.Layer) {
			due.domains = append(due.domains, d)
		}
	}
	return due, nil
}

// deleteRemovalVectors deletes the vector of each version, under the layer
// the version names, the domain embedding of each DOMAIN.md record, under the
// layer the record names, and, on a backend that keeps them apart, the vector
// written without a layer under each key. It returns the layer of the row
// whose deletion failed, for the deferral report. A nil backend has nothing
// to delete unless the configured backend did not open.
func (r storeRetention) deleteRemovalVectors(ctx context.Context, tenant string, due expiredRows) (string, error) {
	if len(due.versions) == 0 && len(due.domains) == 0 {
		return "", nil
	}
	if r.vec == nil {
		if !r.vecOpenFailed {
			return "", nil
		}
		if len(due.versions) > 0 {
			return due.versions[0].Layer, errVectorBackendUnavailable
		}
		return due.domains[0].Layer, errVectorBackendUnavailable
	}
	layerless, _ := r.vec.(vector.LayerlessDeleter)
	del := func(layerID, key, version, legacyVersion string) error {
		if err := r.vec.Delete(ctx, tenant, layerID, key, version); err != nil {
			return fmt.Errorf("delete the vector of %s@%s: %w", key, version, err)
		}
		if layerless == nil {
			return nil
		}
		if err := layerless.DeleteLayerless(ctx, tenant, key, legacyVersion); err != nil {
			return fmt.Errorf("delete the layerless vector of %s@%s: %w", key, legacyVersion, err)
		}
		return nil
	}
	for _, m := range due.versions {
		if err := del(m.Layer, m.ArtifactID, m.Version, m.Version); err != nil {
			return m.Layer, err
		}
	}
	for _, d := range due.domains {
		if err := del(d.Layer, d.Path, core.DomainVectorVersion(d.Layer), legacyDomainVersion); err != nil {
			return d.Layer, err
		}
	}
	return "", nil
}
