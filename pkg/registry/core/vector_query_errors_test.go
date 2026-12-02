package core_test

import (
	"context"
	"errors"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// failSecondQuery is the in-memory backend whose second QueryModel fails, as a
// backend that goes away while a search widens its window.
type failSecondQuery struct {
	*vector.Memory
	n int
}

func (f *failSecondQuery) QueryModel(ctx context.Context, tenant string, v []float32, k int, model string, fl vector.Filter) ([]vector.Match, error) {
	f.n++
	if f.n == 2 {
		return nil, errors.New("backend gone")
	}
	return f.Memory.QueryModel(ctx, tenant, v, k, model, fl)
}

// Spec: §4.7 — a vector request that fails while the window widens degrades
// the search to its lexical ranking.
func TestSearchArtifacts_WideningQueryFailureDegrades(t *testing.T) {
	t.Parallel()
	st, v, q := windowFixture(t, 10)
	reg := core.New(st, "t", []layer.Layer{{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).
		WithVectorSearch(&failSecondQuery{Memory: v}, scriptedEmbedder{dim: 8, vecs: map[string][]float32{"zebra": q}})
	res, err := reg.SearchArtifacts(context.Background(), publicID, core.SearchArtifactsOptions{Query: "zebra", TopK: 1})
	if err != nil || !res.Degraded {
		t.Fatalf("search = %+v, %v; want degraded", res, err)
	}
}

// Spec: §4.7 — a domain row of a visible layer counts only where that layer
// contributes a DOMAIN.md: a row left for a path whose DOMAIN.md now comes
// from another layer ranks nothing.
func TestSearchDomains_RowOfLayerWithoutSourceIgnored(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const dim = 8
	v := vector.NewMemory(dim)
	if err := v.Put(ctx, "t", "pub", "ops", core.DomainVectorVersion("pub"), basis(dim, 2)); err != nil {
		t.Fatal(err)
	}
	layers := []layer.Layer{
		{ID: "pub", Visibility: layer.Visibility{Public: true}, Precedence: 1},
		{ID: "team", Visibility: layer.Visibility{Public: true}, Precedence: 2},
	}
	reg := sdRegistry(t, layers, nil, map[string]string{
		"team\x00ops": "---\ndescription: Gadget catalog\n---\n",
		"pub\x00fin":  "---\ndescription: Finance\n---\n",
	}).WithVectorSearch(v, scriptedEmbedder{dim: dim, vecs: map[string][]float32{"widgets": basis(dim, 2)}})
	res, err := reg.SearchDomains(ctx, publicID, core.SearchDomainsOptions{Query: "widgets", TopK: 5})
	if err != nil {
		t.Fatal(err)
	}
	if sdHas(res, "ops") {
		t.Errorf("ops ranked by pub's row although pub holds no DOMAIN.md there: %v", sdPaths(res))
	}
}

// Spec: §4.7 — ReembedDomains needs vector search and a readable store.
func TestReembedDomains_Errors(t *testing.T) {
	t.Parallel()
	if _, err := core.New(store.NewMemory(), "t", nil).ReembedDomains(context.Background()); !errors.Is(err, core.ErrReembedUnavailable) {
		t.Errorf("ReembedDomains without vector search = %v, want ErrReembedUnavailable", err)
	}
	reg := core.New(domainOutageStore{Store: store.NewMemory()}, "t", nil).
		WithVectorSearch(vector.NewMemory(8), scriptedEmbedder{dim: 8})
	if _, err := reg.ReembedDomains(context.Background()); err == nil {
		t.Errorf("ReembedDomains with a failing store returned no error")
	}
}
