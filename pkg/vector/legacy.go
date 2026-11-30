package vector

import (
	"context"
	"fmt"
)

// LayerBackfiller is the optional capability of a store that can enumerate
// its rows that record no layer and record one on them. The collocated
// backends (memory, sqlite-vec, pgvector) implement it, so the startup repair
// gives every row written before rows carried a layer the layer of the
// manifest it embeds (§4.7).
type LayerBackfiller interface {
	// RowsWithoutLayer returns the key of every row of the tenant that
	// records no layer.
	RowsWithoutLayer(ctx context.Context, tenantID string) ([]RowKey, error)
	// SetLayer records layerID on the row when the row still records no
	// layer. A missing row is a no-op.
	SetLayer(ctx context.Context, tenantID string, row RowKey, layerID string) error
}

// LayerlessDetector is the optional capability of a managed backend that can
// tell, in one request, whether a tenant holds any row that records no layer
// (§4.7). The registry then warns and reports search as degraded until a full
// re-embed rewrites the rows.
type LayerlessDetector interface {
	HasRowsWithoutLayer(ctx context.Context, tenantID string) (bool, error)
}

// Preparer is the optional capability of a backend that checks or creates its
// schema at startup: the payload indexes a Qdrant collection filters on, or
// the field-tokenized properties of a Weaviate collection. A returned error
// is a warning the registry logs; search keeps running.
type Preparer interface {
	Prepare(ctx context.Context) error
}

// RowsWithoutLayer returns the tenant's rows that record no layer.
func (m *Memory) RowsWithoutLayer(_ context.Context, tenantID string) ([]RowKey, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []RowKey
	for _, row := range m.rows[tenantID] {
		if row.layer == "" {
			out = append(out, RowKey{ArtifactID: row.id, Version: row.ver})
		}
	}
	return out, nil
}

// SetLayer records layerID on a row that records no layer.
func (m *Memory) SetLayer(_ context.Context, tenantID string, row RowKey, layerID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := memKey(row.ArtifactID, row.Version)
	if r, ok := m.rows[tenantID][k]; ok && r.layer == "" {
		r.layer = layerID
		m.rows[tenantID][k] = r
	}
	return nil
}

// RowsWithoutLayer returns the tenant's index rows whose layer is empty.
func (v *SQLiteVec) RowsWithoutLayer(ctx context.Context, tenantID string) ([]RowKey, error) {
	rows, err := v.db.QueryContext(ctx, `
		SELECT artifact_id, version FROM vec_index WHERE tenant_id = ? AND layer = ''`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	defer func() { _ = rows.Close() }()
	var out []RowKey
	for rows.Next() {
		var k RowKey
		if err := rows.Scan(&k.ArtifactID, &k.Version); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// SetLayer records layerID on an index row whose layer is empty.
func (v *SQLiteVec) SetLayer(ctx context.Context, tenantID string, row RowKey, layerID string) error {
	_, err := v.db.ExecContext(ctx, `
		UPDATE vec_index SET layer = ?
		WHERE tenant_id = ? AND artifact_id = ? AND version = ? AND layer = ''`,
		layerID, tenantID, row.ArtifactID, row.Version)
	return err
}

// RowsWithoutLayer returns the tenant's rows whose layer is empty.
func (p *PgVector) RowsWithoutLayer(ctx context.Context, tenantID string) ([]RowKey, error) {
	rows, err := p.db.QueryContext(ctx, `
		SELECT artifact_id, version FROM vec_artifacts WHERE tenant_id = $1 AND layer = ''`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	defer func() { _ = rows.Close() }()
	var out []RowKey
	for rows.Next() {
		var k RowKey
		if err := rows.Scan(&k.ArtifactID, &k.Version); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// SetLayer records layerID on a row whose layer is empty.
func (p *PgVector) SetLayer(ctx context.Context, tenantID string, row RowKey, layerID string) error {
	_, err := p.db.ExecContext(ctx, `
		UPDATE vec_artifacts SET layer = $1
		WHERE tenant_id = $2 AND artifact_id = $3 AND version = $4 AND layer = ''`,
		layerID, tenantID, row.ArtifactID, row.Version)
	return err
}
