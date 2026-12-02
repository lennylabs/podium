package vector

import (
	"context"
	"fmt"

	"github.com/lib/pq"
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
	// SetLayers records each assignment's layer on its row when the row
	// still records no layer, in batches. A missing row is a no-op.
	SetLayers(ctx context.Context, tenantID string, rows []LayerAssignment) error
	// DeleteRows removes the rows, in batches. Missing rows are a no-op.
	DeleteRows(ctx context.Context, tenantID string, rows []RowKey) error
}

// LayerAssignment names a row and the layer the startup repair records on it.
type LayerAssignment struct {
	Row   RowKey
	Layer string
}

// backfillBatch is how many rows one repair statement or transaction covers,
// so the repair of a large table issues a few statements rather than one per
// row and no transaction holds the whole table.
const backfillBatch = 1000

// batches calls fn with consecutive slices of at most backfillBatch items.
func batches[T any](items []T, fn func([]T) error) error {
	for start := 0; start < len(items); start += backfillBatch {
		if err := fn(items[start:min(start+backfillBatch, len(items))]); err != nil {
			return err
		}
	}
	return nil
}

// LayerlessDetector is the optional capability of a managed backend that can
// tell, in one request, whether a tenant holds any row that records no layer
// (§4.7). The registry then warns and reports search as degraded until a full
// re-embed rewrites the rows.
type LayerlessDetector interface {
	HasRowsWithoutLayer(ctx context.Context, tenantID string) (bool, error)
}

// LayerlessDeleter is the optional capability of a managed backend that
// deletes, by its (artifact, version) key, a row an earlier release wrote
// without a layer (§4.7, §8.4). DeleteLayerless removes the row under the key
// only when it records no layer, so it never removes a row a layer owns,
// and it is a no-op when no such row exists. It needs no null-state index or
// layerless check, so a purge and a re-embed can run it on any collection.
type LayerlessDeleter interface {
	DeleteLayerless(ctx context.Context, tenantID, artifactID, version string) error
	// LayerlessKeySeparate reports whether such a row's key differs from the
	// key of the row a write with a layer records. On Pinecone it does, so a
	// write leaves the layerless row behind; on Qdrant and Weaviate the write
	// replaces it.
	LayerlessKeySeparate() bool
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

// SetLayers records each assignment's layer on its row when the row records
// no layer.
func (m *Memory) SetLayers(_ context.Context, tenantID string, rows []LayerAssignment) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, a := range rows {
		k := memKey(a.Row.ArtifactID, a.Row.Version)
		if r, ok := m.rows[tenantID][k]; ok && r.layer == "" {
			r.layer = a.Layer
			m.rows[tenantID][k] = r
		}
	}
	return nil
}

// DeleteRows removes the rows.
func (m *Memory) DeleteRows(_ context.Context, tenantID string, rows []RowKey) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range rows {
		delete(m.rows[tenantID], memKey(r.ArtifactID, r.Version))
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

// SetLayers records the layers in one transaction per batch, with one
// prepared statement.
func (v *SQLiteVec) SetLayers(ctx context.Context, tenantID string, rows []LayerAssignment) error {
	return batches(rows, func(batch []LayerAssignment) error {
		return v.inTx(ctx, `
			UPDATE vec_index SET layer = ?
			WHERE tenant_id = ? AND artifact_id = ? AND version = ? AND layer = ''`, len(batch), func(i int) []any {
			return []any{batch[i].Layer, tenantID, batch[i].Row.ArtifactID, batch[i].Row.Version}
		})
	})
}

// DeleteRows removes the rows and their vec0 rows in one transaction per
// batch.
func (v *SQLiteVec) DeleteRows(ctx context.Context, tenantID string, rows []RowKey) error {
	return batches(rows, func(batch []RowKey) error {
		args := func(i int) []any { return []any{tenantID, batch[i].ArtifactID, batch[i].Version} }
		if err := v.inTx(ctx, `DELETE FROM vec_artifacts WHERE rowid IN (
			SELECT rowid FROM vec_index WHERE tenant_id = ? AND artifact_id = ? AND version = ?)`, len(batch), args); err != nil {
			return err
		}
		return v.inTx(ctx, `DELETE FROM vec_index WHERE tenant_id = ? AND artifact_id = ? AND version = ?`, len(batch), args)
	})
}

// inTx runs the statement n times with args(i) in one transaction.
func (v *SQLiteVec) inTx(ctx context.Context, query string, n int, args func(int) []any) error {
	tx, err := v.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.PrepareContext(ctx, query)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	for i := range n {
		if _, err := stmt.ExecContext(ctx, args(i)...); err != nil {
			return err
		}
	}
	return tx.Commit()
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

// SetLayers records the layers with one UPDATE ... FROM unnest(...) per
// batch.
func (p *PgVector) SetLayers(ctx context.Context, tenantID string, rows []LayerAssignment) error {
	return batches(rows, func(batch []LayerAssignment) error {
		ids, vers, layers := make([]string, len(batch)), make([]string, len(batch)), make([]string, len(batch))
		for i, a := range batch {
			ids[i], vers[i], layers[i] = a.Row.ArtifactID, a.Row.Version, a.Layer
		}
		_, err := p.db.ExecContext(ctx, `
			UPDATE vec_artifacts v SET layer = x.layer
			FROM unnest($2::text[], $3::text[], $4::text[]) AS x(artifact_id, version, layer)
			WHERE v.tenant_id = $1 AND v.artifact_id = x.artifact_id AND v.version = x.version AND v.layer = ''`,
			tenantID, pq.Array(ids), pq.Array(vers), pq.Array(layers))
		return err
	})
}

// DeleteRows removes the rows with one DELETE per batch.
func (p *PgVector) DeleteRows(ctx context.Context, tenantID string, rows []RowKey) error {
	return batches(rows, func(batch []RowKey) error {
		ids, vers := make([]string, len(batch)), make([]string, len(batch))
		for i, r := range batch {
			ids[i], vers[i] = r.ArtifactID, r.Version
		}
		_, err := p.db.ExecContext(ctx, `
			DELETE FROM vec_artifacts v
			USING unnest($2::text[], $3::text[]) AS x(artifact_id, version)
			WHERE v.tenant_id = $1 AND v.artifact_id = x.artifact_id AND v.version = x.version`,
			tenantID, pq.Array(ids), pq.Array(vers))
		return err
	})
}
