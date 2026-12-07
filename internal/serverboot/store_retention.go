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
// The deployment runs one sweep per interval whatever the number of replicas
// (§13.1.3): the replica attempts the run claim at its start and then every
// tenth of the interval, and sweeps only when its claim succeeds. holder names
// the replica in the claims it wins.
//
// The scheduler is best-effort: a sweep failure logs a warning and the
// next claimed run retries. Disabled when the interval is non-positive. Its
// goroutine is counted in writers, so the caller can wait for the sweep in
// progress after it cancels ctx.
//
// Spec: §8.4, §13.1.3
func startStoreRetentionScheduler(ctx context.Context, cfg *Config, r storeRetention, holder string, writers *backgroundWriters) {
	if r.st == nil {
		return
	}
	interval := time.Duration(cfg.storeRetentionInterval) * time.Second
	if interval <= 0 {
		return
	}
	r.deprecatedWindow = time.Duration(cfg.deprecatedRetentionDays) * 24 * time.Hour
	r.layerWindow = time.Duration(cfg.layerRecoveryDays) * 24 * time.Hour
	claim := sweepClaim{passes: r.st, holder: holder, interval: interval}
	writers.Go("store retention sweep", func() {
		t := time.NewTicker(claimAttemptEvery(interval))
		defer t.Stop()
		// An attempt at once, then one per tick, until ctx is cancelled.
		for {
			if claim.try(ctx) {
				r.runOnce(ctx)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	})
	log.Printf("store retention scheduler running (interval=%ds, claim attempts every %s, replica=%s, deprecated=%dd, layer recovery=%dd)",
		cfg.storeRetentionInterval, claimAttemptEvery(interval), holder, cfg.deprecatedRetentionDays, cfg.layerRecoveryDays)
}

// claimAttemptEvery returns how often a replica attempts the run claim of a
// pass whose interval is interval: every tenth of it, so the deployment
// starts each run between one interval and 1.1 intervals after the last.
//
// Spec: §13.1.3
func claimAttemptEvery(interval time.Duration) time.Duration {
	return max(interval/10, time.Millisecond)
}

// sweepClaim claims runs of the store retention sweep for one replica.
type sweepClaim struct {
	passes   store.BackgroundPasses
	holder   string
	interval time.Duration
}

// try attempts the claim and reports whether this replica won the run. The
// claim takes its time from the store's clock, so the replica's own clock,
// and its skew against the other replicas' clocks, play no part. A claim the
// store cannot read the time for or write runs nothing, and the next attempt
// tries again.
//
// Spec: §13.1.3
func (c sweepClaim) try(ctx context.Context) bool {
	ok, err := c.claim(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("store retention: claim the sweep: %v; no sweep runs until a claim succeeds", err)
		}
		return false
	}
	if ok {
		log.Printf("store retention: sweep claimed by %s", c.holder)
	}
	return ok
}

// claim reads the store's clock and claims a run at that time.
func (c sweepClaim) claim(ctx context.Context) (bool, error) {
	now, err := c.passes.ClockNow(ctx)
	if err != nil {
		return false, err
	}
	return c.passes.ClaimPassRun(ctx, store.PassStoreRetention, c.holder, now, c.interval)
}

// clock returns the time source of the sweep: r.now when set, else the UTC
// wall clock.
func (r storeRetention) clock() func() time.Time {
	if r.now != nil {
		return r.now
	}
	return func() time.Time { return time.Now().UTC() }
}

// runOnce runs one sweep.
func (r storeRetention) runOnce(ctx context.Context) {
	now := r.clock()()
	// Spec: §8.4 — each sweep applies the unserved-row rules again, so a row
	// a replica of an earlier release left served during a rolling upgrade,
	// or after a rollback, is soft-deleted before the purge reads it.
	if err := tombstoneUnservedRows(ctx, r.st, now, log.Printf); err != nil {
		logRetentionErr("tombstone unserved rows", err)
	}
	r.retryPendingDomainEmbeddingDeletes(ctx)
	if r.deprecatedWindow > 0 {
		r.purgeExpiredDeprecated(ctx, now.Add(-r.deprecatedWindow))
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
	versions := r.layerVersions(ctx, tenant, layerID)
	ok, err := r.st.PurgeExpiredLayer(ctx, tenant, layerID, cutoff)
	if err != nil {
		logRetentionErr(fmt.Sprintf("purge layer %s of tenant %s", layerID, tenant), err)
		return false
	}
	if ok {
		r.redeletePurgedVersions(ctx, tenant, versions)
	}
	return ok
}

// deleteLayerVectors deletes every vector of the layer: the rows that record
// the layer, and, on a managed backend whose IDs the per-layer keys changed,
// the vector under the old ID of each of the layer's re-key entries, which
// the purge then removes with the layer's rows. No vector is deleted by its
// tenant, artifact ID, and version alone, so another layer's copy of a
// version keeps its vector. A nil backend has nothing to delete unless the
// configured backend did not open.
//
// Spec: §8.4, §13.4 (Key migrations)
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
	old, ok := vector.OldIDsOf(r.vec)
	if !ok {
		return nil
	}
	entries, err := r.st.ListLayerVectorRekey(ctx, tenant, layerID)
	if err != nil {
		return fmt.Errorf("list the layer's re-key entries: %w", err)
	}
	for _, e := range entries {
		if err := old.DeleteOldID(ctx, tenant, e.Layer, e.ArtifactID, e.Version); err != nil {
			return fmt.Errorf("delete the old vector of %s@%s: %w", e.ArtifactID, e.Version, err)
		}
	}
	return nil
}

// rekeyedBackend reports whether the backend is a managed one whose IDs the
// per-layer keys changed, where the re-key drain runs.
func (r storeRetention) rekeyedBackend() bool {
	if r.vec == nil {
		return false
	}
	_, ok := vector.OldIDsOf(r.vec)
	return ok
}

// layerVersions returns, on a backend where the re-key drain runs, the
// versions the layer holds before its purge, for redeletePurgedVersions. A
// failed read is logged and the purge deletes nothing again.
func (r storeRetention) layerVersions(ctx context.Context, tenant, layerID string) []store.ManifestRecord {
	if !r.rekeyedBackend() {
		return nil
	}
	rows, err := r.st.ListManifestsIncludingDeleted(ctx, tenant)
	if err != nil {
		logRetentionErr("read the versions of layer "+layerID+" of tenant "+tenant, err)
		return nil
	}
	var out []store.ManifestRecord
	for _, m := range rows {
		if m.Layer == layerID {
			out = append(out, m)
		}
	}
	return out
}

// redeletePurgedVersions runs after a purge transaction on a managed backend
// whose IDs the per-layer keys changed. The re-key drain can write a purged
// row's vector under its new ID after the purge deleted the row's vectors
// and finish before the purge transaction removes the row and its entry,
// which leaves that vector with no row. It deletes the vector of each purged
// version whose row is still gone, read in the same pass, so a version that a
// registration or an ingest stored again after the purge keeps the vector
// its write produced; it then writes again the vector of each deleted version
// that the store serves by then, so a row stored again between the read and
// the delete does not stay without its vector. A failure is logged: such a
// vector matches no search, because no servable row holds its key.
//
// Spec: §8.4, §13.4 (Key migrations)
func (r storeRetention) redeletePurgedVersions(ctx context.Context, tenant string, versions []store.ManifestRecord) {
	if len(versions) == 0 || !r.rekeyedBackend() {
		return
	}
	deleted, err := r.deletePurgedVersions(ctx, tenant, versions)
	if err != nil {
		log.Printf("store retention: delete the vectors of purged rows again: %s", r.redact.text(err))
	}
	r.rewriteServedVectors(ctx, tenant, store.RemovedRows{Versions: deleted})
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
	// purgeOfDeprecatedVersions is the purge of a tenant's versions
	// deprecated before the end of their retention window.
	purgeOfDeprecatedVersions purgeKind = "deprecated_versions"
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
	case purgeOfDeprecatedVersions:
		log.Printf("store retention: purge of the deprecated versions of tenant %s deferred (a version of layer %s kept its vector): %s", tenant, layerID, reason)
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
