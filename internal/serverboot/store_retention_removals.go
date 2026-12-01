package serverboot

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/lennylabs/podium/pkg/vector"
)

// purgeExpiredRemovals deletes the vectors of the versions soft-deleted
// before cutoff while their layer stays registered, then purges those
// versions. A version a §7.3.1 removal, a registration over its layer's ID,
// or the unserved-row pass soft-deleted keeps its vector until this purge, and
// no search reads it in the meantime; deleting the vector before the row
// means no version stored again later under the same key is ranked by a
// vector of earlier content. When a deletion fails, no version is purged and
// the next sweep retries them.
//
// Spec: §8.4
func (r storeRetention) purgeExpiredRemovals(ctx context.Context, cutoff time.Time) {
	if err := r.deleteRemovalVectors(ctx, cutoff); err != nil {
		log.Printf("store retention: purge of removed versions deferred: %s", r.redact.text(err))
		return
	}
	if n, err := r.st.PurgeExpiredArtifactRemovals(ctx, cutoff); err != nil {
		logRetentionErr("purge removed artifacts", err)
	} else if n > 0 {
		log.Printf("store retention: purged %d removed artifact version(s)", n)
	}
}

// deleteRemovalVectors deletes, in every tenant, the vector of each version
// PurgeExpiredArtifactRemovals is about to purge, under the layer the version
// names, and the vector written without a layer under its key on a backend
// that keeps those apart. A nil backend has nothing to delete unless the
// configured backend did not open.
func (r storeRetention) deleteRemovalVectors(ctx context.Context, cutoff time.Time) error {
	if r.vec == nil {
		if r.vecOpenFailed {
			return errVectorBackendUnavailable
		}
		return nil
	}
	layerless, _ := r.vec.(vector.LayerlessDeleter)
	tenants, err := r.st.ListTenants(ctx)
	if err != nil {
		return fmt.Errorf("list tenants: %w", err)
	}
	for _, t := range tenants {
		unregistered, err := r.st.ListDeletedLayerConfigs(ctx, t.ID)
		if err != nil {
			return fmt.Errorf("list unregistered layers of tenant %s: %w", t.ID, err)
		}
		skip := make(map[string]bool, len(unregistered))
		for _, cfg := range unregistered {
			skip[cfg.ID] = true
		}
		manifests, err := r.st.ListManifestsIncludingDeleted(ctx, t.ID)
		if err != nil {
			return fmt.Errorf("list versions of tenant %s: %w", t.ID, err)
		}
		for _, m := range manifests {
			if m.DeletedAt == nil || !m.DeletedAt.Before(cutoff) || skip[m.Layer] {
				continue
			}
			if err := r.vec.Delete(ctx, t.ID, m.Layer, m.ArtifactID, m.Version); err != nil {
				return fmt.Errorf("delete the vector of %s@%s: %w", m.ArtifactID, m.Version, err)
			}
			if layerless != nil {
				if err := layerless.DeleteLayerless(ctx, t.ID, m.ArtifactID, m.Version); err != nil {
					return fmt.Errorf("delete the layerless vector of %s@%s: %w", m.ArtifactID, m.Version, err)
				}
			}
		}
	}
	return nil
}
