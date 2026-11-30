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

// countingMemory records every window the registry asks for and the rows the
// backend returned, standing in for pgvector, which reports no row limit.
type countingMemory struct {
	*vector.Memory
	ks   []int
	rows int
}

func (c *countingMemory) QueryModel(ctx context.Context, tenant string, v []float32, k int, model string, f vector.Filter) ([]vector.Match, error) {
	c.ks = append(c.ks, k)
	m, err := c.Memory.QueryModel(ctx, tenant, v, k, model, f)
	c.rows += len(m)
	return m, err
}

// wideLayerFixture stores n visible artifacts on the query axis and one
// artifact, narrow/one, far from it, under a scope of its own.
func wideLayerFixture(t *testing.T, n int) (*store.Memory, *vector.Memory, []float32) {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	const dim = 8
	v := vector.NewMemory(dim)
	q := basis(dim, 3)
	for i := range n {
		id := fmt.Sprintf("big/a%05d", i)
		if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: id, Version: "1.0.0",
			ContentHash: "sha256:x", Type: "agent", Description: "zebra thing", Layer: "pub"}); err != nil {
			t.Fatal(err)
		}
		if err := v.Put(ctx, "t", "pub", id, "1.0.0", q); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: "narrow/one", Version: "1.0.0",
		ContentHash: "sha256:y", Type: "agent", Description: "zebra", Layer: "pub"}); err != nil {
		t.Fatal(err)
	}
	if err := v.Put(ctx, "t", "pub", "narrow/one", "1.0.0", basis(dim, 0)); err != nil {
		t.Fatal(err)
	}
	return st, v, q
}

// Spec: §4.7, §13.12 — a search needs at most as many vector matches as it
// has candidates, and its widening window stops when the rows it has read
// reach PODIUM_VECTOR_SEARCH_MAX_ROWS. Before the fix a scope with one
// candidate on a layer of 20,001 visible rows widened until the backend ran
// out of rows: windows 40 through 40960, 33,641 rows read.
func TestSearchArtifacts_VectorWindowBoundedByCandidatesAndRowBudget(t *testing.T) {
	st, v, q := wideLayerFixture(t, 20000)
	search := func(maxRows int) (*countingMemory, *core.SearchResult) {
		t.Helper()
		cm := &countingMemory{Memory: v}
		reg := core.New(st, "t", []layer.Layer{{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).
			WithVectorSearch(cm, scriptedEmbedder{dim: 8, vecs: map[string][]float32{"zebra": q}})
		if maxRows > 0 {
			reg = reg.WithVectorSearchMaxRows(maxRows)
		}
		res, err := reg.SearchArtifacts(context.Background(), publicID, core.SearchArtifactsOptions{Query: "zebra", Scope: "narrow", TopK: 10})
		if err != nil {
			t.Fatal(err)
		}
		return cm, res
	}
	cm, res := search(0)
	if fmt.Sprint(cm.ks) != "[4 16 64 256 660]" || cm.rows > core.DefaultVectorSearchMaxRows {
		t.Errorf("default budget: windows %v, rows read %d; want [4 16 64 256 660] and at most %d rows", cm.ks, cm.rows, core.DefaultVectorSearchMaxRows)
	}
	if len(res.Results) != 1 || res.Results[0].ID != "narrow/one" {
		t.Errorf("scoped search = %+v, want narrow/one (its lexical match)", res.Results)
	}
	cm, _ = search(100)
	if fmt.Sprint(cm.ks) != "[4 16 64]" || cm.rows > 100 {
		t.Errorf("budget 100: windows %v, rows read %d; want [4 16 64] and at most 100 rows", cm.ks, cm.rows)
	}
}

// Spec: §4.7 — a re-embed scoped with --only-missing treats a vector that
// records no layer as missing and writes it again, so the artifact becomes
// searchable. Before the fix the probe read every row whatever its layer, so
// the layerless row counted as present and stayed unsearchable.
func TestReembed_OnlyMissingRewritesLayerlessRows(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	const dim = 8
	if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: "pub/x", Version: "1.0.0",
		ContentHash: "sha256:x", Type: "agent", Description: "quokka", Layer: "pub"}); err != nil {
		t.Fatal(err)
	}
	v := vector.NewMemory(dim)
	q := basis(dim, 3)
	// A row as a release that recorded no layer wrote it.
	if err := v.Put(ctx, "t", "", "pub/x", "1.0.0", q); err != nil {
		t.Fatal(err)
	}
	emb := scriptedEmbedder{dim: dim, vecs: map[string][]float32{"zebra": q}}
	reg := core.New(st, "t", []layer.Layer{{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).
		WithVectorSearch(v, emb)
	rr, err := reg.Reembed(ctx, core.ReembedOptions{OnlyIfMissing: true})
	if err != nil {
		t.Fatal(err)
	}
	if rr.Succeeded != 1 {
		t.Errorf("--only-missing re-embedded %d artifact(s), want the layerless one", rr.Succeeded)
	}
	stored, _, err := v.StoredVector(ctx, "t", "pub/x", "1.0.0")
	if err != nil || len(stored) != dim {
		t.Fatalf("StoredVector after the re-embed: %v", err)
	}
	if rows, _ := v.RowsWithoutLayer(ctx, "t"); len(rows) != 0 {
		t.Errorf("rows without a layer after --only-missing: %v", rows)
	}
}

// Spec: §4.7 — a tenant marked as holding vectors without a layer reports
// every search as degraded, while the vector ranker keeps running, until a
// full re-embed completes without a failure.
func TestSearch_LegacyVectorsReportDegradedUntilFullReembed(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	const dim = 8
	if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: "pub/x", Version: "1.0.0",
		ContentHash: "sha256:x", Type: "agent", Description: "quokka", Layer: "pub"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutDomain(ctx, store.DomainRecord{TenantID: "t", Layer: "pub", Path: "pub",
		Raw: []byte("---\ndescription: quokka domain\n---\n")}); err != nil {
		t.Fatal(err)
	}
	v := vector.NewMemory(dim)
	q := basis(dim, 3)
	if err := v.Put(ctx, "t", "pub", "pub/x", "1.0.0", q); err != nil {
		t.Fatal(err)
	}
	reg := core.New(st, "t", []layer.Layer{{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).
		WithVectorSearch(v, scriptedEmbedder{dim: dim, vecs: map[string][]float32{"zebra": q}})
	reg.MarkLegacyVectors("t")
	arts, err := reg.SearchArtifacts(ctx, publicID, core.SearchArtifactsOptions{Query: "zebra", TopK: 5})
	if err != nil || !arts.Degraded || len(arts.Results) != 1 {
		t.Fatalf("search_artifacts while marked = %+v, %v; want degraded with the vector match", arts, err)
	}
	doms, err := reg.SearchDomains(ctx, publicID, core.SearchDomainsOptions{Query: "zebra", TopK: 5})
	if err != nil || !doms.Degraded {
		t.Fatalf("search_domains while marked = %+v, %v; want degraded", doms, err)
	}
	if _, err := reg.Reembed(ctx, core.ReembedOptions{OnlyIfMissing: true}); err != nil {
		t.Fatal(err)
	}
	if arts, _ := reg.SearchArtifacts(ctx, publicID, core.SearchArtifactsOptions{Query: "zebra", TopK: 5}); !arts.Degraded {
		t.Errorf("an --only-missing pass cleared the mark; want only a full pass to clear it")
	}
	if _, err := reg.Reembed(ctx, core.ReembedOptions{}); err != nil {
		t.Fatal(err)
	}
	if arts, _ := reg.SearchArtifacts(ctx, publicID, core.SearchArtifactsOptions{Query: "zebra", TopK: 5}); arts.Degraded {
		t.Errorf("search_artifacts after a full re-embed still degraded")
	}
	res, err := reg.ReembedDomains(ctx)
	if err != nil || res.Total != 1 || res.Succeeded != 1 {
		t.Errorf("ReembedDomains = %+v, %v; want one domain re-embedded", res, err)
	}
}
