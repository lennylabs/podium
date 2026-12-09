package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// The SQLite metadata store holds every tenant in one set of tables, so each
// key migration is one part there, run in one transaction. SQLite DDL is
// transactional, so a part that stops leaves the old tables and no record.

// sqliteQuerier is the subset of *sql.DB and *sql.Tx the form checks read.
type sqliteQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// sqliteLayerKeysChanges lists what layer-keys-1 must change in the store q
// reads, empty when every key and index is in the new form and no row needs
// a layer.
//
// Spec: §13.4 (Key migrations)
func sqliteLayerKeysChanges(ctx context.Context, q sqliteQuerier) ([]string, error) {
	var out []string
	keys := []struct {
		table string
		key   []string
	}{
		{"manifests", []string{"tenant_id", "layer", "artifact_id", "version"}},
		{"vector_pending", []string{"tenant_id", "layer", "artifact_id", "version"}},
		{"semantic_overlap_records", []string{"tenant_id", "owner_layer", "owner_id", "peer_layer", "peer_id"}},
		{"semantic_overlap_computations", []string{"tenant_id", "layer", "artifact_id"}},
		{"artifact_attestations", []string{"tenant_id", "layer_id", "artifact_id", "version", "predicate_type", "instance", "signer_issuer", "signer_identity"}},
	}
	for _, k := range keys {
		got, exists, err := sqlitePrimaryKey(ctx, q, k.table)
		if err != nil {
			return nil, err
		}
		if exists && !slices.Equal(got, k.key) {
			out = append(out, k.table+" key")
		}
	}
	// The transitional indexes are no change of their own: layer-keys-1 adds
	// them only with the per-layer key of a table in the old form, and a
	// table in the new form holds none once layer-copies-1 dropped them.
	for _, index := range []string{depsFromIndex} {
		var one int
		err := q.QueryRowContext(ctx, `SELECT 1 FROM sqlite_master WHERE type = 'index' AND name = ?`, index).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			out = append(out, index)
			continue
		}
		if err != nil {
			return nil, err
		}
	}
	var unlayered int
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (`+sqliteUnlayeredOutboxRows+`)`).Scan(&unlayered); err != nil {
		return nil, err
	}
	if unlayered == 1 {
		out = append(out, "vector_pending layers")
	}
	return out, nil
}

// sqliteUnlayeredOutboxRows selects the outbox rows that record no layer and
// whose manifest row names one. A release before the outbox kept a layer
// queued such rows; the migration gives each its manifest's layer, which the
// transitional unique index makes the one row of the tenant, artifact, and
// version.
const sqliteUnlayeredOutboxRows = `SELECT 1 FROM vector_pending v WHERE v.layer = '' AND EXISTS (
	SELECT 1 FROM manifests m WHERE m.tenant_id = v.tenant_id AND m.artifact_id = v.artifact_id
		AND m.version = v.version AND m.layer <> '')`

// sqlitePrimaryKey returns the primary-key columns of table in key order, and
// whether the table exists.
func sqlitePrimaryKey(ctx context.Context, q sqliteQuerier, table string) ([]string, bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT name, pk FROM pragma_table_info(?) WHERE pk > 0 ORDER BY pk`, table)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rows.Close() }()
	var cols []string
	for rows.Next() {
		var name string
		var pk int
		if err := rows.Scan(&name, &pk); err != nil {
			return nil, false, err
		}
		cols = append(cols, name)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if len(cols) > 0 {
		return cols, true, nil
	}
	var one int
	err = q.QueryRowContext(ctx, `SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	return nil, err == nil, err
}

// MigrateKeys runs layer-keys-1, vector-keys-1, and layer-copies-1, each as
// the store's one part, when its record is absent. layer-copies-1 also runs
// again, although its record exists, when the store or a collocated vector
// table holds a transitional index, which an earlier build's schema setup can
// create on a refused start. A run that may not change the store checks every
// part before it writes anything.
//
// Spec: §13.4 (Key migrations)
func (s *SQLite) MigrateKeys(ctx context.Context, allowChanges bool, vec VectorKeyTarget) (KeyMigrationReport, error) {
	db := s.faultable(s.db)
	names, err := sqliteKeyMigrationRecords(ctx, db)
	if err != nil {
		return KeyMigrationReport{}, err
	}
	if unknown := unknownKeyMigrations(names); len(unknown) > 0 {
		return KeyMigrationReport{}, &NewerReleaseError{Records: unknown}
	}
	lkDone, vkDone := slices.Contains(names, KeyMigrationLayerKeys), slices.Contains(names, KeyMigrationVectorKeys)
	lcDone, copies := slices.Contains(names, KeyMigrationLayerCopies), copiesRecorded(names)
	// A part is recorded only after the run reached every database where it
	// looks for a vector table. A recorded vector-keys-1 whose collocated
	// table still holds the old key, as a run that could not see the table
	// recorded it, runs again.
	if !vkDone {
		if err := vec.unavailable(KeyMigrationVectorKeys); err != nil {
			return KeyMigrationReport{}, err
		}
	}
	rerun := false
	if vkDone {
		old, err := oldVectorKey(ctx, vec)
		if err != nil {
			return KeyMigrationReport{}, err
		}
		vkDone, rerun = len(old) == 0, len(old) > 0
	}
	if !allowChanges {
		if err := s.refuseKeyChanges(ctx, db, lkDone, vkDone, rerun, copies, vec); err != nil {
			return KeyMigrationReport{}, err
		}
	}
	var report KeyMigrationReport
	if !lkDone {
		part, ran, err := s.runLayerKeysPart(ctx, allowChanges)
		if err != nil {
			return report, err
		}
		if ran {
			report.Parts = append(report.Parts, part)
		}
	}
	if !vkDone {
		part, ran, err := s.runVectorKeysPart(ctx, allowChanges, rerun, copies, vec)
		if err != nil {
			return report, err
		}
		if ran {
			report.Parts = append(report.Parts, part)
		}
	}
	// Spec: §13.4 (Key migrations) — after every vector-keys-1 part, the
	// re-run above included, layer-copies-1 runs when its record is absent
	// or a transitional index stands, whatever its record says.
	pending, err := s.copiesChanges(ctx, vec)
	if err != nil {
		return report, fmt.Errorf("store: check %s: %w", KeyMigrationLayerCopies, err)
	}
	if lcDone && len(pending) == 0 {
		return report, nil
	}
	part, ran, err := s.runLayerCopiesPart(ctx, allowChanges, lcDone, vec)
	if err != nil {
		return report, err
	}
	if ran {
		report.Parts = append(report.Parts, part)
	}
	return report, nil
}

// refuseKeyChanges returns a KeyMigrationRequiredError when a missing part,
// or a layer-copies-1 part that finds a transitional index, must change the
// store. The vector-keys-1 part is checked only when the layer-keys-1 part
// has nothing to change, because its check reads the tables in the
// per-layer form, and layer-copies-1 only when neither has.
func (s *SQLite) refuseKeyChanges(ctx context.Context, db keyTx, lkDone, vkDone, rerun, copies bool, vec VectorKeyTarget) error {
	if !lkDone {
		changes, err := sqliteLayerKeysChanges(ctx, db)
		if err != nil {
			return fmt.Errorf("store: check %s: %w", KeyMigrationLayerKeys, err)
		}
		if err := refuseChanges([]KeyPart{{Record: KeyMigrationLayerKeys, Changes: changes}}); err != nil {
			return err
		}
	}
	if !vkDone {
		changes, err := s.vectorKeysChanges(ctx, vec, rerun, copies)
		if err != nil {
			return fmt.Errorf("store: check %s: %w", KeyMigrationVectorKeys, err)
		}
		if err := refuseChanges([]KeyPart{{Record: KeyMigrationVectorKeys, Changes: changes}}); err != nil {
			return err
		}
	}
	changes, err := s.copiesChanges(ctx, vec)
	if err != nil {
		return fmt.Errorf("store: check %s: %w", KeyMigrationLayerCopies, err)
	}
	return refuseChanges([]KeyPart{{Record: KeyMigrationLayerCopies, Changes: changes}})
}

// sqliteKeyMigrationRecords returns the names of the store's data-migration
// records.
func sqliteKeyMigrationRecords(ctx context.Context, q sqliteQuerier) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT name FROM data_migrations`)
	if err != nil {
		return nil, fmt.Errorf("store: read the data-migration records: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// runLayerKeysPart claims layer-keys-1 by inserting its record, checks the
// form of each table in the same transaction, changes what is still in the
// old form, and commits. It reports false when another run committed the
// record first.
func (s *SQLite) runLayerKeysPart(ctx context.Context, allowChanges bool) (KeyPart, bool, error) {
	part := KeyPart{Record: KeyMigrationLayerKeys}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return part, false, fmt.Errorf("store: begin %s: %w", part.Record, err)
	}
	defer func() { _ = tx.Rollback() }()
	ex := s.faultable(tx)
	claimed, err := rowsChanged(ex.ExecContext(ctx, `INSERT OR IGNORE INTO data_migrations (name, applied_at) VALUES (?, ?)`,
		part.Record, recordStamp().Format(time.RFC3339Nano)))
	if err != nil || !claimed {
		return part, false, err
	}
	if err := recordFloor(ctx, ex, `?`, s.newAtOpen); err != nil {
		return part, false, err
	}
	if part.Changes, err = sqliteLayerKeysChanges(ctx, ex); err != nil {
		return part, false, fmt.Errorf("store: check %s: %w", part.Record, err)
	}
	if !allowChanges {
		if err := refuseChanges([]KeyPart{part}); err != nil {
			return part, false, err
		}
	}
	if err := sqliteApplyLayerKeys(ctx, ex, part.Changes); err != nil {
		return part, false, fmt.Errorf("store: %s: %w", part.Record, err)
	}
	if err := beforeKeyPartCommit(part.Record); err != nil {
		return part, false, err
	}
	if err := tx.Commit(); err != nil {
		return part, false, fmt.Errorf("store: commit %s: %w", part.Record, err)
	}
	return part, true, nil
}

// sqliteApplyLayerKeys changes, in tx, each item changes names.
func sqliteApplyLayerKeys(ctx context.Context, tx keyTx, changes []string) error {
	for _, c := range changes {
		var stmts []string
		switch c {
		case "manifests key":
			stmts = sqliteRebuild("manifests", sqliteManifestsTable("manifests_lk1"), sqliteManifestColumns,
				strings.Replace(sqliteManifestColumns, "layer,", "COALESCE(layer, ''),", 1),
				append(append([]string{}, sqliteManifestIndexStmts...), manifestsTransitionalIndexStmt))
		case "vector_pending key":
			stmts = sqliteRebuild("vector_pending", sqliteVectorPendingTable("vector_pending_lk1"), sqliteVectorPendingColumns,
				strings.Replace(sqliteVectorPendingColumns, "layer,", "COALESCE(layer, ''),", 1),
				append(append([]string{}, sqliteVectorPendingIndexStmts...), sqliteVectorPendingTransitionalIndexStmt))
		case "semantic_overlap_records key":
			stmts = []string{`DROP TABLE semantic_overlap_records`, sqliteOverlapRecordsTable("semantic_overlap_records")}
		case "semantic_overlap_computations key":
			stmts = []string{`DROP TABLE semantic_overlap_computations`, sqliteOverlapComputationsTable("semantic_overlap_computations")}
		case "artifact_attestations key":
			stmts = sqliteRebuildLinks()
		case depsFromIndex:
			stmts = []string{depsFromIndexStmt}
		case "vector_pending layers":
			// The fill runs after every rebuild below, so it is applied once.
			continue
		default:
			// The checks above name only the changes of this switch, so a
			// change it does not know is a programming error.
			return fmt.Errorf("unknown change %q", c)
		}
		for _, stmt := range stmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("%s: %w", c, err)
			}
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE vector_pending SET layer = (
		SELECT m.layer FROM manifests m WHERE m.tenant_id = vector_pending.tenant_id
			AND m.artifact_id = vector_pending.artifact_id AND m.version = vector_pending.version)
		WHERE layer = '' AND EXISTS (SELECT 1 FROM manifests m WHERE m.tenant_id = vector_pending.tenant_id
			AND m.artifact_id = vector_pending.artifact_id AND m.version = vector_pending.version AND m.layer <> '')`)
	return err
}

// sqliteRebuild returns the statements that move table into the new form:
// create the new table, copy every row with selectList, drop the old table,
// rename the new one into place, and create its indexes again.
func sqliteRebuild(table, create, columns, selectList string, indexes []string) []string {
	stmts := []string{
		create,
		`INSERT INTO ` + table + `_lk1 (` + columns + `) SELECT ` + selectList + ` FROM ` + table,
		`DROP TABLE ` + table,
		`ALTER TABLE ` + table + `_lk1 RENAME TO ` + table,
	}
	return append(stmts, indexes...)
}

// sqliteRebuildLinks rebuilds the attestation links with the layer of the
// manifest row that holds each link's version, which the transitional unique
// index makes one row, and the empty layer for a link no row holds.
func sqliteRebuildLinks() []string {
	return []string{
		artifactAttestationsTable("artifact_attestations_lk1", "TEXT"),
		`INSERT INTO artifact_attestations_lk1 (` + artifactAttestationsColumns + `, layer_id)
			SELECT ` + artifactAttestationsColumns + `, COALESCE((SELECT m.layer FROM manifests m
				WHERE m.tenant_id = artifact_attestations.tenant_id AND m.artifact_id = artifact_attestations.artifact_id
					AND m.version = artifact_attestations.version), '')
			FROM artifact_attestations`,
		`DROP TABLE artifact_attestations`,
		`ALTER TABLE artifact_attestations_lk1 RENAME TO artifact_attestations`,
		artifactAttestationsDigestIndexStmt,
	}
}
