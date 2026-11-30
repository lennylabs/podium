package store

import (
	"context"
	"database/sql"
	"time"
)

// The per-layer purge of the §8.4 store retention sweep. The sweep deletes a
// layer's vectors from the vector backend before it purges the layer's
// records, and it defers only the layer whose vector deletion failed, so it
// purges layer by layer rather than every expired layer in one statement.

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
	for mk, rec := range s.manifests {
		if rec.TenantID == tenantID && rec.Layer == layerID && rec.DeletedAt != nil {
			delete(s.manifests, mk)
		}
	}
	for pk, p := range s.vectorPending {
		if p.TenantID == tenantID && p.Layer == layerID {
			delete(s.vectorPending, pk)
		}
	}
	s.deleteLayerUsageLocked(tenantID, layerID)
	s.sweepAttestationsLocked()
	return true, nil
}

// PurgeExpiredArtifactRemovals hard-deletes the memory store's manifest rows
// tombstoned before the cutoff whose layer is not soft-deleted.
//
// Spec: §7.3.1 (Removed artifacts), §8.4
func (s *Memory) PurgeExpiredArtifactRemovals(_ context.Context, before time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for mk, rec := range s.manifests {
		if rec.DeletedAt == nil || !rec.DeletedAt.Before(before) {
			continue
		}
		if cfg, ok := s.layers[layerKey(rec.TenantID, rec.Layer)]; ok && cfg.DeletedAt != nil {
			continue
		}
		delete(s.manifests, mk)
		n++
	}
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
		return purgeLayerTx(ctx, tx, `?`, tenantID, layerID, before.UTC().Format(time.RFC3339Nano))
	})
}

// PurgeExpiredArtifactRemovals hard-deletes the SQLite store's manifest rows
// tombstoned before the cutoff whose layer is not soft-deleted.
//
// Spec: §7.3.1 (Removed artifacts), §8.4
func (s *SQLite) PurgeExpiredArtifactRemovals(ctx context.Context, before time.Time) (int, error) {
	return purgeRemovals(ctx, s.db, `?`, before.UTC().Format(time.RFC3339Nano))
}

// purgeRemovals runs the removed-artifact purge in one transaction on db.
func purgeRemovals(ctx context.Context, db txBeginner, dialect string, cutoff any) (int, error) {
	n := 0
	_, err := purgeTx(ctx, db, dialect, func(tx *sql.Tx) (bool, error) {
		var err error
		n, err = purgeRemovalsTx(ctx, tx, dialect, cutoff)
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
		return purgeLayerTx(ctx, tx, `$`, tenantID, layerID, before.UTC())
	})
}

// PurgeExpiredArtifactRemovals hard-deletes, in every organization schema,
// the manifest rows tombstoned before the cutoff whose layer is not
// soft-deleted.
//
// Spec: §7.3.1 (Removed artifacts), §8.4
func (p *Postgres) PurgeExpiredArtifactRemovals(ctx context.Context, before time.Time) (int, error) {
	idents, err := p.listOrgSchemas(ctx)
	total := 0
	for _, ident := range idents {
		if err != nil {
			break
		}
		var n int
		n, err = p.purgeRemovalsInSchema(ctx, ident, before.UTC())
		total += n
	}
	return total, err
}

// purgeRemovalsInSchema runs the removed-artifact purge in one schema.
func (p *Postgres) purgeRemovalsInSchema(ctx context.Context, ident string, cutoff time.Time) (int, error) {
	conn, err := p.db.Conn(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, `SET search_path TO `+ident+`, public`); err != nil {
		return 0, err
	}
	return purgeRemovals(ctx, conn, `$`, cutoff)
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
// its soft-deleted manifest rows, its usage counts, and its vector outbox
// rows, and reports whether it found such a layer.
func purgeLayerTx(ctx context.Context, tx *sql.Tx, dialect, tenantID, layerID string, cutoff any) (bool, error) {
	ph := placeholders(dialect, 3)
	var one int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM layer_configs
		WHERE tenant_id = `+ph[0]+` AND id = `+ph[1]+` AND deleted_at IS NOT NULL AND deleted_at < `+ph[2],
		tenantID, layerID, cutoff).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	ph = placeholders(dialect, 2)
	stmts := []string{
		`DELETE FROM manifests WHERE tenant_id = ` + ph[0] + ` AND layer = ` + ph[1] + ` AND deleted_at IS NOT NULL`,
		`DELETE FROM vector_pending WHERE tenant_id = ` + ph[0] + ` AND layer = ` + ph[1],
		`DELETE FROM layer_configs WHERE tenant_id = ` + ph[0] + ` AND id = ` + ph[1],
	}
	// A Postgres organization schema created before the §8.7 usage table
	// existed has none; purgeExpiredLayerUsage makes the same check.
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

// purgeRemovalsTx deletes the manifest rows tombstoned before cutoff whose
// layer has no soft-deleted layer row.
func purgeRemovalsTx(ctx context.Context, tx *sql.Tx, dialect string, cutoff any) (int, error) {
	ph := placeholders(dialect, 1)
	res, err := tx.ExecContext(ctx, `
		DELETE FROM manifests
		WHERE deleted_at IS NOT NULL AND deleted_at < `+ph[0]+`
		  AND NOT EXISTS (
			SELECT 1 FROM layer_configs lc
			WHERE lc.tenant_id = manifests.tenant_id AND lc.id = manifests.layer
			  AND lc.deleted_at IS NOT NULL)`, cutoff)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}
