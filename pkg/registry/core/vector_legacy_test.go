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

// Spec: §13.12 — PODIUM_VECTOR_SEARCH_MAX_ROWS lowers the rows one search
// reads; the window stops before a request that would pass it.
func TestSearchArtifacts_VectorRowBudgetIsTunable(t *testing.T) {
	st, v, q := wideLayerFixture(t, 2000)
	cm := &countingMemory{Memory: v}
	reg := core.New(st, "t", []layer.Layer{{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).
		WithVectorSearch(cm, scriptedEmbedder{dim: 8, vecs: map[string][]float32{"zebra": q}}).
		WithVectorSearchMaxRows(100)
	if _, err := reg.SearchArtifacts(context.Background(), publicID, core.SearchArtifactsOptions{Query: "zebra", Scope: "narrow", TopK: 10}); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(cm.ks) != "[4 16 64]" || cm.rows > 100 {
		t.Errorf("budget 100: windows %v, rows read %d; want [4 16 64] and at most 100 rows", cm.ks, cm.rows)
	}
	if core.DefaultVectorSearchMaxRows != 1000 {
		t.Errorf("DefaultVectorSearchMaxRows = %d, want the documented 1000", core.DefaultVectorSearchMaxRows)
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
		Raw: []byte("---\ndescription: quokka domain\n---\n")}, ""); err != nil {
		t.Fatal(err)
	}
	v := vector.NewMemory(dim)
	q := basis(dim, 3)
	if err := v.Put(ctx, "t", "pub", "pub/x", "1.0.0", q); err != nil {
		t.Fatal(err)
	}
	reg := core.New(st, "t", []layer.Layer{{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).
		WithVectorSearch(v, scriptedEmbedder{dim: dim, vecs: map[string][]float32{"zebra": q}})
	if err := st.SetVectorLayerMark(ctx, "t", true); err != nil {
		t.Fatal(err)
	}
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
