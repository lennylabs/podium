package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/lennylabs/podium/pkg/vector"
)

// The parts of vector-keys-1. Each part captures the re-key work list of its
// tenants, backfills the collocated vector tables the run reached, and, as the
// key part, rebuilds their keys. A part is recorded only after the run reached
// and checked those tables. A run whose parts are all recorded still checks
// the key of every collocated table it reaches, and runs every part again
// when a key is in the old form, so a record written by a run that could not
// see a table does not leave that table in the old form for good.

// dropRepairTables are the tables of the per-tenant marks of the vector
// repair that the per-layer keys replace. No build reads them.
var dropRepairTables = []string{"vector_layer_marks", "vector_layer_repairs"}

// collocatedKeyChanges returns what the key part of a collocated table would
// change, read without writing.
func collocatedKeyChanges(ctx context.Context, km vector.KeyMigrator) ([]string, error) {
	vtx, err := km.BeginKeyPart(ctx)
	if err != nil {
		return nil, err
	}
	defer rollbackTx(vtx)
	return vtx.KeyChanges(ctx)
}

// oldVectorKey returns what the key parts of the tables the run reached would
// change, so a run whose vector-keys-1 records exist runs every part again
// when a table still holds the old key. A database the run did not reach is
// skipped (§13.4).
//
// Spec: §13.4 (Key migrations)
func oldVectorKey(ctx context.Context, vec VectorKeyTarget) ([]string, error) {
	var out []string
	for _, tb := range vec.Tables {
		changes, err := collocatedKeyChanges(ctx, tb.Migrator)
		if err != nil {
			return nil, fmt.Errorf("store: check the vector key: %w", err)
		}
		out = append(out, changes...)
	}
	return out, nil
}

// sharedTable returns the table in the SQLite store's database, if any.
func (v VectorKeyTarget) sharedTable() *VectorTable {
	for i := range v.Tables {
		if v.Tables[i].SharesDatabase {
			return &v.Tables[i]
		}
	}
	return nil
}

// claimPart claims a part through ex: it inserts the part's record and, for a
// re-run, deletes the record first, so a concurrent run waits on the record
// and then finds the part's work done. It reports whether this run holds the
// part.
func claimPart(ctx context.Context, ex keyTx, dialect, record string, rerun, auditMarker bool) (bool, error) {
	ph := placeholders(dialect, 2)
	table := "data_migrations"
	stamp := any(recordStamp())
	conflict := ` ON CONFLICT (name) DO NOTHING`
	if dialect == `?` {
		stamp = recordStamp().Format(time.RFC3339Nano)
		conflict = ""
	} else {
		table = "public.data_migrations"
	}
	if rerun {
		if _, err := ex.ExecContext(ctx, `DELETE FROM `+table+` WHERE name = `+ph[0], record); err != nil {
			return false, err
		}
	}
	insert := `INSERT INTO ` + table + ` (name, applied_at) VALUES (` + ph[0] + `, ` + ph[1] + `)` + conflict
	if dialect == `?` {
		insert = `INSERT OR IGNORE INTO ` + table + ` (name, applied_at) VALUES (?, ?)`
	}
	claimed, err := rowsChanged(ex.ExecContext(ctx, insert, record, stamp))
	if err != nil || !claimed {
		return false, err
	}
	// Spec: §13.4 (Rollback floors) — the part commits with the floor of the
	// build that ran it, and a refused part rolls the floor back with it.
	return true, recordFloor(ctx, ex, dialect, auditMarker)
}

// sqliteCapture reports the capture of the work list when the store holds a
// manifest row and, with write set, writes one entry per row and drops the
// repair's tables. A re-run, which a table with the old key causes once the
// part is recorded, captures nothing: the part's first run captured the rows
// while the manifest transitional index stood, and writes have since removed
// the entries they no longer need.
//
// Spec: §13.4 (Key migrations)
func sqliteCapture(ctx context.Context, q keyTx, write, rerun bool) ([]string, error) {
	if rerun {
		return nil, nil
	}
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
func (s *SQLite) vectorKeysChanges(ctx context.Context, vec VectorKeyTarget, rerun, copies bool) ([]string, error) {
	changes, err := sqliteCapture(ctx, s.faultable(s.db), false, rerun)
	if err != nil {
		return nil, err
	}
	for _, tb := range vec.Tables {
		c, err := s.tableChanges(ctx, tb, copies)
		if err != nil {
			return nil, err
		}
		changes = append(changes, c...)
	}
	return changes, nil
}

// tableChanges lists what the part must change in one table, read without
// writing.
func (s *SQLite) tableChanges(ctx context.Context, tb VectorTable, copies bool) ([]string, error) {
	vtx, err := tb.Migrator.BeginKeyPart(ctx)
	if err != nil {
		return nil, err
	}
	defer rollbackTx(vtx)
	q := keyTx(s.faultable(s.db))
	if tb.SharesDatabase {
		q = s.faultable(vtx)
	}
	changes, _, _, err := sqliteCollocatedWork(ctx, vtx, q, copies)
	return changes, err
}

// sqliteCollocatedWork plans the backfill of every tenant that holds a vector
// and the key rebuild, reading the vectors through vtx and the manifest and
// DOMAIN.md keys through q.
func sqliteCollocatedWork(ctx context.Context, vtx vector.KeyPartTx, q keyTx, copies bool) ([]string, []tenantVectorPlan, []string, error) {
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
	keyChanges = withTransitionalIndex(keyChanges, copies)
	return append(changes, keyChanges...), plans, keyChanges, nil
}

// runVectorKeysPart runs the SQLite store's one part of vector-keys-1. Each
// table in a database of its own commits there first. Then, with sqlite-vec
// in the store's database, the claim, the capture, the backfill, the key
// rebuild, and the record are one transaction of that database; without it,
// one store transaction claims, captures, and records. A re-run claims the
// part again although its record exists.
//
// Spec: §13.4 (Key migrations)
func (s *SQLite) runVectorKeysPart(ctx context.Context, allowChanges, rerun, copies bool, vec VectorKeyTarget) (KeyPart, bool, error) {
	part := KeyPart{Record: KeyMigrationVectorKeys}
	var changes []string
	for _, tb := range vec.Tables {
		if tb.SharesDatabase {
			continue
		}
		c, err := s.runSeparateTable(ctx, part, allowChanges, copies, tb)
		if err != nil {
			return part, false, err
		}
		changes = append(changes, c...)
	}
	if shared := vec.sharedTable(); shared != nil {
		return s.runSharedPart(ctx, part, allowChanges, rerun, copies, *shared, changes)
	}
	return s.runRecordPart(ctx, part, allowChanges, rerun, func(ex keyTx) ([]string, error) {
		captured, err := sqliteCapture(ctx, ex, true, rerun)
		return append(changes, captured...), err
	})
}

// runSeparateTable backfills a table in a database other than the store's,
// reading the keys from the store, rebuilds its key, and commits there.
func (s *SQLite) runSeparateTable(ctx context.Context, part KeyPart, allowChanges, copies bool, tb VectorTable) ([]string, error) {
	vtx, err := tb.Migrator.BeginKeyPart(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: begin %s: %w", part.Record, err)
	}
	defer rollbackTx(vtx)
	changes, plans, keyChanges, err := sqliteCollocatedWork(ctx, vtx, s.faultable(s.db), copies)
	if err != nil {
		return nil, fmt.Errorf("store: check %s: %w", part.Record, err)
	}
	return changes, commitTablePart(ctx, vtx, KeyPart{Record: part.Record, Changes: changes}, allowChanges, s.recordFloorNow, func() error {
		return applyVectorPlans(ctx, vtx, plans, keyChanges)
	})
}

// commitTablePart refuses a part with changes when allowChanges is false, and
// otherwise applies the part's work in vtx and commits it. floor, when set,
// records the build's rollback floor in the metadata store before vtx
// commits: a part in a vector database of its own cannot share a transaction
// with the metadata store, so its floor commits first, and a part that fails
// after that leaves only the floor. A part whose vtx is the metadata store's
// own transaction passes nil, because its claim recorded the floor in vtx.
//
// Spec: §13.4 (Rollback floors)
func commitTablePart(ctx context.Context, vtx vector.KeyPartTx, part KeyPart, allowChanges bool, floor func(context.Context) error, apply func() error) error {
	if !allowChanges {
		if err := refuseChanges([]KeyPart{part}); err != nil {
			return err
		}
	}
	if err := apply(); err != nil {
		return fmt.Errorf("store: %s: %w", part.Record, err)
	}
	if floor != nil {
		if err := floor(ctx); err != nil {
			return err
		}
	}
	if err := beforeKeyPartCommit(part.Record); err != nil {
		return err
	}
	if err := vtx.Commit(); err != nil {
		return fmt.Errorf("store: commit %s: %w", part.Record, err)
	}
	return nil
}

// runSharedPart runs the part in one transaction of the store's database,
// which holds the sqlite-vec table: the claim, the backfill, the key rebuild,
// the capture, and the record. earlier are the changes of the tables in other
// databases.
func (s *SQLite) runSharedPart(ctx context.Context, part KeyPart, allowChanges, rerun, copies bool, tb VectorTable, earlier []string) (KeyPart, bool, error) {
	vtx, err := tb.Migrator.BeginKeyPart(ctx)
	if err != nil {
		return part, false, fmt.Errorf("store: begin %s: %w", part.Record, err)
	}
	defer rollbackTx(vtx)
	q := s.faultable(vtx)
	claimed, err := claimPart(ctx, q, `?`, part.Record, rerun, s.newAtOpen)
	if err != nil || !claimed {
		return part, false, err
	}
	changes, plans, keyChanges, err := sqliteCollocatedWork(ctx, vtx, q, copies)
	if err != nil {
		return part, false, fmt.Errorf("store: check %s: %w", part.Record, err)
	}
	captured, err := sqliteCapture(ctx, q, true, rerun)
	if err != nil {
		return part, false, fmt.Errorf("store: %s: %w", part.Record, err)
	}
	part.Changes = append(append(earlier, changes...), captured...)
	err = commitTablePart(ctx, vtx, part, allowChanges, nil, func() error { return applyVectorPlans(ctx, vtx, plans, keyChanges) })
	return part, err == nil, err
}

// runRecordPart runs a part whose work is in the metadata store: one
// transaction claims the part, runs work, which returns what it changed, and
// commits. A part another run committed is skipped unless rerun is set. With
// allowChanges false a part with work is refused and its transaction rolled
// back.
func (s *SQLite) runRecordPart(ctx context.Context, part KeyPart, allowChanges, rerun bool, work func(keyTx) ([]string, error)) (KeyPart, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return part, false, fmt.Errorf("store: begin %s: %w", part.Record, err)
	}
	defer func() { _ = tx.Rollback() }()
	ex := s.faultable(tx)
	claimed, err := claimPart(ctx, ex, `?`, part.Record, rerun, s.newAtOpen)
	if err != nil || !claimed {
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
// nothing, and neither does a part re-run because a table holds the old
// key once the part is recorded (§13.4).
func pgCapture(ctx context.Context, q keyTx, pt pgKeyPart, write bool) ([]string, error) {
	if pt.ident == "" || pt.recorded {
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
func (p *Postgres) pgVectorKeysChanges(ctx context.Context, pt pgKeyPart, vec VectorKeyTarget, schemas map[string]bool, copies bool) ([]string, error) {
	changes, err := pgCapture(ctx, p.faultable(p.db), pt, false)
	if err != nil {
		return nil, err
	}
	for _, tb := range vec.Tables {
		c, err := pgTableChanges(ctx, tb.Migrator, p.faultable(p.db), pt, schemas, copies)
		if err != nil {
			return nil, err
		}
		changes = append(changes, c...)
	}
	return changes, nil
}

// pgTableChanges lists what one part must change in one table, read without
// writing.
func pgTableChanges(ctx context.Context, km vector.KeyMigrator, q keyTx, pt pgKeyPart, schemas map[string]bool, copies bool) ([]string, error) {
	vtx, err := km.BeginKeyPart(ctx)
	if err != nil {
		return nil, err
	}
	defer rollbackTx(vtx)
	changes, _, err := pgCollocatedWork(ctx, vtx, q, pt, schemas, copies)
	return changes, err
}

// pgCollocatedWork plans one Postgres part on a collocated table: the
// backfill of the part's tenant, or, for the key part, the deletion of the
// vectors of every tenant that holds no org schema, whose rows no manifest
// row holds, and the key rebuild. It returns the changes and the work that
// applies them.
func pgCollocatedWork(ctx context.Context, vtx vector.KeyPartTx, q keyTx, pt pgKeyPart, schemas map[string]bool, copies bool) ([]string, func() error, error) {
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
	keyChanges = withTransitionalIndex(keyChanges, copies)
	return append(changes, keyChanges...), func() error { return applyVectorPlans(ctx, vtx, plans, keyChanges) }, nil
}

// runVectorKeysPart runs one Postgres part of vector-keys-1. On each
// collocated table the part's vector work commits in the vector database
// under its advisory lock; then one metadata transaction claims the part,
// captures the tenant's work list, and records the part. A part another run
// committed is skipped unless rerun is set, which claims it again.
//
// Spec: §13.4 (Key migrations)
func (p *Postgres) runVectorKeysPart(ctx context.Context, pt pgKeyPart, allowChanges, rerun, copies bool, vec VectorKeyTarget, schemas map[string]bool) (KeyPart, bool, error) {
	part := KeyPart{Record: pt.record}
	var changes []string
	for _, tb := range vec.Tables {
		c, err := p.runPgTable(ctx, part, pt, allowChanges, copies, tb, schemas)
		if err != nil {
			return part, false, err
		}
		changes = append(changes, c...)
	}
	return p.runPgRecordPart(ctx, part, allowChanges, rerun, func(ex keyTx) ([]string, error) {
		captured, err := pgCapture(ctx, ex, pt, true)
		return append(changes, captured...), err
	})
}

// runPgTable runs one Postgres part's work on one table and commits it in the
// vector database.
func (p *Postgres) runPgTable(ctx context.Context, part KeyPart, pt pgKeyPart, allowChanges, copies bool, tb VectorTable, schemas map[string]bool) ([]string, error) {
	vtx, err := tb.Migrator.BeginKeyPart(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: begin %s: %w", part.Record, err)
	}
	defer rollbackTx(vtx)
	changes, apply, err := pgCollocatedWork(ctx, vtx, p.faultable(p.db), pt, schemas, copies)
	if err != nil {
		return nil, fmt.Errorf("store: check %s: %w", part.Record, err)
	}
	return changes, commitTablePart(ctx, vtx, KeyPart{Record: part.Record, Changes: changes}, allowChanges, p.recordFloorNow, apply)
}

// runPgRecordPart runs a part whose work is in the metadata store: one
// transaction lifts the statement timeout, claims the part, runs work, and
// commits. A part another run committed is skipped unless rerun is set. With
// allowChanges false a part with work is refused and its transaction rolled
// back.
func (p *Postgres) runPgRecordPart(ctx context.Context, part KeyPart, allowChanges, rerun bool, work func(keyTx) ([]string, error)) (KeyPart, bool, error) {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return part, false, fmt.Errorf("store: begin %s: %w", part.Record, err)
	}
	defer func() { _ = tx.Rollback() }()
	ex := p.faultable(tx)
	if _, err := ex.ExecContext(ctx, `SET LOCAL statement_timeout = 0`); err != nil {
		return part, false, fmt.Errorf("store: begin %s: %w", part.Record, err)
	}
	claimed, err := claimPart(ctx, ex, `$`, part.Record, rerun, p.newAtOpen)
	if err != nil || !claimed {
		return part, false, err
	}
	return finishRecordPart(ctx, tx, ex, part, allowChanges, work)
}
