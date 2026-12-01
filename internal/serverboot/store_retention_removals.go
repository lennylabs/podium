package serverboot

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// purgeExpiredRemovals purges, tenant by tenant, the versions soft-deleted
// before cutoff while their layer stays registered, after it deletes their
// vectors. A version a §7.3.1 removal, a registration over its layer's ID, or
// the unserved-row pass soft-deleted keeps its vector until this purge, and no
// search reads it in the meantime; deleting the vector before the row means no
// version stored again later under the same key is ranked by a vector of
// earlier content. A tenant whose deletion fails, or whose purge meets a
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

// expiredRemovals returns the tenant's versions that PurgeExpiredArtifactRemovals
// purges at cutoff: soft-deleted before it, in a layer that is not
// soft-deleted.
func (r storeRetention) expiredRemovals(ctx context.Context, tenant string, cutoff time.Time) ([]store.ManifestRecord, error) {
	unregistered, err := r.st.ListDeletedLayerConfigs(ctx, tenant)
	if err != nil {
		return nil, fmt.Errorf("list unregistered layers: %w", err)
	}
	skip := make(map[string]bool, len(unregistered))
	for _, cfg := range unregistered {
		skip[cfg.ID] = true
	}
	manifests, err := r.st.ListManifestsIncludingDeleted(ctx, tenant)
	if err != nil {
		return nil, fmt.Errorf("list versions: %w", err)
	}
	var due []store.ManifestRecord
	for _, m := range manifests {
		if m.DeletedAt != nil && m.DeletedAt.Before(cutoff) && !skip[m.Layer] {
			due = append(due, m)
		}
	}
	return due, nil
}

// deleteRemovalVectors deletes the vector of each version, under the layer
// the version names, and the vector written without a layer under its key on
// a backend that keeps those apart. It returns the layer of the version whose
// deletion failed, for the deferral report. A nil backend has nothing to
// delete unless the configured backend did not open.
func (r storeRetention) deleteRemovalVectors(ctx context.Context, tenant string, due []store.ManifestRecord) (string, error) {
	if len(due) == 0 {
		return "", nil
	}
	if r.vec == nil {
		if r.vecOpenFailed {
			return due[0].Layer, errVectorBackendUnavailable
		}
		return "", nil
	}
	layerless, _ := r.vec.(vector.LayerlessDeleter)
	for _, m := range due {
		if err := r.vec.Delete(ctx, tenant, m.Layer, m.ArtifactID, m.Version); err != nil {
			return m.Layer, fmt.Errorf("delete the vector of %s@%s: %w", m.ArtifactID, m.Version, err)
		}
		if layerless != nil {
			if err := layerless.DeleteLayerless(ctx, tenant, m.ArtifactID, m.Version); err != nil {
				return m.Layer, fmt.Errorf("delete the layerless vector of %s@%s: %w", m.ArtifactID, m.Version, err)
			}
		}
	}
	return "", nil
}
