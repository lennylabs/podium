package vector

import (
	"context"
	"sort"
	"sync"
)

// Memory is an in-process vector store. Used by tests and by tiny
// standalone deployments that prefer no external dependencies. The
// implementation walks every stored vector on Query (linear scan);
// it's not intended for catalogues larger than a few thousand
// artifacts.
type Memory struct {
	dim  int
	mu   sync.RWMutex
	rows map[string]map[RowKey]memVec // tenantID → row key → vec
}

type memVec struct {
	id, ver string
	layer   string
	vec     []float32
	model   string
}

// NewMemory returns an empty in-memory backend with the given
// dimension. dim must be > 0; passing 0 panics.
func NewMemory(dim int) *Memory {
	if dim <= 0 {
		panic("vector.NewMemory: dim must be > 0")
	}
	return &Memory{dim: dim, rows: map[string]map[RowKey]memVec{}}
}

// ID returns "memory".
func (m *Memory) ID() string { return "memory" }

// MaxQueryRows returns 0: the in-process index ranks every row of the tenant
// and returns any topK.
func (*Memory) MaxQueryRows() int { return 0 }

// Dimensions returns the configured dimension.
func (m *Memory) Dimensions() int { return m.dim }

// Put stores or replaces the vector of the (tenant, layer, id, version) row.
func (m *Memory) Put(_ context.Context, tenantID, layerID, artifactID, version string, vec []float32) error {
	if tenantID == "" || artifactID == "" || version == "" {
		return ErrInvalidArgument
	}
	if err := validateDim(vec, m.dim); err != nil {
		return err
	}
	m.store(tenantID, memVec{id: artifactID, ver: version, layer: layerID, vec: vec})
	return nil
}

// store copies row.vec and upserts the row under the tenant.
func (m *Memory) store(tenantID string, row memVec) {
	m.mu.Lock()
	defer m.mu.Unlock()
	bucket, ok := m.rows[tenantID]
	if !ok {
		bucket = map[RowKey]memVec{}
		m.rows[tenantID] = bucket
	}
	row.vec = append([]float32(nil), row.vec...)
	bucket[RowKey{Layer: row.layer, ArtifactID: row.id, Version: row.ver}] = row
}

// Query walks every stored vector of the tenant that filter matches and
// returns the topK nearest by cosine distance.
func (m *Memory) Query(_ context.Context, tenantID string, vec []float32, topK int, filter Filter) ([]Match, error) {
	if tenantID == "" || topK < 1 {
		return nil, ErrInvalidArgument
	}
	if err := validateDim(vec, m.dim); err != nil {
		return nil, err
	}
	return m.nearest(tenantID, vec, topK, filter, ""), nil
}

// nearest ranks the tenant's rows that filter matches, whose model is modelID
// or empty (any model when modelID is empty), and whose dimension equals the
// query's, and returns the topK nearest.
func (m *Memory) nearest(tenantID string, vec []float32, topK int, filter Filter, modelID string) []Match {
	if filter.MatchesNone() {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	bucket := m.rows[tenantID]
	if len(bucket) == 0 {
		return nil
	}
	out := make([]Match, 0, len(bucket))
	for _, row := range bucket {
		if !filter.Matches(row.layer) {
			continue
		}
		if modelID != "" && row.model != "" && row.model != modelID {
			continue
		}
		if len(row.vec) != len(vec) {
			continue
		}
		out = append(out, Match{
			ArtifactID: row.id,
			Version:    row.ver,
			Layer:      row.layer,
			Distance:   cosineDistance(vec, row.vec),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Distance < out[j].Distance })
	if len(out) > topK {
		out = out[:topK]
	}
	return out
}

// PutModel stores or replaces the vector of the (tenant, layer, id, version) row tagged with
// modelID (§4.7 model versioning). It does not enforce the configured dimension
// so a model switch can store a different-dimension vector transiently; queries
// restricted to a single model never mix dimensions.
func (m *Memory) PutModel(_ context.Context, tenantID, layerID, artifactID, version string, vec []float32, modelID string) error {
	if tenantID == "" || artifactID == "" || version == "" {
		return ErrInvalidArgument
	}
	if len(vec) == 0 {
		return ErrDimensionMismatch
	}
	m.store(tenantID, memVec{id: artifactID, ver: version, layer: layerID, vec: vec, model: modelID})
	return nil
}

// QueryModel returns the topK nearest rows that filter matches and whose model
// is modelID or empty, skipping rows whose stored dimension differs from the
// query vector so a transient mixed-dimension state never produces a
// meaningless score.
func (m *Memory) QueryModel(_ context.Context, tenantID string, vec []float32, topK int, modelID string, filter Filter) ([]Match, error) {
	if tenantID == "" || topK < 1 || len(vec) == 0 {
		return nil, ErrInvalidArgument
	}
	return m.nearest(tenantID, vec, topK, filter, modelID), nil
}

// PurgeModelExcept removes every row for the tenant whose model differs from
// modelID, returning the count removed. An empty modelID purges nothing.
func (m *Memory) PurgeModelExcept(_ context.Context, tenantID, modelID string) (int, error) {
	if modelID == "" {
		return 0, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	bucket := m.rows[tenantID]
	n := 0
	for k, row := range bucket {
		if row.model != modelID {
			delete(bucket, k)
			n++
		}
	}
	return n, nil
}

// Delete removes the vector of the (tenant, layer, id, version) row. Missing
// key is a no-op.
func (m *Memory) Delete(_ context.Context, tenantID, layerID, artifactID, version string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if bucket, ok := m.rows[tenantID]; ok {
		delete(bucket, RowKey{Layer: layerID, ArtifactID: artifactID, Version: version})
	}
	return nil
}

// DeleteLayer removes every row of the tenant written for layerID.
//
// Spec: §8.4
func (m *Memory) DeleteLayer(_ context.Context, tenantID, layerID string) error {
	if tenantID == "" || layerID == "" {
		return ErrInvalidArgument
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, row := range m.rows[tenantID] {
		if row.layer == layerID {
			delete(m.rows[tenantID], k)
		}
	}
	return nil
}

// Close is a no-op for the in-memory backend.
func (m *Memory) Close() error { return nil }

// cosineDistance returns 1 - cosine_similarity. Vectors of zero
// magnitude produce distance 1 (ortho/unknown).
func cosineDistance(a, b []float32) float32 {
	return float32(1 - cosineSimilarity(a, b))
}
