package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/lennylabs/podium/pkg/vector"
)

// The parts of vector-keys-1. Each part captures the re-key work list of its
// tenants, backfills the collocated vector table that the store's databases
// hold, and, as the key part, rebuilds that table's key. A part is recorded
// only after it reached and checked that table. A run whose parts are all
// recorded still checks the key of a collocated table it reaches, and runs
// the parts again when the key is in the old form, so a record written
// without the table, by a run that could not see it, does not leave the
// table in the old form for good.

// dropRepairTables are the tables of the per-tenant marks of the vector
// repair that the per-layer keys replace. No build reads them.
var dropRepairTables = []string{"vector_layer_marks", "vector_layer_repairs"}

// collocatedKeyChanges returns what the key part of the collocated table
// would change, read without writing.
func collocatedKeyChanges(ctx context.Context, km vector.KeyMigrator) ([]string, error) {
	vtx, err := km.BeginKeyPart(ctx)
	if err != nil {
		return nil, err
	}
	defer rollbackTx(vtx)
	return vtx.KeyChanges(ctx)
}

// sqliteCapture reports the capture of the work list when the store holds a
// manifest row and, with write set, writes one entry per row and drops the
// repair's tables.
func sqliteCapture(ctx context.Context, q keyTx, write bool) ([]string, error) {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM manifests)`).Scan(&n); err != nil {
		return nil, err
	}
	if write {
		for _, table := range dropRepairTables {
			if _, err := q.ExecContext(ctx, `DROP TABLE IF EXISTS `+table); err != nil {
				return nil, err
			}
		}
	}
	if n == 0 {
		return nil, nil
	}
	if write {
		if _, err := q.ExecContext(ctx, `INSERT OR IGNORE INTO vector_rekey (`+rekeyColumns+`)
			SELECT `+rekeyColumns+` FROM manifests`); err != nil {
			return nil, err
		}
	}
	return []string{changeVectorRekey}, nil
}

// vectorKeysChanges lists what the SQLite store's vector-keys-1 part must
// change, read without writing.
func (s *SQLite) vectorKeysChanges(ctx context.Context, vec VectorKeyTarget) ([]string, error) {
	if err := vec.unavailable(KeyMigrationVectorKeys); err != nil {
		return nil, err
	}
	captured, err := sqliteCapture(ctx, faultable(s.db), false)
	if err != nil || vec.Collocated == nil {
		return captured, err
	}
	vtx, err := vec.Collocated.BeginKeyPart(ctx)
	if err != nil {
		return nil, err
	}
	defer rollbackTx(vtx)
	q := keyTx(faultable(s.db))
	if vec.SharesDatabase {
		q = faultable(vtx)
	}
	changes, _, _, err := sqliteCollocatedWork(ctx, vtx, q)
	return append(changes, captured...), err
}

// sqliteCollocatedWork plans the backfill of every tenant that holds a vector
// and the key rebuild, reading the vectors through vtx and the manifest and
// DOMAIN.md keys through q.
func sqliteCollocatedWork(ctx context.Context, vtx vector.KeyPartTx, q keyTx) ([]string, []tenantVectorPlan, []string, error) {
	tenants, err := vtx.Tenants(ctx)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("list the tenants of the vectors: %w", err)
	}
	var changes []string
	var plans []tenantVectorPlan
	for _, t := range tenants {
		plan, err := planVectorTenant(ctx, vtx, q, `?`, "manifests", "domains", t)
		if err != nil {
			return nil, nil, nil, err
		}
		if c := plan.changes(); c != nil {
			changes = append(changes, t+": "+c[0])
			plans = append(plans, plan)
		}
	}
	keyChanges, err := vtx.KeyChanges(ctx)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("check the vector key: %w", err)
	}
	return append(changes, keyChanges...), plans, keyChanges, nil
}

// runVectorKeysPart runs the SQLite store's one part of vector-keys-1. With
// sqlite-vec in the store's database, the claim, the capture, the backfill
// of every tenant, the key rebuild, and the record are one transaction of
// that database. With a collocated table in another database, the part
// commits there first and then claims, captures, and records in the store.
// Without one, one store transaction claims, captures, and records. A rerun,
// which finds the record present, runs the part's work again.
//
// Spec: §13.4 (Key migrations)
func (s *SQLite) runVectorKeysPart(ctx context.Context, allowChanges, rerun bool, vec VectorKeyTarget) (KeyPart, bool, error) {
	part := KeyPart{Record: KeyMigrationVectorKeys}
	if err := vec.unavailable(part.Record); err != nil {
		return part, false, err
	}
	capture := func(ex keyTx) ([]string, error) { return sqliteCapture(ctx, ex, true) }
	if vec.Collocated == nil {
		return s.runRecordPart(ctx, part, allowChanges, rerun, capture)
	}
	vtx, err := vec.Collocated.BeginKeyPart(ctx)
	if err != nil {
		return part, false, fmt.Errorf("store: begin %s: %w", part.Record, err)
	}
	defer rollbackTx(vtx)
	q := keyTx(faultable(s.db))
	if vec.SharesDatabase {
		q = faultable(vtx)
		claimed, err := rowsChanged(q.ExecContext(ctx, `INSERT OR IGNORE INTO data_migrations (name, applied_at) VALUES (?, ?)`,
			part.Record, recordStamp().Format(time.RFC3339Nano)))
		if err != nil || (!claimed && !rerun) {
			return part, false, err
		}
	}
	changes, plans, keyChanges, err := sqliteCollocatedWork(ctx, vtx, q)
	if err != nil {
		return part, false, fmt.Errorf("store: check %s: %w", part.Record, err)
	}
	if vec.SharesDatabase {
		captured, err := capture(q)
		if err != nil {
			return part, false, fmt.Errorf("store: %s: %w", part.Record, err)
		}
		changes = append(changes, captured...)
	}
	part.Changes = changes
	if !allowChanges {
		if err := refuseChanges([]KeyPart{part}); err != nil {
			return part, false, err
		}
	}
	if err := applyVectorPlans(ctx, vtx, plans, keyChanges); err != nil {
		return part, false, fmt.Errorf("store: %s: %w", part.Record, err)
	}
	if err := beforeKeyPartCommit(part.Record); err != nil {
		return part, false, err
	}
	if err := vtx.Commit(); err != nil {
		return part, false, fmt.Errorf("store: commit %s: %w", part.Record, err)
	}
	if vec.SharesDatabase {
		return part, true, nil
	}
	return s.runRecordPart(ctx, KeyPart{Record: part.Record}, allowChanges, rerun, func(ex keyTx) ([]string, error) {
		captured, err := capture(ex)
		return append(changes, captured...), err
	})
}

// runRecordPart runs a part whose work is in the metadata store: one
// transaction claims the part by inserting its record, runs work, which
// returns what it changed, and commits. A part another run committed is
// skipped unless rerun is set. With allowChanges false a part with work is
// refused and its transaction rolled back.
func (s *SQLite) runRecordPart(ctx context.Context, part KeyPart, allowChanges, rerun bool, work func(keyTx) ([]string, error)) (KeyPart, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return part, false, fmt.Errorf("store: begin %s: %w", part.Record, err)
	}
	defer func() { _ = tx.Rollback() }()
	ex := faultable(tx)
	claimed, err := rowsChanged(ex.ExecContext(ctx, `INSERT OR IGNORE INTO data_migrations (name, applied_at) VALUES (?, ?)`,
		part.Record, recordStamp().Format(time.RFC3339Nano)))
	if err != nil || (!claimed && !rerun) {
		return part, false, err
	}
	return finishRecordPart(ctx, tx, ex, part, allowChanges, work)
}

// finishRecordPart runs work in the part's transaction, refuses a part with
// work when allowChanges is false, which rolls back the claim and the work,
// and commits otherwise.
func finishRecordPart(ctx context.Context, tx *sql.Tx, ex keyTx, part KeyPart, allowChanges bool, work func(keyTx) ([]string, error)) (KeyPart, bool, error) {
	var err error
	if part.Changes, err = work(ex); err != nil {
		return part, false, fmt.Errorf("store: %s: %w", part.Record, err)
	}
	if !allowChanges {
		if err := refuseChanges([]KeyPart{part}); err != nil {
			return part, false, err
		}
	}
	if err := beforeKeyPartCommit(part.Record); err != nil {
		return part, false, err
	}
	if err := tx.Commit(); err != nil {
		return part, false, fmt.Errorf("store: commit %s: %w", part.Record, err)
	}
	return part, true, nil
}

// pgVectorKeysParts lists the parts of vector-keys-1: one per org schema
// that holds a manifest table, and then the key part.
func pgVectorKeysParts(lk []pgKeyPart) []pgKeyPart {
	var parts []pgKeyPart
	for _, pt := range lk {
		if pt.ident == "" {
			continue
		}
		parts = append(parts, pgKeyPart{record: KeyMigrationVectorKeys + "/" + pt.tenantID, ident: pt.ident, tenantID: pt.tenantID})
	}
	return append(parts, pgKeyPart{record: vectorKeysKeyRecord})
}

// schemaTenants returns the tenants of the parts that name an org schema.
func schemaTenants(parts []pgKeyPart) map[string]bool {
	out := map[string]bool{}
	for _, pt := range parts {
		if pt.ident != "" {
			out[pt.tenantID] = true
		}
	}
	return out
}

// pgCapture reports the capture of a tenant part's work list when the
// tenant holds a manifest row and, with write set, writes one entry per row
// and drops the repair's tables of the schema. The key part captures
// nothing.
func pgCapture(ctx context.Context, q keyTx, pt pgKeyPart, write bool) ([]string, error) {
	if pt.ident == "" {
		return nil, nil
	}
	var any bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM `+pt.ident+`.manifests)`).Scan(&any); err != nil {
		return nil, err
	}
	if write {
		for _, table := range dropRepairTables {
			if _, err := q.ExecContext(ctx, `DROP TABLE IF EXISTS `+pt.ident+`.`+table); err != nil {
				return nil, err
			}
		}
	}
	if !any {
		return nil, nil
	}
	if write {
		if _, err := q.ExecContext(ctx, `INSERT INTO public.vector_rekey (`+rekeyColumns+`)
			SELECT `+rekeyColumns+` FROM `+pt.ident+`.manifests ON CONFLICT DO NOTHING`); err != nil {
			return nil, err
		}
	}
	return []string{changeVectorRekey}, nil
}

// pgVectorKeysChanges lists what one Postgres part of vector-keys-1 must
// change, read without writing.
func (p *Postgres) pgVectorKeysChanges(ctx context.Context, pt pgKeyPart, vec VectorKeyTarget, schemas map[string]bool) ([]string, error) {
	if err := vec.unavailable(pt.record); err != nil {
		return nil, err
	}
	captured, err := pgCapture(ctx, faultable(p.db), pt, false)
	if err != nil || vec.Collocated == nil {
		return captured, err
	}
	vtx, err := vec.Collocated.BeginKeyPart(ctx)
	if err != nil {
		return nil, err
	}
	defer rollbackTx(vtx)
	changes, _, err := pgCollocatedWork(ctx, vtx, faultable(p.db), pt, schemas)
	return append(changes, captured...), err
}

// pgCollocatedWork plans one Postgres part on a collocated table: the
// backfill of the part's tenant, or, for the key part, the deletion of the
// vectors of every tenant that holds no org schema, whose rows no manifest
// row holds, and the key rebuild. It returns the changes and the work that
// applies them.
func pgCollocatedWork(ctx context.Context, vtx vector.KeyPartTx, q keyTx, pt pgKeyPart, schemas map[string]bool) ([]string, func() error, error) {
	if pt.ident != "" {
		plan, err := planVectorTenant(ctx, vtx, q, `$`, pt.ident+".manifests", pt.ident+".domains", pt.tenantID)
		if err != nil {
			return nil, nil, err
		}
		return plan.changes(), func() error { return applyVectorPlans(ctx, vtx, []tenantVectorPlan{plan}, nil) }, nil
	}
	tenants, err := vtx.Tenants(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("list the tenants of the vectors: %w", err)
	}
	var changes []string
	var plans []tenantVectorPlan
	for _, t := range tenants {
		if schemas[t] {
			continue
		}
		rows, err := vtx.Rows(ctx, t)
		if err != nil {
			return nil, nil, fmt.Errorf("read the vectors of tenant %s: %w", t, err)
		}
		plan := planTenantVectors(t, rows, nil, nil)
		if c := plan.changes(); c != nil {
			changes = append(changes, t+": "+c[0])
			plans = append(plans, plan)
		}
	}
	keyChanges, err := vtx.KeyChanges(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("check the vector key: %w", err)
	}
	return append(changes, keyChanges...), func() error { return applyVectorPlans(ctx, vtx, plans, keyChanges) }, nil
}

// runVectorKeysPart runs one Postgres part of vector-keys-1. On a collocated
// table the part's vector work commits in the vector database under its
// advisory lock; then one metadata transaction claims the part, captures the
// tenant's work list, and records the part. A part another run committed is
// skipped unless rerun is set.
//
// Spec: §13.4 (Key migrations)
func (p *Postgres) runVectorKeysPart(ctx context.Context, pt pgKeyPart, allowChanges, rerun bool, vec VectorKeyTarget, schemas map[string]bool) (KeyPart, bool, error) {
	part := KeyPart{Record: pt.record}
	if err := vec.unavailable(part.Record); err != nil {
		return part, false, err
	}
	var changes []string
	if vec.Collocated != nil {
		vtx, err := vec.Collocated.BeginKeyPart(ctx)
		if err != nil {
			return part, false, fmt.Errorf("store: begin %s: %w", part.Record, err)
		}
		defer rollbackTx(vtx)
		c, apply, err := pgCollocatedWork(ctx, vtx, faultable(p.db), pt, schemas)
		if err != nil {
			return part, false, fmt.Errorf("store: check %s: %w", part.Record, err)
		}
		part.Changes = c
		if !allowChanges {
			if err := refuseChanges([]KeyPart{part}); err != nil {
				return part, false, err
			}
		}
		if err := apply(); err != nil {
			return part, false, fmt.Errorf("store: %s: %w", part.Record, err)
		}
		if err := beforeKeyPartCommit(part.Record); err != nil {
			return part, false, err
		}
		if err := vtx.Commit(); err != nil {
			return part, false, fmt.Errorf("store: commit %s: %w", part.Record, err)
		}
		changes = c
	}
	return p.runPgRecordPart(ctx, KeyPart{Record: part.Record}, allowChanges, rerun, func(ex keyTx) ([]string, error) {
		captured, err := pgCapture(ctx, ex, pt, true)
		return append(changes, captured...), err
	})
}

// runPgRecordPart runs a part whose work is in the metadata store: one
// transaction lifts the statement timeout, claims the part by inserting its
// record, runs work, and commits. A part another run committed is skipped
// unless rerun is set. With allowChanges false a part with work is refused
// and its transaction rolled back.
func (p *Postgres) runPgRecordPart(ctx context.Context, part KeyPart, allowChanges, rerun bool, work func(keyTx) ([]string, error)) (KeyPart, bool, error) {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return part, false, fmt.Errorf("store: begin %s: %w", part.Record, err)
	}
	defer func() { _ = tx.Rollback() }()
	ex := faultable(tx)
	if _, err := ex.ExecContext(ctx, `SET LOCAL statement_timeout = 0`); err != nil {
		return part, false, fmt.Errorf("store: begin %s: %w", part.Record, err)
	}
	claimed, err := rowsChanged(ex.ExecContext(ctx, `
		INSERT INTO public.data_migrations (name, applied_at) VALUES ($1, $2) ON CONFLICT (name) DO NOTHING`,
		part.Record, recordStamp()))
	if err != nil || (!claimed && !rerun) {
		return part, false, err
	}
	return finishRecordPart(ctx, tx, ex, part, allowChanges, work)
}

// oldVectorKey reports whether a collocated table the run reaches holds its
// key in the old form although the store records vector-keys-1, and returns
// what the key part would change.
func oldVectorKey(ctx context.Context, vec VectorKeyTarget) ([]string, error) {
	if vec.Collocated == nil || vec.Unavailable != nil {
		return nil, nil
	}
	changes, err := collocatedKeyChanges(ctx, vec.Collocated)
	if err != nil {
		return nil, fmt.Errorf("store: check the vector key: %w", err)
	}
	return changes, nil
}
