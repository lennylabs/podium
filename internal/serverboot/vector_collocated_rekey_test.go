package serverboot

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// Spec: §13.4 (Key migrations) — an inline ingest write on pgvector or
// sqlite-vec is a write of the row's vector under its new ID: it deletes the
// row's re-key entry after a successful write, and a write whose mark fails
// writes no vector.
func TestCollocatedIngest_WriteDeletesTheReKeyEntry(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "t", Layer: "L", ArtifactID: "a", Version: "1.0.0",
		ContentHash: "sha256:a", Type: "agent", Description: "a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MigrateKeys(ctx, true, store.VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	before, _ := st.VectorRekeyPending(ctx, "t", "L", "a", "1.0.0")
	vec := vector.NewMemory(8)
	failing := buildCollocatedVectorIngest(vec, fakeEmbedder{dim: 8}, false, markFails{st})
	markErr := failing.VectorPut(ctx, "t", "L", "a", "1.0.0", make([]float32, 8))
	_, _, unwritten := vec.StoredVector(ctx, "t", "L", "a", "1.0.0")
	civ := buildCollocatedVectorIngest(vec, fakeEmbedder{dim: 8}, false, st)
	putErr := civ.VectorPut(ctx, "t", "L", "a", "1.0.0", make([]float32, 8))
	after, _ := st.VectorRekeyPending(ctx, "t", "L", "a", "1.0.0")
	// A backend that records no model per row writes through Put.
	plain := buildCollocatedVectorIngest(plainProvider{vector.NewMemory(8)}, fakeEmbedder{dim: 8}, false, st)
	plainErr := plain.VectorPut(ctx, "t", "L", "b", "1.0.0", make([]float32, 8))
	got := fmt.Sprintf("entry before=%v mark failure=%v written=%v put=%v entry after=%v plain=%v", before, markErr != nil,
		!errors.Is(unwritten, vector.ErrNotFound), putErr, after, plainErr)
	if want := "entry before=true mark failure=true written=false put=<nil> entry after=false plain=<nil>"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
}
