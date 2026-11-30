package serverboot

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// startStoreRetentionScheduler runs the §8.4 store-level retention sweeps
// on a cadence: it purges deprecated artifact versions older than the
// deprecated-version window ("90 days after the deprecation flag is set")
// and hard-deletes soft-deleted layers and their artifacts once they pass
// the owner-unregistered recovery window ("30 days (artifacts
// soft-deleted, recoverable via admin)"). vec is the registry's vector
// backend, or nil when vector search is off; the layer purge deletes the
// purged layers' vectors from it.
//
// The scheduler is best-effort: a sweep failure logs a warning and the
// next tick retries. Disabled when the interval is non-positive.
func startStoreRetentionScheduler(ctx context.Context, cfg *Config, st store.Store, vec vector.Provider) {
	if st == nil {
		return
	}
	interval := time.Duration(cfg.storeRetentionInterval) * time.Second
	if interval <= 0 {
		return
	}
	deprecatedWindow := time.Duration(cfg.deprecatedRetentionDays) * 24 * time.Hour
	layerWindow := time.Duration(cfg.layerRecoveryDays) * 24 * time.Hour
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		// An immediate pass, then one per tick, until ctx is cancelled.
		for {
			runStoreRetentionOnce(ctx, st, vec, deprecatedWindow, layerWindow)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	log.Printf("store retention scheduler running (interval=%ds, deprecated=%dd, layer recovery=%dd)",
		cfg.storeRetentionInterval, cfg.deprecatedRetentionDays, cfg.layerRecoveryDays)
}

func runStoreRetentionOnce(ctx context.Context, st store.Store, vec vector.Provider, deprecatedWindow, layerWindow time.Duration) {
	now := time.Now().UTC()
	if deprecatedWindow > 0 {
		if n, err := st.PurgeDeprecatedManifests(ctx, now.Add(-deprecatedWindow)); err != nil {
			if !errors.Is(err, context.Canceled) {
				log.Printf("store retention: purge deprecated versions: %v", err)
			}
		} else if n > 0 {
			log.Printf("store retention: purged %d deprecated artifact version(s)", n)
		}
	}
	if layerWindow > 0 {
		cutoff := now.Add(-layerWindow)
		// Spec: §8.4 — the purge deletes the layers' vectors first, and a
		// sweep whose vector deletion fails purges nothing, so the next
		// sweep retries both and no purged layer leaves vectors behind.
		if err := deleteExpiredLayerVectors(ctx, st, vec, cutoff); err != nil {
			if !errors.Is(err, context.Canceled) {
				log.Printf("store retention: purge expired layer deletions deferred: %v", err)
			}
			return
		}
		if n, err := st.PurgeExpiredLayerDeletions(ctx, cutoff); err != nil {
			if !errors.Is(err, context.Canceled) {
				log.Printf("store retention: purge expired layer deletions: %v", err)
			}
		} else if n > 0 {
			log.Printf("store retention: purged %d expired soft-deleted layer(s)", n)
		}
	}
}

// deleteExpiredLayerVectors deletes, from the vector backend, every vector of
// each soft-deleted layer whose tombstone predates cutoff: the layers the
// following PurgeExpiredLayerDeletions removes. A nil backend has nothing to
// delete. It stops at the first failure and returns it, so the caller defers
// the purge.
//
// Spec: §8.4
func deleteExpiredLayerVectors(ctx context.Context, st store.Store, vec vector.Provider, cutoff time.Time) error {
	if vec == nil {
		return nil
	}
	tenants, err := st.ListTenants(ctx)
	if err != nil {
		return fmt.Errorf("list tenants: %w", err)
	}
	for _, tenant := range tenants {
		deleted, err := st.ListDeletedLayerConfigs(ctx, tenant.ID)
		if err != nil {
			return fmt.Errorf("list deleted layers of tenant %s: %w", tenant.ID, err)
		}
		for _, cfg := range deleted {
			if cfg.DeletedAt == nil || !cfg.DeletedAt.Before(cutoff) {
				continue
			}
			if err := vec.DeleteLayer(ctx, tenant.ID, cfg.ID); err != nil {
				return fmt.Errorf("delete vectors of layer %s in tenant %s: %w", cfg.ID, tenant.ID, err)
			}
		}
	}
	return nil
}
