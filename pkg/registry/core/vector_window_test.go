package core_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// cappedMemory is the in-memory backend with a per-query row limit, standing
// in for a backend such as sqlite-vec or a managed service that caps topK.
type cappedMemory struct {
	*vector.Memory
	max int
	ks  []int
}

func (c *cappedMemory) MaxQueryRows() int { return c.max }

func (c *cappedMemory) QueryModel(ctx context.Context, tenant string, v []float32, k int, model string, f vector.Filter) ([]vector.Match, error) {
	c.ks = append(c.ks, k)
	return c.Memory.QueryModel(ctx, tenant, v, min(k, c.max), model, f)
}

// windowFixture stores one artifact of layer pub at cosine 0.71 from the
// query and n domain rows of the same layer exactly on it, so the first
// window of vector rows holds domain rows only.
func windowFixture(t *testing.T, n int) (*store.Memory, *vector.Memory, []float32) {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: "pub/near", Version: "1.0.0",
		ContentHash: "sha256:n", Type: "agent", Description: "near", Layer: "pub"}); err != nil {
		t.Fatal(err)
	}
	const dim = 8
	v := vector.NewMemory(dim)
	q := basis(dim, 3)
	partial := make([]float32, dim)
	partial[0], partial[3] = 1, 1
	if err := v.Put(ctx, "t", "pub", "pub/near", "1.0.0", partial); err != nil {
		t.Fatal(err)
	}
	for i := range n {
		if err := v.Put(ctx, "t", "pub", fmt.Sprintf("d%d", i), core.DomainVectorVersion("pub"), q); err != nil {
			t.Fatal(err)
		}
	}
	return st, v, q
}

// Spec: §4.7 — the vector ranker widens its window until it has the matches
// it needs or the index has no further rows, so rows the candidate set drops
// (here the domain rows that share the index) do not push a visible artifact
// out of search_artifacts.
func TestSearchArtifacts_VectorWindowWidensPastDroppedRows(t *testing.T) {
	t.Parallel()
	st, v, q := windowFixture(t, 10)
	reg := core.New(st, "t", []layer.Layer{{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).
		WithVectorSearch(v, scriptedEmbedder{dim: 8, vecs: map[string][]float32{"zebra": q}})
	res, err := reg.SearchArtifacts(context.Background(), publicID, core.SearchArtifactsOptions{Query: "zebra", TopK: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Results) != 1 || res.Results[0].ID != "pub/near" {
		t.Fatalf("search_artifacts = %+v, want pub/near", res.Results)
	}
}

// Spec: §4.7, §7.3.1 — the window never asks more rows than the backend's
// per-query limit, and it stops at the limit.
func TestSearchArtifacts_VectorWindowStopsAtBackendLimit(t *testing.T) {
	t.Parallel()
	st, v, q := windowFixture(t, 40)
	capped := &cappedMemory{Memory: v, max: 16}
	reg := core.New(st, "t", []layer.Layer{{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).
		WithVectorSearch(capped, scriptedEmbedder{dim: 8, vecs: map[string][]float32{"zebra": q}})
	if _, err := reg.SearchArtifacts(context.Background(), publicID, core.SearchArtifactsOptions{Query: "zebra", TopK: 1}); err != nil {
		t.Fatal(err)
	}
	if want := []int{4, 16}; fmt.Sprint(capped.ks) != fmt.Sprint(want) {
		t.Fatalf("query windows = %v, want %v", capped.ks, want)
	}
}
