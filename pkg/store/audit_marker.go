package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// DeploymentMarkerAuditSchema2 names the §8.6 audit marker: with it the
// registry writes audit-event.v2 records, and without it audit-event.v1
// records. It lives in the table of completed data migrations beside
// DeploymentMarkerVerifiedIdentity, one record per deployment, and a release
// before 0.9.0 ignores it. No process removes it apart from podium admin
// migrate-to-standard, which matches its target to its source, so a
// deployment's version only rises.
//
// Spec: §8.6 (Audit schema version)
const DeploymentMarkerAuditSchema2 = "audit-schema-2"

// floorRecordNames returns the records the floor write inserts: the floor
// record, and the audit marker when auditMarker is set.
func floorRecordNames(auditMarker bool) []string {
	if auditMarker {
		return []string{FloorRecord(), DeploymentMarkerAuditSchema2}
	}
	return []string{FloorRecord()}
}

// RecordRollbackFloor records the build's §13.4 floor record in one
// transaction, together with the §8.6 audit marker when auditMarker is set
// or the store was new when it was opened.
//
// Spec: §8.6 (Audit schema version), §13.4 (Rollback floors)
func (s *SQLite) RecordRollbackFloor(ctx context.Context, auditMarker bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: record the rollback floor: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := recordFloor(ctx, s.faultable(tx), `?`, auditMarker || s.newAtOpen); err != nil {
		return err
	}
	return tx.Commit()
}

// RecordRollbackFloor records the build's §13.4 floor record in one
// transaction, together with the §8.6 audit marker when auditMarker is set
// or the store was new when it was opened.
//
// Spec: §8.6 (Audit schema version), §13.4 (Rollback floors)
func (p *Postgres) RecordRollbackFloor(ctx context.Context, auditMarker bool) error {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: record the rollback floor: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := recordFloor(ctx, p.faultable(tx), `$`, auditMarker || p.newAtOpen); err != nil {
		return err
	}
	return tx.Commit()
}

// RecordRollbackFloor records the build's §13.4 floor record, together with
// the §8.6 audit marker when auditMarker is set or the store was new when it
// was opened, which an in-memory store always is.
//
// Spec: §8.6 (Audit schema version), §13.4 (Rollback floors)
func (s *Memory) RecordRollbackFloor(_ context.Context, auditMarker bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recordFloorLocked(auditMarker)
	return nil
}

// recordFloorLocked records the floor and, when auditMarker is set or the
// store was new at open, the audit marker. The caller holds s.mu.
func (s *Memory) recordFloorLocked(auditMarker bool) {
	for _, name := range floorRecordNames(auditMarker || s.newAtOpen) {
		s.migrations[name] = true
	}
}

// NewAtOpen reports whether the store held no manifest row and no record in
// its table of completed data migrations when it was opened, which makes the
// run that opened it decide audit schema version 2 (§8.6).
//
// Spec: §8.6 (Audit schema version)
func (s *SQLite) NewAtOpen() bool { return s.newAtOpen }

// NewAtOpen reports whether the store held no manifest row and no record in
// its table of completed data migrations when it was opened (§8.6).
//
// Spec: §8.6 (Audit schema version)
func (p *Postgres) NewAtOpen() bool { return p.newAtOpen }

// NewAtOpen reports true: an in-memory store keeps nothing across restarts,
// so it is new at every start (§8.6).
//
// Spec: §8.6 (Audit schema version)
func (s *Memory) NewAtOpen() bool { return s.newAtOpen }

// sqliteNewAtOpen reports whether the SQLite database behind db holds no
// data-migration record and no manifest row. It runs before the schema
// setup, so a table that does not exist yet holds nothing.
//
// Spec: §8.6 (Audit schema version)
func sqliteNewAtOpen(db *sql.DB) (bool, error) {
	for _, table := range []string{"data_migrations", "manifests"} {
		var exists bool
		if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?)`, table).Scan(&exists); err != nil {
			return false, fmt.Errorf("store: read whether the store is new: %w", err)
		}
		if !exists {
			continue
		}
		held, err := tableHoldsRow(db, table)
		if err != nil || held {
			return false, err
		}
	}
	return true, nil
}

// postgresNewAtOpen reports whether the Postgres database behind db holds no
// data-migration record and no manifest row in any schema. It runs before
// the schema setup, so a table that does not exist yet holds nothing.
//
// Spec: §8.6 (Audit schema version)
func postgresNewAtOpen(db *sql.DB) (bool, error) {
	var exists bool
	if err := db.QueryRow(pgFloorTableExists).Scan(&exists); err != nil {
		return false, fmt.Errorf("store: read whether the store is new: %w", err)
	}
	if exists {
		held, err := tableHoldsRow(db, "public.data_migrations")
		if err != nil || held {
			return false, err
		}
	}
	rows, err := db.Query(`
		SELECT quote_ident(n.nspname) FROM pg_namespace n JOIN pg_class c ON c.relnamespace = n.oid
		WHERE c.relname = 'manifests' AND c.relkind IN ('r', 'p')
		AND n.nspname NOT IN ('pg_catalog', 'information_schema')`)
	if err != nil {
		return false, fmt.Errorf("store: read whether the store is new: %w", err)
	}
	// The scan and iteration failures below happen only when the driver fails
	// in the middle of the result set; no test reproduces that, and both
	// refuse the open as the read failures above do.
	var schemas []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return false, fmt.Errorf("store: read whether the store is new: %w", err)
		}
		schemas = append(schemas, name)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("store: read whether the store is new: %w", err)
	}
	for _, schema := range schemas {
		held, err := tableHoldsRow(db, schema+".manifests")
		if err != nil || held {
			return false, err
		}
	}
	return true, nil
}

// tableHoldsRow reports whether table, a name the caller built from catalog
// identifiers, holds at least one row.
func tableHoldsRow(db *sql.DB, table string) (bool, error) {
	var held bool
	if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM ` + table + `)`).Scan(&held); err != nil {
		return false, fmt.Errorf("store: read whether the store is new: read %s: %w", table, err)
	}
	return held, nil
}

// recordStampFor returns the applied_at value of dialect: a time for
// Postgres and RFC 3339 text for SQLite.
func recordStampFor(dialect string) any {
	if dialect == `?` {
		return recordStamp().Format(time.RFC3339Nano)
	}
	return recordStamp()
}
