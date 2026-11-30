package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// The §4.7 layerless-vector mark: a tenant whose vector store may hold
// vectors written without a layer reports every search as degraded. The mark
// lives in the metadata store, so every replica reports it and a full
// re-embed on any replica clears it everywhere.

// vectorLayerMarksTable is the table of marked tenants. Both SQL stores create
// it with the other tenant tables (SQLite tableStmts, Postgres orgTableStmts).
const vectorLayerMarksTable = `CREATE TABLE IF NOT EXISTS vector_layer_marks (
		tenant_id TEXT PRIMARY KEY,
		marked_at TEXT NOT NULL
	)`

// vectorLayerRepairsTable records the tenants whose layerless repair
// completed or whose check found no layerless vector, so a later start does
// not mark them before its check (§4.7).
const vectorLayerRepairsTable = `CREATE TABLE IF NOT EXISTS vector_layer_repairs (
		tenant_id TEXT PRIMARY KEY,
		marked_at TEXT NOT NULL
	)`

// SetVectorLayerMark marks or clears the tenant in the memory store.
//
// Spec: §4.7
func (s *Memory) SetVectorLayerMark(_ context.Context, tenantID string, marked bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.vectorLayerMarks == nil {
		s.vectorLayerMarks = map[string]bool{}
	}
	if marked {
		s.vectorLayerMarks[tenantID] = true
	} else {
		delete(s.vectorLayerMarks, tenantID)
	}
	return nil
}

// VectorLayerMark reports whether the tenant is marked in the memory store.
func (s *Memory) VectorLayerMark(_ context.Context, tenantID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.vectorLayerMarks[tenantID], nil
}

// SetVectorLayerRepaired records or drops the tenant's completed layerless
// repair in the memory store.
//
// Spec: §4.7
func (s *Memory) SetVectorLayerRepaired(_ context.Context, tenantID string, repaired bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.vectorLayerRepaired == nil {
		s.vectorLayerRepaired = map[string]bool{}
	}
	if repaired {
		s.vectorLayerRepaired[tenantID] = true
	} else {
		delete(s.vectorLayerRepaired, tenantID)
	}
	return nil
}

// VectorLayerRepaired reports whether the tenant's layerless repair
// completed, in the memory store.
func (s *Memory) VectorLayerRepaired(_ context.Context, tenantID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.vectorLayerRepaired[tenantID], nil
}

// SetVectorLayerMark marks or clears the tenant in the SQLite store.
//
// Spec: §4.7
func (s *SQLite) SetVectorLayerMark(ctx context.Context, tenantID string, marked bool) error {
	return setTenantFlag(ctx, s.db, `?`, "vector_layer_marks", tenantID, marked)
}

// VectorLayerMark reports whether the tenant is marked in the SQLite store.
func (s *SQLite) VectorLayerMark(ctx context.Context, tenantID string) (bool, error) {
	return tenantFlag(ctx, s.db, `?`, "vector_layer_marks", tenantID)
}

// SetVectorLayerRepaired records or drops the tenant's completed layerless
// repair in the SQLite store.
//
// Spec: §4.7
func (s *SQLite) SetVectorLayerRepaired(ctx context.Context, tenantID string, repaired bool) error {
	return setTenantFlag(ctx, s.db, `?`, "vector_layer_repairs", tenantID, repaired)
}

// VectorLayerRepaired reports whether the tenant's layerless repair
// completed, in the SQLite store.
func (s *SQLite) VectorLayerRepaired(ctx context.Context, tenantID string) (bool, error) {
	return tenantFlag(ctx, s.db, `?`, "vector_layer_repairs", tenantID)
}

// SetVectorLayerMark marks or clears the tenant in its Postgres schema.
//
// Spec: §4.7
func (p *Postgres) SetVectorLayerMark(ctx context.Context, tenantID string, marked bool) error {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return err
	}
	defer release()
	return setTenantFlag(ctx, conn, `$`, "vector_layer_marks", tenantID, marked)
}

// VectorLayerMark reports whether the tenant is marked in its Postgres schema.
func (p *Postgres) VectorLayerMark(ctx context.Context, tenantID string) (bool, error) {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return false, err
	}
	defer release()
	return tenantFlag(ctx, conn, `$`, "vector_layer_marks", tenantID)
}

// SetVectorLayerRepaired records or drops the tenant's completed layerless
// repair in its Postgres schema.
//
// Spec: §4.7
func (p *Postgres) SetVectorLayerRepaired(ctx context.Context, tenantID string, repaired bool) error {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return err
	}
	defer release()
	return setTenantFlag(ctx, conn, `$`, "vector_layer_repairs", tenantID, repaired)
}

// VectorLayerRepaired reports whether the tenant's layerless repair
// completed, in its Postgres schema.
func (p *Postgres) VectorLayerRepaired(ctx context.Context, tenantID string) (bool, error) {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return false, err
	}
	defer release()
	return tenantFlag(ctx, conn, `$`, "vector_layer_repairs", tenantID)
}

// sqlExecQuerier is the part of *sql.DB and *sql.Conn the mark needs.
type sqlExecQuerier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// setTenantFlag inserts or deletes the tenant's row of table, one of the
// per-tenant flag tables above (a constant, never caller input).
func setTenantFlag(ctx context.Context, db sqlExecQuerier, dialect, table, tenantID string, set bool) error {
	p1, p2 := markPlaceholders(dialect)
	if !set {
		_, err := db.ExecContext(ctx, `DELETE FROM `+table+` WHERE tenant_id = `+p1, tenantID)
		return err
	}
	_, err := db.ExecContext(ctx, `INSERT INTO `+table+` (tenant_id, marked_at) VALUES (`+p1+`, `+p2+`)
		ON CONFLICT (tenant_id) DO NOTHING`, tenantID, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

// tenantFlag reports whether table holds the tenant's row.
func tenantFlag(ctx context.Context, db sqlExecQuerier, dialect, table, tenantID string) (bool, error) {
	var one int
	p1, _ := markPlaceholders(dialect)
	err := db.QueryRowContext(ctx, `SELECT 1 FROM `+table+` WHERE tenant_id = `+p1, tenantID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// markPlaceholders returns the first two bind placeholders of the dialect.
func markPlaceholders(dialect string) (string, string) {
	if dialect == `?` {
		return `?`, `?`
	}
	return `$1`, `$2`
}
