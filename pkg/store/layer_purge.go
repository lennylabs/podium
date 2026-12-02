package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// The per-layer purge of the §8.4 store retention sweep. The sweep deletes a
// layer's vectors from the vector backend before it purges the layer's
// records, and it defers only the layer whose vector deletion failed, so it
// purges layer by layer rather than every expired layer in one statement.

// RemovedRows are the soft-deleted rows of a registered layer that the §8.4
// sweep purges from one tenant: the versions and the DOMAIN.md records it
// selected and deleted the vectors of, and the cutoff before which its
// tombstoned dependency edges, which carry no vector, are purged.
type RemovedRows struct {
	Versions []ManifestRecord
	Domains  []StoredDomain
	// EdgesBefore is the cutoff of the dependency edges.
	EdgesBefore time.Time
}

// SelectExpiredRemovals returns the tenant's versions and DOMAIN.md records
// soft-deleted before `before` in a layer the store does not hold
// soft-deleted, which PurgeExpiredArtifactRemovals purges; the sweep deletes
// their vectors first. The selection compares times in Go, so it is the one
// set the vector deletion and the purge both act on.
//
// Spec: §8.4
func SelectExpiredRemovals(ctx context.Context, s Store, tenantID string, before time.Time) (RemovedRows, error) {
	rows := RemovedRows{EdgesBefore: before}
	unregistered, err := s.ListDeletedLayerConfigs(ctx, tenantID)
	if err != nil {
		return rows, fmt.Errorf("list unregistered layers: %w", err)
	}
	skip := make(map[string]bool, len(unregistered))
	for _, cfg := range unregistered {
		skip[cfg.ID] = true
	}
	expired := func(deletedAt *time.Time, layerID string) bool {
		return deletedAt != nil && deletedAt.Before(before) && !skip[layerID]
	}
	manifests, err := s.ListManifestsIncludingDeleted(ctx, tenantID)
	if err != nil {
		return rows, fmt.Errorf("list versions: %w", err)
	}
	for _, m := range manifests {
		if expired(m.DeletedAt, m.Layer) {
			rows.Versions = append(rows.Versions, m)
		}
	}
	domains, err := s.ListDomainsIncludingDeleted(ctx, tenantID)
	if err != nil {
		return rows, fmt.Errorf("list DOMAIN.md records: %w", err)
	}
	for _, d := range domains {
		if expired(d.DeletedAt, d.Layer) {
			rows.Domains = append(rows.Domains, d)
		}
	}
	return rows, nil
}

// PurgeExpiredLayer hard-deletes one soft-deleted layer of the memory store.
//
// Spec: §8.4
func (s *Memory) PurgeExpiredLayer(_ context.Context, tenantID, layerID string, before time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := layerKey(tenantID, layerID)
	cfg, ok := s.layers[key]
	if !ok || cfg.DeletedAt == nil || !cfg.DeletedAt.Before(before) {
		return false, nil
	}
	delete(s.layers, key)
	s.purgeLayerRowsLocked(tenantID, layerID)
	for pk, p := range s.vectorPending {
		if p.TenantID == tenantID && p.Layer == layerID {
			delete(s.vectorPending, pk)
		}
	}
	s.deleteRekeyLocked(func(k vectorRekeyKey) bool { return k.tenantID == tenantID && k.layer == layerID })
	for k := range s.domainEmbeddingsPending {
		if k.tenantID == tenantID && k.layer == layerID {
			delete(s.domainEmbeddingsPending, k)
		}
	}
	s.deleteLayerUsageLocked(tenantID, layerID)
	s.sweepAttestationsLocked()
	return true, nil
}

// PurgeExpiredArtifactRemovals hard-deletes the listed versions and DOMAIN.md
// records that are still soft-deleted in a layer the store does not hold
// soft-deleted, and the tenant's dependency edges tombstoned before
// rows.EdgesBefore in such a layer. A soft-deleted layer's rows go with the
// layer's own purge, after its vectors. It returns the number of versions
// removed.
//
// Spec: §7.3.1 (Removed artifacts), §8.4
func (s *Memory) PurgeExpiredArtifactRemovals(_ context.Context, tenantID string, rows RemovedRows) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	unregistered := func(layerID string) bool {
		cfg, ok := s.layers[layerKey(tenantID, layerID)]
		return ok && cfg.DeletedAt != nil
	}
	n := 0
	for _, v := range rows.Versions {
		key := mkey(tenantID, v.ArtifactID, v.Version)
		if rec, ok := s.manifests[key]; ok && rec.Layer == v.Layer && rec.DeletedAt != nil && !unregistered(v.Layer) {
			delete(s.manifests, key)
			s.deleteRekeyKeyLocked(vectorRekeyKey{tenantID, v.Layer, v.ArtifactID, v.Version})
			n++
		}
	}
	for _, d := range rows.Domains {
		key := domainKey{tenantID: tenantID, layer: d.Layer, path: d.Path}
		if rec, ok := s.domains[key]; ok && rec.deletedAt != nil && !unregistered(d.Layer) {
			delete(s.domains, key)
			delete(s.domainEmbeddingsPending, key)
		}
	}
	kept := s.deps[tenantID][:0]
	for _, e := range s.deps[tenantID] {
		if e.deletedAt == nil || !e.deletedAt.Before(rows.EdgesBefore) || unregistered(e.edge.Layer) {
			kept = append(kept, e)
		}
	}
	s.deps[tenantID] = kept
	s.sweepAttestationsLocked()
	return n, nil
}

// txBeginner is what purgeTx opens its transaction on: a *sql.DB or a
// *sql.Conn pinned to an organization schema.
type txBeginner interface {
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

// purgeTx runs fn and then the dialect's attestation sweep in one
// transaction on db, and commits when both succeed.
func purgeTx(ctx context.Context, db txBeginner, dialect string, fn func(*sql.Tx) (bool, error)) (bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	sweep := sweepAttestations
	if dialect == `$` {
		sweep = pgSweepAttestations
	}
	changed, err := fn(tx)
	if err == nil && changed {
		err = sweep(ctx, tx)
	}
	if err != nil || !changed {
		return false, err
	}
	return true, tx.Commit()
}

// PurgeExpiredLayer hard-deletes one soft-deleted layer of the SQLite store
// in one transaction.
//
// Spec: §8.4
func (s *SQLite) PurgeExpiredLayer(ctx context.Context, tenantID, layerID string, before time.Time) (bool, error) {
	return purgeTx(ctx, s.db, `?`, func(tx *sql.Tx) (bool, error) {
		return purgeLayerTx(ctx, tx, `?`, tenantID, layerID, before)
	})
}

// PurgeExpiredArtifactRemovals hard-deletes the SQLite store's listed rows
// and expired edges, as the memory store's does.
//
// Spec: §7.3.1 (Removed artifacts), §8.4
func (s *SQLite) PurgeExpiredArtifactRemovals(ctx context.Context, tenantID string, rows RemovedRows) (int, error) {
	return purgeRemovals(ctx, s.db, `?`, tenantID, rows)
}

// purgeRemovals runs the removed-row purge in one transaction on db.
func purgeRemovals(ctx context.Context, db txBeginner, dialect, tenantID string, rows RemovedRows) (int, error) {
	n := 0
	_, err := purgeTx(ctx, db, dialect, func(tx *sql.Tx) (bool, error) {
		var err error
		n, err = purgeRemovalsTx(ctx, tx, dialect, tenantID, rows)
		return true, err
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// PurgeExpiredLayer hard-deletes one soft-deleted layer of the Postgres
// store, in the tenant's schema, in one transaction.
//
// Spec: §8.4
func (p *Postgres) PurgeExpiredLayer(ctx context.Context, tenantID, layerID string, before time.Time) (bool, error) {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return false, err
	}
	defer release()
	return purgeTx(ctx, conn, `$`, func(tx *sql.Tx) (bool, error) {
		return purgeLayerTx(ctx, tx, `$`, tenantID, layerID, before)
	})
}

// PurgeExpiredArtifactRemovals hard-deletes, in the tenant's schema, the
// listed rows and expired edges, as the memory store's does.
//
// Spec: §7.3.1 (Removed artifacts), §8.4
func (p *Postgres) PurgeExpiredArtifactRemovals(ctx context.Context, tenantID string, rows RemovedRows) (int, error) {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	defer release()
	return purgeRemovals(ctx, conn, `$`, tenantID, rows)
}

// placeholders returns the n bind placeholders of the dialect: "?" for
// SQLite, "$1".."$n" for Postgres.
func placeholders(dialect string, n int) []string {
	out := make([]string, n)
	for i := range out {
		if dialect == `?` {
			out[i] = `?`
			continue
		}
		out[i] = `$` + string(rune('1'+i))
	}
	return out
}

// purgeLayerTx deletes one layer that was soft-deleted before cutoff, with
// every row it contributed, live or soft-deleted (layerRowTables), its usage
// counts, its vector outbox rows, and its pending DOMAIN.md embedding
// deletions, and reports whether it found such a layer. On Postgres it takes
// the per-tenant lock before it reads the layer row, the order §8.4 fixes, so
// a restore or a registration of the layer that commits first is seen and the
// layer is not purged.
func purgeLayerTx(ctx context.Context, tx *sql.Tx, dialect, tenantID, layerID string, cutoff time.Time) (bool, error) {
	if dialect == `$` {
		if err := pgLockTenantLayers(ctx, tx); err != nil {
			return false, err
		}
	}
	ph := placeholders(dialect, 3)
	var one int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM layer_configs
		WHERE tenant_id = `+ph[0]+` AND id = `+ph[1]+` AND deleted_at IS NOT NULL AND `+timeKey(dialect, "deleted_at")+` < `+ph[2],
		tenantID, layerID, timeBound(dialect, cutoff)).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	ph = placeholders(dialect, 2)
	var stmts []string
	for _, table := range layerRowTables {
		stmts = append(stmts, `DELETE FROM `+table+` WHERE tenant_id = `+ph[0]+` AND layer = `+ph[1])
	}
	stmts = append(stmts,
		`DELETE FROM vector_pending WHERE tenant_id = `+ph[0]+` AND layer = `+ph[1],
		// Spec: §13.4 (Key migrations) — the purge removes the re-key entries
		// of the rows it removes; the sweep deleted their old IDs first.
		`DELETE FROM vector_rekey WHERE tenant_id = `+ph[0]+` AND layer = `+ph[1],
		`DELETE FROM domain_embeddings_pending WHERE tenant_id = `+ph[0]+` AND layer = `+ph[1],
		`DELETE FROM layer_configs WHERE tenant_id = `+ph[0]+` AND id = `+ph[1])
	// A Postgres organization schema created before the §8.7 usage table
	// existed has none, so the purge checks for it first.
	usage := true
	if dialect == `$` {
		if err := tx.QueryRowContext(ctx, `SELECT to_regclass('usage_daily') IS NOT NULL`).Scan(&usage); err != nil {
			return false, err
		}
	}
	if usage {
		stmts = append(stmts, `DELETE FROM usage_daily WHERE tenant_id = `+ph[0]+` AND layer = `+ph[1])
	}
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt, tenantID, layerID); err != nil {
			return false, err
		}
	}
	return true, nil
}

// purgeRemovalsTx deletes the listed versions and DOMAIN.md records that are
// still soft-deleted in a registered layer, and the dependency edges
// tombstoned before rows.EdgesBefore in a registered layer, and returns the
// number of versions it deleted.
func purgeRemovalsTx(ctx context.Context, tx *sql.Tx, dialect, tenantID string, rows RemovedRows) (int, error) {
	n := 0
	ph := placeholders(dialect, 4)
	for _, v := range rows.Versions {
		res, err := tx.ExecContext(ctx, `
			DELETE FROM manifests
			WHERE tenant_id = `+ph[0]+` AND layer = `+ph[1]+` AND artifact_id = `+ph[2]+` AND version = `+ph[3]+`
			  AND deleted_at IS NOT NULL AND `+layerNotUnregistered("manifests"),
			tenantID, v.Layer, v.ArtifactID, v.Version)
		if err != nil {
			return 0, err
		}
		gone, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		n += int(gone)
		// Spec: §13.4 (Key migrations) — the entry of a removed row goes
		// with it; the sweep deleted its old ID first. The entry of a row
		// the purge kept stays.
		if gone > 0 {
			if _, err := tx.ExecContext(ctx, `DELETE FROM vector_rekey WHERE tenant_id = `+ph[0]+` AND layer = `+ph[1]+
				` AND artifact_id = `+ph[2]+` AND version = `+ph[3], tenantID, v.Layer, v.ArtifactID, v.Version); err != nil {
				return 0, err
			}
		}
	}
	ph = placeholders(dialect, 3)
	for _, d := range rows.Domains {
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM domains
			WHERE tenant_id = `+ph[0]+` AND layer = `+ph[1]+` AND path = `+ph[2]+`
			  AND deleted_at IS NOT NULL AND `+layerNotUnregistered("domains"),
			tenantID, d.Layer, d.Path); err != nil {
			return 0, err
		}
		// The pending deletion of a purged record's embedding goes with it;
		// a record stored again since the selection keeps its mark.
		args := []any{tenantID, d.Layer, d.Path}
		if dialect == `?` {
			args = append(args, args...)
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM domain_embeddings_pending
			WHERE tenant_id = `+ph[0]+` AND layer = `+ph[1]+` AND path = `+ph[2]+`
			  AND NOT EXISTS (SELECT 1 FROM domains d
				WHERE d.tenant_id = `+ph[0]+` AND d.layer = `+ph[1]+` AND d.path = `+ph[2]+`)`,
			args...); err != nil {
			return 0, err
		}
	}
	ph = placeholders(dialect, 2)
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM dependencies
		WHERE tenant_id = `+ph[0]+` AND deleted_at IS NOT NULL AND `+timeKey(dialect, "deleted_at")+` < `+ph[1]+`
		  AND `+layerNotUnregistered("dependencies"), tenantID, timeBound(dialect, rows.EdgesBefore)); err != nil {
		return 0, err
	}
	return n, nil
}
