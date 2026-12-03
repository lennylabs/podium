package store

import (
	"context"
	"database/sql"
	"errors"
	"sort"
)

// The §4.7 pending deletions of DOMAIN.md embeddings. An ingest that embeds
// no DOMAIN.md marks a layer's embedding for a path before it stores a new,
// changed, or revived record, deletes the embedding, and clears the mark when
// the vector store confirms the deletion. search_domains reads no marked
// embedding, and later ingests and the retention sweep retry a deletion that
// failed, so the mark makes the deletion durable.

// domainEmbeddingsPendingTable holds the marks. Both SQL stores create it with
// the other tenant tables (SQLite tableStmts, Postgres orgTableStmts).
const domainEmbeddingsPendingTable = `CREATE TABLE IF NOT EXISTS domain_embeddings_pending (
		tenant_id TEXT NOT NULL,
		layer TEXT NOT NULL,
		path TEXT NOT NULL,
		PRIMARY KEY (tenant_id, layer, path)
	)`

// ErrLayerLive is RegisterLayerConfig's refusal, with unlessLive, of a row
// the store holds live.
var ErrLayerLive = errors.New("store: the layer is registered")

// ErrLayerChanged reports a layer write built from a row read earlier whose
// row a register, an update, a reorder, or a registry start wrote since.
//
// Spec: §7.3.1 (Concurrent writes of a layer)
var ErrLayerChanged = errors.New("store: the layer changed since it was read")

// DomainKey names one layer's DOMAIN.md at a path.
type DomainKey struct {
	Layer string
	Path  string
}

// SetDomainEmbeddingPending marks or clears the pending deletion of one
// layer's DOMAIN.md embedding in the memory store.
//
// Spec: §4.7 (Domain embeddings)
func (s *Memory) SetDomainEmbeddingPending(_ context.Context, tenantID string, key DomainKey, pending bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := domainKey{tenantID: tenantID, layer: key.Layer, path: key.Path}
	if !pending {
		delete(s.domainEmbeddingsPending, k)
		return nil
	}
	if s.domainEmbeddingsPending == nil {
		s.domainEmbeddingsPending = map[domainKey]bool{}
	}
	s.domainEmbeddingsPending[k] = true
	return nil
}

// ListDomainEmbeddingsPending returns the tenant's marked embeddings in the
// memory store, sorted by layer and path.
func (s *Memory) ListDomainEmbeddingsPending(_ context.Context, tenantID string) ([]DomainKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []DomainKey{}
	for k := range s.domainEmbeddingsPending {
		if k.tenantID == tenantID {
			out = append(out, DomainKey{Layer: k.layer, Path: k.path})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Layer != out[j].Layer {
			return out[i].Layer < out[j].Layer
		}
		return out[i].Path < out[j].Path
	})
	return out, nil
}

// SetDomainEmbeddingPending marks or clears a pending deletion in the SQLite
// store.
//
// Spec: §4.7 (Domain embeddings)
func (s *SQLite) SetDomainEmbeddingPending(ctx context.Context, tenantID string, key DomainKey, pending bool) error {
	return setDomainPending(ctx, s.db, `?`, tenantID, key, pending)
}

// ListDomainEmbeddingsPending returns the tenant's marked embeddings in the
// SQLite store.
func (s *SQLite) ListDomainEmbeddingsPending(ctx context.Context, tenantID string) ([]DomainKey, error) {
	return listDomainPending(ctx, s.db, `?`, tenantID)
}

// SetDomainEmbeddingPending marks or clears a pending deletion in the tenant's
// Postgres schema.
//
// Spec: §4.7 (Domain embeddings)
func (p *Postgres) SetDomainEmbeddingPending(ctx context.Context, tenantID string, key DomainKey, pending bool) error {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return err
	}
	defer release()
	return setDomainPending(ctx, conn, `$`, tenantID, key, pending)
}

// ListDomainEmbeddingsPending returns the tenant's marked embeddings in its
// Postgres schema.
func (p *Postgres) ListDomainEmbeddingsPending(ctx context.Context, tenantID string) ([]DomainKey, error) {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer release()
	return listDomainPending(ctx, conn, `$`, tenantID)
}

// sqlQuerier is the part of *sql.DB and *sql.Conn a listing needs.
type sqlQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// sqlExecQuerier is the part of *sql.DB and *sql.Conn a mark needs.
type sqlExecQuerier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func setDomainPending(ctx context.Context, db sqlExecQuerier, dialect, tenantID string, key DomainKey, pending bool) error {
	ph := placeholders(dialect, 3)
	if !pending {
		_, err := db.ExecContext(ctx, `DELETE FROM domain_embeddings_pending
			WHERE tenant_id = `+ph[0]+` AND layer = `+ph[1]+` AND path = `+ph[2], tenantID, key.Layer, key.Path)
		return err
	}
	_, err := db.ExecContext(ctx, `INSERT INTO domain_embeddings_pending (tenant_id, layer, path)
		VALUES (`+ph[0]+`, `+ph[1]+`, `+ph[2]+`) ON CONFLICT (tenant_id, layer, path) DO NOTHING`,
		tenantID, key.Layer, key.Path)
	return err
}

func listDomainPending(ctx context.Context, db sqlQuerier, dialect, tenantID string) ([]DomainKey, error) {
	rows, err := db.QueryContext(ctx, `SELECT layer, path FROM domain_embeddings_pending
		WHERE tenant_id = `+placeholders(dialect, 1)[0]+` ORDER BY layer, path`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []DomainKey{}
	for rows.Next() {
		var k DomainKey
		if err := rows.Scan(&k.Layer, &k.Path); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}
