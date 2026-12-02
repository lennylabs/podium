package store

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"time"

	"github.com/lennylabs/podium/pkg/vector"
)

// KeyMigrationVectorKeys names the §13.4 key migration that keys the §4.7
// vectors by layer. On SQLite its one part records itself under the name; on
// Postgres each tenant's part records "vector-keys-1/<tenant-id>" and the key
// part, which runs after every tenant part, records "vector-keys-1/key".
//
// Spec: §13.4 (Key migrations)
const KeyMigrationVectorKeys = "vector-keys-1"

// vectorKeysKeyRecord is the record of the Postgres key part.
const vectorKeysKeyRecord = KeyMigrationVectorKeys + "/key"

// VectorKeyTarget is the vector store as the vector-keys-1 migration reaches
// it. The zero value is a registry with no vector backend, or one whose rows
// the migration does not reach, such as the in-process memory backend: each
// part then writes only its record.
type VectorKeyTarget struct {
	// Collocated is a collocated backend (pgvector, sqlite-vec), whose rows
	// each tenant's part backfills in place and whose key the key part
	// rebuilds.
	Collocated vector.KeyMigrator
	// SharesDatabase reports that Collocated's tables live in the metadata
	// store's SQLite database, so the part's record joins the part's
	// transaction there. Otherwise each part commits in the vector database
	// and then writes its record.
	SharesDatabase bool
	// Managed reports a managed backend (Pinecone, Qdrant Cloud, Weaviate
	// Cloud), whose rows each tenant's part captures in the re-key work list.
	Managed bool
	// Unavailable, when set, is why a configured collocated backend cannot
	// be reached. Every missing part of vector-keys-1 then fails with it and
	// writes nothing, so no part is recorded whose vectors it did not change.
	Unavailable error
}

// unavailable returns the error of a part that cannot reach its vector
// store, or nil.
func (v VectorKeyTarget) unavailable(record string) error {
	if v.Unavailable == nil {
		return nil
	}
	return fmt.Errorf("store: %s: %w", record, v.Unavailable)
}

// The change names a vector-keys-1 part reports.
const (
	changeVectorBackfill = "vector layers"
	changeVectorRekey    = "vector_rekey entries"
)

// tenantVectorPlan is what a collocated tenant part changes: the rows that
// record no layer and the layer each receives, and the rows it deletes.
type tenantVectorPlan struct {
	tenantID string
	assign   []vector.LayerAssignment
	drop     []vector.RowKey
}

func (p tenantVectorPlan) changes() []string {
	if len(p.assign) == 0 && len(p.drop) == 0 {
		return nil
	}
	return []string{changeVectorBackfill + " (" + strconv.Itoa(len(p.assign)) + " assigned, " + strconv.Itoa(len(p.drop)) + " deleted)"}
}

// planTenantVectors decides, for the tenant's vector rows, which keep their
// key, which receive a layer, and which go, from the keys of the tenant's
// manifest rows and DOMAIN.md records, soft-deleted ones included:
//
//   - A DOMAIN.md vector at the version "@domain", which a release before
//     per-layer DOMAIN.md vectors wrote and no read uses, is deleted.
//   - A DOMAIN.md vector at "@domain:<layer>" is kept while that layer's
//     record at the path exists, and receives the layer when it records none;
//     otherwise it is deleted.
//   - An artifact vector that records no layer receives the layer of the one
//     manifest row that holds its artifact ID and version, which the
//     transitional unique index makes one row, and is deleted when no row
//     holds it.
//   - An artifact vector that records a layer is kept while a manifest row
//     of that layer holds it, and is deleted otherwise.
//
// Spec: §4.7 (Vectors written before per-layer keys), §13.4 (Key migrations)
func planTenantVectors(tenantID string, rows, manifests []vector.RowKey, domains map[[2]string]bool) tenantVectorPlan {
	plan := tenantVectorPlan{tenantID: tenantID}
	held := make(map[vector.RowKey]bool, len(manifests))
	layerOf := make(map[[2]string]string, len(manifests))
	for _, m := range manifests {
		held[m] = true
		layerOf[[2]string{m.ArtifactID, m.Version}] = m.Layer
	}
	for _, r := range rows {
		if r.Version == vector.LegacyDomainVersion {
			plan.drop = append(plan.drop, r)
			continue
		}
		if layer, ok := vector.DomainLayer(r.Version); ok {
			switch {
			case !domains[[2]string{layer, r.ArtifactID}] || (r.Layer != "" && r.Layer != layer):
				plan.drop = append(plan.drop, r)
			case r.Layer == "":
				plan.assign = append(plan.assign, vector.LayerAssignment{Row: r, Layer: layer})
			}
			continue
		}
		if r.Layer != "" {
			if !held[r] {
				plan.drop = append(plan.drop, r)
			}
			continue
		}
		layer, ok := layerOf[[2]string{r.ArtifactID, r.Version}]
		switch {
		case !ok:
			plan.drop = append(plan.drop, r)
		case layer != "":
			plan.assign = append(plan.assign, vector.LayerAssignment{Row: r, Layer: layer})
		}
	}
	return plan
}

// tenantKeys reads the keys of the tenant's manifest rows and DOMAIN.md
// records, soft-deleted ones included, through q. manifests and domains name
// the tables; on SQLite they hold every tenant, so the reads filter by
// tenant.
func tenantKeys(ctx context.Context, q keyTx, dialect, manifests, domains, tenantID string) ([]vector.RowKey, map[[2]string]bool, error) {
	ph := placeholders(dialect, 1)[0]
	rows, err := q.QueryContext(ctx, `SELECT layer, artifact_id, version FROM `+manifests+` WHERE tenant_id = `+ph, tenantID)
	if err != nil {
		return nil, nil, err
	}
	var keys []vector.RowKey
	for rows.Next() {
		var k vector.RowKey
		if err := rows.Scan(&k.Layer, &k.ArtifactID, &k.Version); err != nil {
			_ = rows.Close()
			return nil, nil, err
		}
		keys = append(keys, k)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	held := map[[2]string]bool{}
	if dialect == `$` {
		// An org schema that an earlier release provisioned in part may hold
		// no DOMAIN.md table, and then no DOMAIN.md vector has a record.
		exists, err := pgRelationExists(ctx, q, domains)
		if err != nil || !exists {
			return keys, held, err
		}
	}
	rows, err = q.QueryContext(ctx, `SELECT layer, path FROM `+domains+` WHERE tenant_id = `+ph, tenantID)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var layer, path string
		if err := rows.Scan(&layer, &path); err != nil {
			return nil, nil, err
		}
		held[[2]string{layer, path}] = true
	}
	return keys, held, rows.Err()
}

// planVectorTenant reads one tenant's rows through vtx and its keys through
// q, and returns its plan.
func planVectorTenant(ctx context.Context, vtx vector.KeyPartTx, q keyTx, dialect, manifests, domains, tenantID string) (tenantVectorPlan, error) {
	rows, err := vtx.Rows(ctx, tenantID)
	if err != nil {
		return tenantVectorPlan{}, fmt.Errorf("read the vectors of tenant %s: %w", tenantID, err)
	}
	keys, held, err := tenantKeys(ctx, q, dialect, manifests, domains, tenantID)
	if err != nil {
		return tenantVectorPlan{}, fmt.Errorf("read the keys of tenant %s: %w", tenantID, err)
	}
	return planTenantVectors(tenantID, rows, keys, held), nil
}

// applyVectorPlans backfills every plan through vtx and then changes the key.
func applyVectorPlans(ctx context.Context, vtx vector.KeyPartTx, plans []tenantVectorPlan, keyChanges []string) error {
	for _, p := range plans {
		if err := vtx.Backfill(ctx, p.tenantID, p.assign, p.drop); err != nil {
			return fmt.Errorf("backfill the vectors of tenant %s: %w", p.tenantID, err)
		}
	}
	if err := vtx.RebuildKey(ctx, keyChanges); err != nil {
		return fmt.Errorf("rebuild the vector key: %w", err)
	}
	return nil
}

// rollbackTx rolls back vtx, ignoring the error of a transaction that
// already ended.
func rollbackTx(vtx vector.KeyPartTx) { _ = vtx.Rollback() }

// vectorKeysChanges lists what the SQLite store's vector-keys-1 part must
// change, read without writing.
func (s *SQLite) vectorKeysChanges(ctx context.Context, vec VectorKeyTarget) ([]string, error) {
	if err := vec.unavailable(KeyMigrationVectorKeys); err != nil {
		return nil, err
	}
	if vec.Collocated == nil {
		return s.managedChanges(ctx, faultable(s.db), vec)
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
	return changes, err
}

// managedChanges reports the capture of the work list when the backend is
// managed and the store holds a manifest row.
func (s *SQLite) managedChanges(ctx context.Context, q keyTx, vec VectorKeyTarget) ([]string, error) {
	if !vec.Managed {
		return nil, nil
	}
	var any int
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM manifests)`).Scan(&any); err != nil {
		return nil, err
	}
	if any == 0 {
		return nil, nil
	}
	return []string{changeVectorRekey}, nil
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
// sqlite-vec in the store's database, the claim, the backfill of every
// tenant, the key rebuild, and the record are one transaction of that
// database. With a collocated backend in another database, the part commits
// there first and then writes its record. With a managed backend, one
// transaction claims the part and captures the work list.
//
// Spec: §13.4 (Key migrations)
func (s *SQLite) runVectorKeysPart(ctx context.Context, allowChanges bool, vec VectorKeyTarget) (KeyPart, bool, error) {
	part := KeyPart{Record: KeyMigrationVectorKeys}
	if err := vec.unavailable(part.Record); err != nil {
		return part, false, err
	}
	if vec.Collocated == nil {
		return s.runRecordPart(ctx, part, allowChanges, func(ex keyTx) ([]string, error) {
			changes, err := s.managedChanges(ctx, ex, vec)
			if err != nil || changes == nil {
				return changes, err
			}
			_, err = ex.ExecContext(ctx, `INSERT OR IGNORE INTO vector_rekey (`+rekeyColumns+`)
				SELECT `+rekeyColumns+` FROM manifests`)
			return changes, err
		})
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
		if err != nil || !claimed {
			return part, false, err
		}
	}
	changes, plans, keyChanges, err := sqliteCollocatedWork(ctx, vtx, q)
	if err != nil {
		return part, false, fmt.Errorf("store: check %s: %w", part.Record, err)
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
	ran, err := s.writeRecord(ctx, part.Record)
	return part, ran, err
}

// runRecordPart runs a part whose work is in the metadata store: one
// transaction claims the part by inserting its record, runs work, which
// returns what it changed, and commits. With allowChanges false a part with
// work is refused and its transaction rolled back.
func (s *SQLite) runRecordPart(ctx context.Context, part KeyPart, allowChanges bool, work func(keyTx) ([]string, error)) (KeyPart, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return part, false, fmt.Errorf("store: begin %s: %w", part.Record, err)
	}
	defer func() { _ = tx.Rollback() }()
	ex := faultable(tx)
	claimed, err := rowsChanged(ex.ExecContext(ctx, `INSERT OR IGNORE INTO data_migrations (name, applied_at) VALUES (?, ?)`,
		part.Record, recordStamp().Format(time.RFC3339Nano)))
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

// writeRecord writes the record of a part that committed in another
// database, and reports whether this run wrote it.
func (s *SQLite) writeRecord(ctx context.Context, record string) (bool, error) {
	ok, err := rowsChanged(faultable(s.db).ExecContext(ctx, `INSERT OR IGNORE INTO data_migrations (name, applied_at) VALUES (?, ?)`,
		record, recordStamp().Format(time.RFC3339Nano)))
	if err != nil {
		return false, fmt.Errorf("store: record %s: %w", record, err)
	}
	return ok, nil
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

// pgVectorKeysChanges lists what one Postgres part of vector-keys-1 must
// change, read without writing.
func (p *Postgres) pgVectorKeysChanges(ctx context.Context, pt pgKeyPart, vec VectorKeyTarget) ([]string, error) {
	if err := vec.unavailable(pt.record); err != nil {
		return nil, err
	}
	if vec.Collocated == nil {
		return pgManagedChanges(ctx, faultable(p.db), pt, vec)
	}
	vtx, err := vec.Collocated.BeginKeyPart(ctx)
	if err != nil {
		return nil, err
	}
	defer rollbackTx(vtx)
	changes, _, err := pgCollocatedWork(ctx, vtx, faultable(p.db), pt)
	return changes, err
}

// pgManagedChanges reports the capture of the tenant's work list when the
// backend is managed and the tenant holds a manifest row.
func pgManagedChanges(ctx context.Context, q keyTx, pt pgKeyPart, vec VectorKeyTarget) ([]string, error) {
	if !vec.Managed || pt.ident == "" {
		return nil, nil
	}
	var any bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM `+pt.ident+`.manifests)`).Scan(&any); err != nil {
		return nil, err
	}
	if !any {
		return nil, nil
	}
	return []string{changeVectorRekey}, nil
}

// pgCollocatedWork plans one Postgres part on a collocated backend: the
// backfill of the part's tenant, or, for the key part, the key rebuild. It
// returns the changes, the plan, and the key changes.
func pgCollocatedWork(ctx context.Context, vtx vector.KeyPartTx, q keyTx, pt pgKeyPart) ([]string, func() error, error) {
	if pt.ident == "" {
		keyChanges, err := vtx.KeyChanges(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("check the vector key: %w", err)
		}
		return keyChanges, func() error { return applyVectorPlans(ctx, vtx, nil, keyChanges) }, nil
	}
	plan, err := planVectorTenant(ctx, vtx, q, `$`, pt.ident+".manifests", pt.ident+".domains", pt.tenantID)
	if err != nil {
		return nil, nil, err
	}
	return plan.changes(), func() error { return applyVectorPlans(ctx, vtx, []tenantVectorPlan{plan}, nil) }, nil
}

// runVectorKeysPart runs one Postgres part of vector-keys-1. On a collocated
// backend the part runs in the vector database under its advisory lock and
// then writes its record; otherwise one metadata transaction claims the part
// and, on a managed backend, captures the tenant's work list.
//
// Spec: §13.4 (Key migrations)
func (p *Postgres) runVectorKeysPart(ctx context.Context, pt pgKeyPart, allowChanges bool, vec VectorKeyTarget) (KeyPart, bool, error) {
	part := KeyPart{Record: pt.record}
	if err := vec.unavailable(part.Record); err != nil {
		return part, false, err
	}
	if vec.Collocated == nil {
		return p.runPgRecordPart(ctx, part, allowChanges, func(ex keyTx) ([]string, error) {
			changes, err := pgManagedChanges(ctx, ex, pt, vec)
			if err != nil || changes == nil {
				return changes, err
			}
			_, err = ex.ExecContext(ctx, `INSERT INTO public.vector_rekey (`+rekeyColumns+`)
				SELECT `+rekeyColumns+` FROM `+pt.ident+`.manifests ON CONFLICT DO NOTHING`)
			return changes, err
		})
	}
	vtx, err := vec.Collocated.BeginKeyPart(ctx)
	if err != nil {
		return part, false, fmt.Errorf("store: begin %s: %w", part.Record, err)
	}
	defer rollbackTx(vtx)
	changes, apply, err := pgCollocatedWork(ctx, vtx, faultable(p.db), pt)
	if err != nil {
		return part, false, fmt.Errorf("store: check %s: %w", part.Record, err)
	}
	part.Changes = changes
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
	claimed, err := rowsChanged(faultable(p.db).ExecContext(ctx, `
		INSERT INTO public.data_migrations (name, applied_at) VALUES ($1, $2) ON CONFLICT (name) DO NOTHING`,
		part.Record, recordStamp()))
	if err != nil {
		return part, false, fmt.Errorf("store: record %s: %w", part.Record, err)
	}
	return part, claimed, nil
}

// runPgRecordPart runs a part whose work is in the metadata store: one
// transaction lifts the statement timeout, claims the part by inserting its
// record, runs work, and commits. With allowChanges false a part with work
// is refused and its transaction rolled back.
func (p *Postgres) runPgRecordPart(ctx context.Context, part KeyPart, allowChanges bool, work func(keyTx) ([]string, error)) (KeyPart, bool, error) {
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
	if err != nil || !claimed {
		return part, false, err
	}
	return finishRecordPart(ctx, tx, ex, part, allowChanges, work)
}
