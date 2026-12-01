package store

import (
	"context"
	"database/sql"
	"sort"
	"time"
)

// StoredDomain is a DOMAIN.md record with its §8.4 tombstone, as the
// retention sweep reads it to delete the record's embeddings before the purge.
type StoredDomain struct {
	DomainRecord
	// DeletedAt is the record's tombstone, nil for a live record. A record of
	// an unregistered layer carries the unregister's time.
	DeletedAt *time.Time
}

// ListDomainsIncludingDeleted returns every DOMAIN.md record of the memory
// store's tenant, live or tombstoned, whatever its layer's state.
//
// Spec: §8.4
func (s *Memory) ListDomainsIncludingDeleted(_ context.Context, tenantID string) ([]StoredDomain, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []StoredDomain{}
	for k, d := range s.domains {
		if k.tenantID != tenantID {
			continue
		}
		rec := StoredDomain{DomainRecord: d.rec}
		if d.deletedAt != nil {
			at := *d.deletedAt
			rec.DeletedAt = &at
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return out[i].Layer < out[j].Layer
	})
	return out, nil
}

// ListDomainsIncludingDeleted returns every DOMAIN.md record of the SQLite
// store's tenant, live or tombstoned, whatever its layer's state.
//
// Spec: §8.4
func (s *SQLite) ListDomainsIncludingDeleted(ctx context.Context, tenantID string) ([]StoredDomain, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT tenant_id, layer, path, raw, deleted_at FROM domains
		WHERE tenant_id = ? ORDER BY path ASC, layer ASC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []StoredDomain{}
	for rows.Next() {
		var rec StoredDomain
		var deleted sql.NullString
		if err := rows.Scan(&rec.TenantID, &rec.Layer, &rec.Path, &rec.Raw, &deleted); err != nil {
			return nil, err
		}
		if deleted.Valid && deleted.String != "" {
			at, err := time.Parse(time.RFC3339Nano, deleted.String)
			if err != nil {
				return nil, err
			}
			rec.DeletedAt = &at
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// ListDomainsIncludingDeleted returns every DOMAIN.md record of the tenant's
// Postgres schema, live or tombstoned, whatever its layer's state.
//
// Spec: §8.4
func (p *Postgres) ListDomainsIncludingDeleted(ctx context.Context, tenantID string) ([]StoredDomain, error) {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer release()
	rows, err := conn.QueryContext(ctx, `
		SELECT tenant_id, layer, path, raw, deleted_at FROM domains
		WHERE tenant_id = $1 ORDER BY path ASC, layer ASC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []StoredDomain{}
	for rows.Next() {
		var rec StoredDomain
		var deleted sql.NullTime
		if err := rows.Scan(&rec.TenantID, &rec.Layer, &rec.Path, &rec.Raw, &deleted); err != nil {
			return nil, err
		}
		if deleted.Valid {
			at := deleted.Time.UTC()
			rec.DeletedAt = &at
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}
