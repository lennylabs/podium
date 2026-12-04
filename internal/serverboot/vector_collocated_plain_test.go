package serverboot

import (
	"context"
	"testing"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/vector"
)

// plainProvider exposes only the vector.Provider methods of the in-memory
// backend, standing in for a backend that records no model per row.
type plainProvider struct{ vector.Provider }

// Spec: §4.7 — on a backend that records no model per row, the domain write
// goes through Put under the layer's reserved version, and a nil vector
// deletes that row.
func TestCollocatedDomainVectorPut_PlainBackend(t *testing.T) {
	ctx := context.Background()
	mem := vector.NewMemory(8)
	civ := buildCollocatedVectorIngest(plainProvider{mem}, topicEmbedder{}, false, nil)
	v := make([]float32, 8)
	v[0] = 1
	if err := civ.DomainVectorPut(ctx, "t", "pub", "finance", v); err != nil {
		t.Fatalf("DomainVectorPut: %v", err)
	}
	if _, _, err := mem.StoredVector(ctx, "t", "pub", "finance", core.DomainVectorVersion("pub")); err != nil {
		t.Fatalf("domain row not written under the layer's version: %v", err)
	}
	if err := civ.DomainVectorPut(ctx, "t", "pub", "finance", nil); err != nil {
		t.Fatalf("DomainVectorPut(nil): %v", err)
	}
	if _, _, err := mem.StoredVector(ctx, "t", "pub", "finance", core.DomainVectorVersion("pub")); err == nil {
		t.Fatalf("a nil vector left the domain row in place")
	}
}
