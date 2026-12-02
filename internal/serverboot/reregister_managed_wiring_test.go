package serverboot

import (
	"context"
	"testing"
	"testing/fstest"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// Spec: §4.7 (Domain embeddings) — with the production managed wiring, a
// layer ID registered again ranks no path by the earlier registration's
// DOMAIN.md. On a managed backend ingest writes no DOMAIN.md embedding. A layer
// ID registered again revives the earlier registration's tombstoned DOMAIN.md
// record at the same path (the upsert clears deleted_at), so the earlier
// registration's @domain:<layer> embedding is never purged and ranks the path
// for the new registration's readers.
func TestReregistration_ManagedWiringRanksNoEarlierDOMAINmd(t *testing.T) {
	ctx := core.ContextWithTenant(context.Background(), "t")
	st := store.NewMemory()
	_ = st.CreateTenant(ctx, store.Tenant{ID: "t"})
	vec := vector.NewMemory(8)
	emb := topicEmbedder{}
	ing := func(layerID string, files fstest.MapFS) {
		t.Helper()
		// The managed wiring: no Embedder or DomainVectorPut at ingest.
		if _, err := ingest.Ingest(ctx, st, ingest.Request{TenantID: "t", LayerID: layerID, Files: files, DomainVectorDelete: buildDomainVectorDelete(vec)}); err != nil {
			t.Fatalf("ingest %s: %v", layerID, err)
		}
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "pub", SourceType: "local", LocalPath: "/x/pub", Public: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "board", SourceType: "local", LocalPath: "/x/board", Users: []string{"alice@acme.com"}}); err != nil {
		t.Fatal(err)
	}
	ing("pub", fstest.MapFS{
		"marketing/DOMAIN.md":         {Data: []byte("---\ndescription: Brand partnership programs\n---\n")},
		"marketing/brand/ARTIFACT.md": {Data: []byte(domainVectorArtifact("brand helper"))},
	})
	ing("board", fstest.MapFS{
		"finance/DOMAIN.md":               {Data: []byte("---\ndescription: Project Nightingale acquisition of Globex\n---\n")},
		"finance/nightingale/ARTIFACT.md": {Data: []byte(domainVectorArtifact("deal room"))},
	})
	alicesOnly := []layer.Layer{
		{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}},
		{ID: "board", Precedence: 2, Visibility: layer.Visibility{Users: []string{"alice@acme.com"}}},
	}
	// The operator follows the upgrade notes: a full re-embed writes the
	// board registration's domain embedding.
	if _, err := core.New(st, "t", alicesOnly).WithVectorSearch(vec, emb).Reembed(ctx, core.ReembedOptions{}); err != nil {
		t.Fatal(err)
	}
	// board is unregistered, and the ID is registered again by someone else,
	// public, with its own finance/DOMAIN.md.
	if err := st.DeleteLayerConfig(ctx, "t", "board"); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "board", SourceType: "local", LocalPath: "/y/board", Public: true}); err != nil {
		t.Fatal(err)
	}
	ing("board", fstest.MapFS{
		"finance/DOMAIN.md":            {Data: []byte("---\ndescription: Finance overview\n---\n")},
		"finance/expenses/ARTIFACT.md": {Data: []byte(domainVectorArtifact("expense helper"))},
	})
	reg := core.New(st, "t", []layer.Layer{
		{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}},
		{ID: "board", Precedence: 2, Visibility: layer.Visibility{Public: true}},
	}).WithVectorSearch(vec, emb)
	bob := layer.Identity{Sub: "bob@acme.com", Email: "bob@acme.com", IsAuthenticated: true}
	res, err := reg.SearchDomains(ctx, bob, core.SearchDomainsOptions{Query: "merger", TopK: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Domains) == 1 && res.Domains[0].Path == "finance" {
		t.Errorf("bob's top domain for %q is finance, ranked by the earlier registration's DOMAIN.md (Nightingale), which he could never see", "merger")
	}
}
