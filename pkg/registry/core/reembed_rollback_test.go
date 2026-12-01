package core_test

import (
	"context"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// rollbackEmbedder embeds every text for the previous model, m1, onto the
// first axis, as the previous configuration did.
type rollbackEmbedder struct{ dim int }

func (rollbackEmbedder) ID() string        { return "rollback" }
func (rollbackEmbedder) Model() string     { return "m1" }
func (e rollbackEmbedder) Dimensions() int { return e.dim }
func (e rollbackEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = basis(e.dim, 0)
	}
	return out, nil
}

// Spec: §4.7 — a kept previous-model row is not read by a search under the
// current model, so the artifact whose new embedding failed is left out of
// vector search; a rollback to the previous model reads the row again.
func TestReembed_KeptPreviousModelRowServesOnlyARollback(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: "pub/bad", Version: "1.0.0",
		ContentHash: "sha256:b", Type: "agent", Description: "broken text", Layer: "pub"}); err != nil {
		t.Fatal(err)
	}
	const dim = 8
	mem := vector.NewMemory(dim)
	// The m1 row sits exactly on the query vector of either embedder.
	if err := mem.PutModel(ctx, "t", "pub", "pub/bad", "1.0.0", basis(dim, 0), "m1"); err != nil {
		t.Fatal(err)
	}
	current := core.New(st, "t", pubLayer).WithVectorSearch(mem, failingFor{dim: dim, fail: true})
	if _, err := current.Reembed(ctx, core.ReembedOptions{}); err != nil {
		t.Fatal(err)
	}
	if kept, _ := mem.Query(ctx, "t", basis(dim, 0), 10, vector.AnyLayer()); len(kept) != 1 {
		t.Fatalf("rows after the failed pass = %+v, want the m1 row kept", kept)
	}
	found := func(reg *core.Registry) bool {
		t.Helper()
		res, err := reg.SearchArtifacts(ctx, layer.Identity{}, core.SearchArtifactsOptions{Query: "zebra"})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range res.Results {
			if r.ID == "pub/bad" {
				return true
			}
		}
		return false
	}
	if found(current) {
		t.Errorf("a search under model m2 read the kept m1 row")
	}
	if !found(core.New(st, "t", pubLayer).WithVectorSearch(mem, rollbackEmbedder{dim: dim})) {
		t.Errorf("a rollback to model m1 does not find pub/bad through its kept row")
	}
}
