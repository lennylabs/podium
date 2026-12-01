package serverboot

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// errVectorBackendUnavailable defers a layer purge while the configured
// vector backend did not open: the purge cannot delete the layer's vectors,
// and a purge that left them would orphan them (§8.4).
var errVectorBackendUnavailable = errors.New("the configured vector backend did not open at startup")

// storeRetention holds what the §8.4 store-level retention sweeps need.
type storeRetention struct {
	st store.Store
	// vec is the registry's vector backend, nil when vector search is off or
	// the configured backend did not open; vecOpenFailed tells the two apart.
	vec           vector.Provider
	vecOpenFailed bool
	// sink records layer.purge_deferred; nil records nothing.
	sink audit.Sink
	// onDeferred counts a deferred layer purge; nil counts nothing.
	onDeferred func()
	// redact removes credentials from a vector backend error before the
	// deferral's log line and audit event carry it, as the outbox does
	// (§4.7). The zero value still removes URL userinfo, query strings, and
	// connection-string passwords.
	redact outboxRedactor
	// now is the clock the cutoffs are computed from.
	now func() time.Time
	// rewrite writes again the vectors of the removed rows a purge kept
	// because an ingest stored them again during the sweep; nil writes none.
	rewrite servedVectorWriter
	// shutdownDeadline returns the absolute end of the shutdown phase of the
	// background writers (PODIUM_SHUTDOWN_TIMEOUT), which bounds the rewrite
	// that runs after a shutdown cancelled the sweep, so the rewrite ends no
	// later than the shutdown's wait for the sweep. nil bounds it by the
	// default deadline from the rewrite's start.
	shutdownDeadline func() time.Time

	deprecatedWindow, layerWindow time.Duration
}

// startStoreRetentionScheduler runs the §8.4 store-level retention sweeps
// on a cadence: it purges deprecated artifact versions older than the
// deprecated-version window ("90 days after the deprecation flag is set")
// and hard-deletes soft-deleted layers and their artifacts once they pass
// the owner-unregistered recovery window ("30 days (artifacts
// soft-deleted, recoverable via admin)").
//
// The scheduler is best-effort: a sweep failure logs a warning and the
// next tick retries. Disabled when the interval is non-positive. Its
// goroutine is counted in writers, so the caller can wait for the sweep in
// progress after it cancels ctx.
func startStoreRetentionScheduler(ctx context.Context, cfg *Config, r storeRetention, writers *backgroundWriters) {
	if r.st == nil {
		return
	}
	interval := time.Duration(cfg.storeRetentionInterval) * time.Second
	if interval <= 0 {
		return
	}
	r.deprecatedWindow = time.Duration(cfg.deprecatedRetentionDays) * 24 * time.Hour
	r.layerWindow = time.Duration(cfg.layerRecoveryDays) * 24 * time.Hour
	writers.Go("store retention sweep", func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		// An immediate pass, then one per tick, until ctx is cancelled.
		for {
			r.runOnce(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	})
	log.Printf("store retention scheduler running (interval=%ds, deprecated=%dd, layer recovery=%dd)",
		cfg.storeRetentionInterval, cfg.deprecatedRetentionDays, cfg.layerRecoveryDays)
}

// runOnce runs one sweep.
func (r storeRetention) runOnce(ctx context.Context) {
	now := time.Now().UTC()
	if r.now != nil {
		now = r.now()
	}
	// Spec: §8.4 — each sweep applies the unserved-row rules again, so a row
	// a replica of an earlier release left served during a rolling upgrade,
	// or after a rollback, is soft-deleted before the purge reads it.
	if err := tombstoneUnservedRows(ctx, r.st, now, log.Printf); err != nil {
		logRetentionErr("tombstone unserved rows", err)
	}
	r.retryPendingDomainEmbeddingDeletes(ctx)
	if r.deprecatedWindow > 0 {
		if n, err := r.st.PurgeDeprecatedManifests(ctx, now.Add(-r.deprecatedWindow)); err != nil {
			logRetentionErr("purge deprecated versions", err)
		} else if n > 0 {
			log.Printf("store retention: purged %d deprecated artifact version(s)", n)
		}
	}
	if r.layerWindow <= 0 {
		return
	}
	cutoff := now.Add(-r.layerWindow)
	r.purgeExpiredLayers(ctx, cutoff)
	r.purgeExpiredRemovals(ctx, cutoff)
}

// logRetentionErr logs a sweep failure other than a cancelled context.
func logRetentionErr(what string, err error) {
	if !errors.Is(err, context.Canceled) {
		log.Printf("store retention: %s: %v", what, err)
	}
}

// purgeExpiredLayers purges, in every tenant, each layer soft-deleted before
// cutoff on its own: it deletes the layer's vectors, and purges the layer's
// records only when the deletion succeeded. A layer whose vectors cannot be
// deleted is deferred alone, and the next sweep retries it.
//
// Spec: §8.4
func (r storeRetention) purgeExpiredLayers(ctx context.Context, cutoff time.Time) {
	tenants, err := r.st.ListTenants(ctx)
	if err != nil {
		logRetentionErr("purge expired layer deletions: list tenants", err)
		return
	}
	purged := 0
	for _, t := range tenants {
		deleted, err := r.st.ListDeletedLayerConfigs(ctx, t.ID)
		if err != nil {
			logRetentionErr("purge expired layer deletions: list layers of tenant "+t.ID, err)
			continue
		}
		for _, cfg := range deleted {
			if cfg.DeletedAt != nil && cfg.DeletedAt.Before(cutoff) && r.purgeOne(ctx, t.ID, cfg.ID, cutoff) {
				purged++
			}
		}
	}
	if purged > 0 {
		log.Printf("store retention: purged %d expired soft-deleted layer(s)", purged)
	}
}

// purgeOne deletes one expired layer's vectors and then purges its records,
// or defers the layer when its vectors cannot be deleted. It reports whether
// the layer was purged.
//
// Spec: §8.4
func (r storeRetention) purgeOne(ctx context.Context, tenant, layerID string, cutoff time.Time) bool {
	if err := r.deleteLayerVectors(ctx, tenant, layerID); err != nil {
		r.deferPurge(ctx, purgeOfLayer, tenant, layerID, err)
		return false
	}
	ok, err := r.st.PurgeExpiredLayer(ctx, tenant, layerID, cutoff)
	if err != nil {
		logRetentionErr(fmt.Sprintf("purge layer %s of tenant %s", layerID, tenant), err)
		return false
	}
	return ok
}

// deleteLayerVectors deletes every vector of the layer: the rows that record
// the layer, and, on a backend that deletes rows written without a layer by
// key, the layerless rows keyed by the layer's versions and DOMAIN.md paths.
// The key deletes run whether or not the backend can answer a layerless
// check, so a collection without null-state indexing still purges. A nil
// backend has nothing to delete unless the configured backend did not open.
//
// Spec: §8.4
func (r storeRetention) deleteLayerVectors(ctx context.Context, tenant, layerID string) error {
	if r.vec == nil {
		if r.vecOpenFailed {
			return errVectorBackendUnavailable
		}
		return nil
	}
	if err := r.vec.DeleteLayer(ctx, tenant, layerID); err != nil {
		return err
	}
	d, ok := r.vec.(vector.LayerlessDeleter)
	if !ok {
		return nil
	}
	return r.deleteLayerlessKeys(ctx, d, tenant, layerID)
}

// deleteLayerlessKeys deletes the rows written without a layer under the key
// of each version and each DOMAIN.md path of the layer.
func (r storeRetention) deleteLayerlessKeys(ctx context.Context, d vector.LayerlessDeleter, tenant, layerID string) error {
	manifests, err := r.st.ListManifestsIncludingDeleted(ctx, tenant)
	if err != nil {
		return fmt.Errorf("list manifests: %w", err)
	}
	for _, m := range manifests {
		if m.Layer != layerID {
			continue
		}
		if err := d.DeleteLayerless(ctx, tenant, m.ArtifactID, m.Version); err != nil {
			return err
		}
	}
	// The layer's DOMAIN.md records are tombstoned by its unregister, so the
	// read includes tombstoned records; ListDomains serves live ones only.
	domains, err := r.st.ListDomainsIncludingDeleted(ctx, tenant)
	if err != nil {
		return fmt.Errorf("list domains: %w", err)
	}
	for _, dom := range domains {
		if dom.Layer != layerID {
			continue
		}
		if err := d.DeleteLayerless(ctx, tenant, dom.Path, legacyDomainVersion); err != nil {
			return err
		}
	}
	return nil
}

// purgeKind names the purge a deferral holds back, in the layer.purge_deferred
// event's purge field.
type purgeKind string

const (
	// purgeOfLayer is the purge of an expired unregistered layer.
	purgeOfLayer purgeKind = "layer"
	// purgeOfRemovedVersions is the purge of a tenant's expired versions that
	// were soft-deleted while their layer stayed registered.
	purgeOfRemovedVersions purgeKind = "removed_versions"
	// purgeOfRegistration is the deletion of a layer ID's vectors that a
	// registration over a row the store does not hold live runs first.
	purgeOfRegistration purgeKind = "registration"
)

// deferPurge logs, counts, and audits a purge deferred because vectors could
// not be deleted: the purge of layerID, or of the tenant's removed versions,
// one of which names layerID.
//
// Spec: §8.1, §8.4
func (r storeRetention) deferPurge(ctx context.Context, kind purgeKind, tenant, layerID string, cause error) {
	reason := r.redact.text(cause)
	switch kind {
	case purgeOfRemovedVersions:
		log.Printf("store retention: purge of the removed versions of tenant %s deferred (a version of layer %s kept its vector): %s", tenant, layerID, reason)
	case purgeOfRegistration:
		log.Printf("store retention: deletion of the vectors of layer %s in tenant %s before its registration deferred: %s", layerID, tenant, reason)
	default:
		log.Printf("store retention: purge of layer %s in tenant %s deferred: %s", layerID, tenant, reason)
	}
	if r.onDeferred != nil {
		r.onDeferred()
	}
	if r.sink == nil {
		return
	}
	_ = r.sink.Append(ctx, audit.Event{
		Type:    audit.EventLayerPurgeDeferred,
		Caller:  "system",
		Target:  layerID,
		Tenant:  tenant,
		Context: map[string]string{"tenant": tenant, "layer": layerID, "purge": string(kind), "reason": reason},
	})
}
