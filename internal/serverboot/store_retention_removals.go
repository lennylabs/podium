package serverboot

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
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
		// A shutdown that cancels the sweep stops it between tenants.
		if ctx.Err() != nil {
			return
		}
		due, err := store.SelectExpiredRemovals(ctx, r.st, t.ID, cutoff)
		if err != nil {
			logRetentionErr("purge removed artifacts of tenant "+t.ID, err)
			continue
		}
		purged += r.purgeTenantRows(ctx, purgeOfRemovedVersions, t.ID, due, func() (int, error) {
			return r.st.PurgeExpiredArtifactRemovals(ctx, t.ID, due)
		})
	}
	if purged > 0 {
		log.Printf("store retention: purged %d removed artifact version(s)", purged)
	}
}

// purgeExpiredDeprecated purges, tenant by tenant, the versions deprecated
// before cutoff, after it deletes their vectors, as purgeExpiredRemovals
// purges removed versions: each version's vector under its layer, the vector
// under the old ID of its re-key entry on a managed backend, and the entry
// with the row. A tenant whose deletion fails, or whose purge meets a backend
// that did not open, is deferred alone with the purge kind
// deprecated_versions.
//
// Spec: §8.4, §13.4 (Key migrations)
func (r storeRetention) purgeExpiredDeprecated(ctx context.Context, cutoff time.Time) {
	tenants, err := r.st.ListTenants(ctx)
	if err != nil {
		logRetentionErr("purge deprecated versions: list tenants", err)
		return
	}
	purged := 0
	for _, t := range tenants {
		if ctx.Err() != nil {
			return
		}
		versions, err := store.SelectExpiredDeprecated(ctx, r.st, t.ID, cutoff)
		if err != nil {
			logRetentionErr("purge deprecated versions of tenant "+t.ID, err)
			continue
		}
		purged += r.purgeTenantRows(ctx, purgeOfDeprecatedVersions, t.ID, store.RemovedRows{Versions: versions}, func() (int, error) {
			return r.st.PurgeDeprecatedVersions(ctx, t.ID, versions, cutoff)
		})
	}
	if purged > 0 {
		log.Printf("store retention: purged %d deprecated artifact version(s)", purged)
	}
}

// purgeTenantRows deletes the vectors of one tenant's selected rows, purges
// exactly those rows through purge, and returns the number of versions it
// purged. A deletion that fails defers the tenant's purge of that kind.
// Whatever the outcome (a purge, a deferral, a purge error, or a shutdown that
// cancelled ctx), it then writes again the vectors of the rows whose vectors
// it deleted and that the store serves, because no later sweep selects a
// served row.
//
// Spec: §8.4
func (r storeRetention) purgeTenantRows(ctx context.Context, kind purgeKind, tenant string, due store.RemovedRows, purge func() (int, error)) int {
	deleted, layerID, err := r.deleteRemovalVectors(ctx, tenant, due)
	defer r.rewriteServedVectors(ctx, tenant, deleted)
	if err != nil {
		r.deferPurge(ctx, kind, tenant, layerID, err)
		return 0
	}
	n, err := purge()
	if err != nil {
		logRetentionErr(fmt.Sprintf("purge the %s of tenant %s", strings.ReplaceAll(string(kind), "_", " "), tenant), err)
		return 0
	}
	if n > 0 {
		r.redeletePurgedVersions(ctx, tenant, due.Versions)
	}
	return n
}

// deletePurgedVersions deletes the vector of each given version whose row is
// gone, under its layer, and returns the versions whose deletion it started.
// A version whose row exists, because the purge kept it or a registration or
// an ingest stored it again, keeps its vector.
func (r storeRetention) deletePurgedVersions(ctx context.Context, tenant string, versions []store.ManifestRecord) ([]store.ManifestRecord, error) {
	rows, err := r.st.ListManifestsIncludingDeleted(ctx, tenant)
	if err != nil {
		return nil, err
	}
	kept := make(map[[3]string]bool, len(rows))
	for _, m := range rows {
		kept[[3]string{m.Layer, m.ArtifactID, m.Version}] = true
	}
	var deleted []store.ManifestRecord
	for _, m := range versions {
		if kept[[3]string{m.Layer, m.ArtifactID, m.Version}] {
			continue
		}
		deleted = append(deleted, m)
		if err := r.vec.Delete(ctx, tenant, m.Layer, m.ArtifactID, m.Version); err != nil {
			return deleted, err
		}
	}
	return deleted, nil
}

// servedVectorWriter writes again the vectors of the rows the store serves
// among the ones it is given. The registry implements it.
type servedVectorWriter interface {
	RewriteServedVectors(ctx context.Context, tenantID string, rows store.RemovedRows) []core.ReembedFailure
}

// rewriteServedVectors writes again the vector of each row in deleted that
// the store serves: an ingest that stored the row between the selection and
// the purge can have written its vector before the sweep deleted it, and the
// purge keeps a served row. After a shutdown cancelled ctx it writes on a
// context detached from the cancellation whose deadline is the end of the
// writers' shutdown phase, the time the shutdown stops waiting for the sweep.
// Each row it cannot write is logged and stays without a vector
// until a re-embed, as after an ingest whose embedding failed.
//
// Spec: §8.4
func (r storeRetention) rewriteServedVectors(ctx context.Context, tenant string, deleted store.RemovedRows) {
	if r.rewrite == nil || r.vec == nil || (len(deleted.Versions) == 0 && len(deleted.Domains) == 0) {
		return
	}
	if ctx.Err() != nil {
		end := time.Now().Add(defaultShutdownTimeout)
		if r.shutdownDeadline != nil {
			end = r.shutdownDeadline()
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(context.WithoutCancel(ctx), end)
		defer cancel()
	}
	for _, f := range r.rewrite.RewriteServedVectors(ctx, tenant, deleted) {
		log.Printf("store retention: write the vector of %s@%s in tenant %s again: %s; it is served without a vector until `podium admin reembed` writes it",
			f.ArtifactID, f.Version, tenant, r.redact.text(errors.New(f.Reason)))
	}
}

// deleteRemovalVectors deletes the vector of each version, under the layer
// the version names, and, when the version holds a re-key entry, the vector
// under the entry's old ID, which the purge then removes with the row; and
// the domain embedding of each DOMAIN.md record, under the layer the record
// names. It returns the rows whose deletion it started, the failing one
// included, because a deletion that failed can have removed part of what it
// deletes, and the layer of the row whose deletion failed, for the deferral
// report. A nil backend has nothing to delete unless the configured backend
// did not open.
//
// Spec: §8.4, §13.4 (Key migrations)
func (r storeRetention) deleteRemovalVectors(ctx context.Context, tenant string, due store.RemovedRows) (store.RemovedRows, string, error) {
	var deleted store.RemovedRows
	if len(due.Versions) == 0 && len(due.Domains) == 0 {
		return deleted, "", nil
	}
	if r.vec == nil {
		if !r.vecOpenFailed {
			return deleted, "", nil
		}
		if len(due.Versions) > 0 {
			return deleted, due.Versions[0].Layer, errVectorBackendUnavailable
		}
		return deleted, due.Domains[0].Layer, errVectorBackendUnavailable
	}
	old, rekeyed := vector.OldIDsOf(r.vec)
	for _, m := range due.Versions {
		deleted.Versions = append(deleted.Versions, m)
		if err := r.vec.Delete(ctx, tenant, m.Layer, m.ArtifactID, m.Version); err != nil {
			return deleted, m.Layer, fmt.Errorf("delete the vector of %s@%s: %w", m.ArtifactID, m.Version, err)
		}
		if !rekeyed {
			continue
		}
		if err := r.deleteEntryOldID(ctx, old, tenant, m); err != nil {
			return deleted, m.Layer, err
		}
	}
	for _, d := range due.Domains {
		deleted.Domains = append(deleted.Domains, d)
		version := core.DomainVectorVersion(d.Layer)
		if err := r.vec.Delete(ctx, tenant, d.Layer, d.Path, version); err != nil {
			return deleted, d.Layer, fmt.Errorf("delete the vector of %s@%s: %w", d.Path, version, err)
		}
	}
	return deleted, "", nil
}

// deleteEntryOldID deletes the vector under the old ID of m's re-key entry,
// when m holds one.
//
// Spec: §8.4, §13.4 (Key migrations)
func (r storeRetention) deleteEntryOldID(ctx context.Context, old vector.OldIDs, tenant string, m store.ManifestRecord) error {
	pending, err := r.st.VectorRekeyPending(ctx, tenant, m.Layer, m.ArtifactID, m.Version)
	if err != nil {
		return fmt.Errorf("read the re-key entry of %s@%s: %w", m.ArtifactID, m.Version, err)
	}
	if !pending {
		return nil
	}
	if err := old.DeleteOldID(ctx, tenant, m.Layer, m.ArtifactID, m.Version); err != nil {
		return fmt.Errorf("delete the old vector of %s@%s: %w", m.ArtifactID, m.Version, err)
	}
	return nil
}

// retryPendingDomainEmbeddingDeletes deletes, in every tenant, each DOMAIN.md
// embedding marked as pending deletion and clears its mark once the vector
// store confirms the deletion. An ingest marks an embedding before it stores
// a new, changed, or revived record on a backend whose ingest embeds no
// DOMAIN.md; a deletion that failed there is retried here and by the layer's
// next ingest, so the mark never outlives a working backend. search_domains
// reads no marked embedding in the meantime.
//
// Spec: §4.7 (Domain embeddings)
func (r storeRetention) retryPendingDomainEmbeddingDeletes(ctx context.Context) {
	if r.vec == nil {
		return
	}
	tenants, err := r.st.ListTenants(ctx)
	if err != nil {
		logRetentionErr("retry pending DOMAIN.md embedding deletions: list tenants", err)
		return
	}
	for _, t := range tenants {
		pending, err := r.st.ListDomainEmbeddingsPending(ctx, t.ID)
		if err != nil {
			logRetentionErr("retry pending DOMAIN.md embedding deletions of tenant "+t.ID, err)
			continue
		}
		for _, k := range pending {
			err := r.vec.Delete(ctx, t.ID, k.Layer, k.Path, core.DomainVectorVersion(k.Layer))
			if err == nil {
				err = r.st.SetDomainEmbeddingPending(ctx, t.ID, k, false)
			}
			if err != nil {
				log.Printf("store retention: delete the DOMAIN.md embedding of %s in layer %s of tenant %s: %s; it stays pending",
					k.Path, k.Layer, t.ID, r.redact.text(err))
			}
		}
	}
}
