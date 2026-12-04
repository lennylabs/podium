package vectortest

import (
	"context"
	"sync"

	"github.com/lennylabs/podium/pkg/vector"
)

// Managed is an in-process stand-in for a managed backend whose IDs the
// per-layer keys changed (Pinecone, Qdrant Cloud, Weaviate Cloud). Its rows
// under the per-layer IDs live in the embedded vector.Memory; its rows under
// the old IDs live apart, keyed by tenant, artifact ID, and version, as the
// FNV-64 IDs of Qdrant and Weaviate are, so two layers' copies of one version
// share one old ID. Fail makes the named operation fail: "old-vector",
// "move", "delete-old", or "delete". BeforeMove, when set, runs before each
// move, so a test can act between the drain's steps.
type Managed struct {
	*vector.Memory
	// DomainOld is what DomainOldIDs reports.
	DomainOld bool

	mu         sync.Mutex
	old        map[[3]string][]float32
	ops        []string
	Fail       map[string]error
	BeforeMove func()
}

// NewManaged returns an empty Managed backend of dimension dim.
func NewManaged(dim int) *Managed {
	return &Managed{Memory: vector.NewMemory(dim), DomainOld: true, old: map[[3]string][]float32{}, Fail: map[string]error{}}
}

// PutOld stores vec under the old ID of (tenant, id, version), as a release
// before the per-layer keys wrote it.
func (m *Managed) PutOld(tenantID, artifactID, version string, vec []float32) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.old[[3]string{tenantID, artifactID, version}] = append([]float32(nil), vec...)
}

// HasOld reports whether the old ID of (tenant, id, version) holds a vector.
func (m *Managed) HasOld(tenantID, artifactID, version string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.old[[3]string{tenantID, artifactID, version}]
	return ok
}

// Ops returns the old-ID operations in the order they ran.
func (m *Managed) Ops() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.ops...)
}

// record notes op and returns the error Fail holds for it.
func (m *Managed) record(op, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ops = append(m.ops, op+" "+key)
	return m.Fail[op]
}

// OldVector returns the vector under the row's old ID.
func (m *Managed) OldVector(_ context.Context, tenantID, _, artifactID, version string) ([]float32, error) {
	if err := m.record("old-vector", artifactID+"@"+version); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.old[[3]string{tenantID, artifactID, version}]
	if !ok {
		return nil, vector.ErrNotFound
	}
	return append([]float32(nil), v...), nil
}

// MoveVector writes vec under the row's per-layer ID.
func (m *Managed) MoveVector(ctx context.Context, tenantID, layerID, artifactID, version string, vec []float32) error {
	if m.BeforeMove != nil {
		m.BeforeMove()
	}
	if err := m.record("move", layerID+"/"+artifactID+"@"+version); err != nil {
		return err
	}
	return m.PutModel(ctx, tenantID, layerID, artifactID, version, vec, "")
}

// DeleteOldID deletes the vector under the row's old ID.
func (m *Managed) DeleteOldID(_ context.Context, tenantID, _, artifactID, version string) error {
	if err := m.record("delete-old", artifactID+"@"+version); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.old, [3]string{tenantID, artifactID, version})
	return nil
}

// Delete deletes the row's per-layer vector, or fails as Fail["delete"] says.
func (m *Managed) Delete(ctx context.Context, tenantID, layerID, artifactID, version string) error {
	if err := m.record("delete", layerID+"/"+artifactID+"@"+version); err != nil {
		return err
	}
	return m.Memory.Delete(ctx, tenantID, layerID, artifactID, version)
}

// DomainOldIDs reports DomainOld.
func (m *Managed) DomainOldIDs() bool { return m.DomainOld }

var _ vector.OldIDs = (*Managed)(nil)
