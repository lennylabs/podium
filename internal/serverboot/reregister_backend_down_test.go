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

// Spec: §4.7 (Domain embeddings), §8.4 — with the vector backend down at the
// registration over a layer ID and at its first ingest, the earlier
// registration's DOMAIN.md embedding ranks no path: the ingest marks it as
// pending deletion, search_domains reads no marked embedding, and the next
// ingest after the backend recovers deletes it. Before the fix the failed
// deletion was never retried. On a managed backend ingest writes no DOMAIN.md
// embedding. A layer
// ID registered again revives the earlier registration's tombstoned DOMAIN.md
// record at the same path (the upsert clears deleted_at), so the earlier
// registration's @domain:<layer> embedding is never purged and ranks the path
// for the new registration's readers.
func TestReregistration_BackendDownLeavesNoStaleRanking(t *testing.T) {
	ctx := core.ContextWithTenant(context.Background(), "t")
	st := store.NewMemory()
	_ = st.CreateTenant(ctx, store.Tenant{ID: "t"})
	mem := vector.NewMemory(8)
	vec := &r7Flaky{Memory: mem}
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
	vec.down = true // the backend is down at the registration and its first ingest
	reset := registrationVectorReset(storeRetention{st: st, vec: vec})
	reset(ctx, "t", "board")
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
	vec.down = false // the backend recovers; later ingests change nothing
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
	// The recovered backend's ingest deleted the embedding and cleared its
	// mark.
	if pending, _ := st.ListDomainEmbeddingsPending(ctx, "t"); len(pending) != 0 {
		t.Errorf("pending DOMAIN.md embedding deletions after the recovered ingest = %+v, want none", pending)
	}
	if _, ok := layersOfRows(t, mem)["finance@"+core.DomainVectorVersion("board")]; ok {
		t.Errorf("the earlier registration's finance embedding survived the recovered ingest")
	}
}

// Spec: §4.7 (Domain embeddings) — while a DOMAIN.md embedding's deletion is
// pending, search_domains ranks the path by text alone; the store retention
// sweep retries the deletion with no ingest and clears the mark once the
// vector store confirms it, and a full re-embed clears a mark.
func TestStoreRetention_RetriesPendingDomainEmbeddingDeletes(t *testing.T) {
	ctx := core.ContextWithTenant(context.Background(), "t")
	st := store.NewMemory()
	_ = st.CreateTenant(ctx, store.Tenant{ID: "t"})
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "board", SourceType: "local", LocalPath: "/x", Public: true}); err != nil {
		t.Fatal(err)
	}
	mem := vector.NewMemory(8)
	putDomainWithVector(t, st, mem, "board", "finance")
	key := store.DomainKey{Layer: "board", Path: "finance"}
	if err := st.SetDomainEmbeddingPending(ctx, "t", key, true); err != nil {
		t.Fatal(err)
	}
	// The marked embedding ranks nothing: a query on its axis finds no
	// vector-ranked domain.
	reg := core.New(st, "t", []layer.Layer{{ID: "board", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).
		WithVectorSearch(mem, fakeEmbedder{dim: 8})
	res, err := reg.SearchDomains(ctx, layer.Identity{IsPublic: true}, core.SearchDomainsOptions{Query: "zzz", TopK: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Domains) != 0 {
		t.Errorf("search_domains ranked %+v by an embedding pending deletion", res.Domains)
	}
	vec := &r7Flaky{Memory: mem, down: true}
	storeRetention{st: st, vec: vec}.runOnce(ctx)
	if pending, _ := st.ListDomainEmbeddingsPending(ctx, "t"); len(pending) != 1 {
		t.Fatalf("pending after a sweep with the backend down = %+v, want the mark kept", pending)
	}
	vec.down = false
	storeRetention{st: st, vec: vec}.runOnce(ctx)
	if pending, _ := st.ListDomainEmbeddingsPending(ctx, "t"); len(pending) != 0 {
		t.Errorf("pending after a sweep with the backend up = %+v, want none", pending)
	}
	if _, ok := layersOfRows(t, mem)["finance@"+core.DomainVectorVersion("board")]; ok {
		t.Errorf("the sweep left the pending embedding in the index")
	}
	// A re-embed clears a mark, because it writes the record's text.
	if err := st.SetDomainEmbeddingPending(ctx, "t", key, true); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Reembed(ctx, core.ReembedOptions{}); err != nil {
		t.Fatal(err)
	}
	if pending, _ := st.ListDomainEmbeddingsPending(ctx, "t"); len(pending) != 0 {
		t.Errorf("pending after a full re-embed = %+v, want none", pending)
	}
}

type r7Flaky struct {
	*vector.Memory
	down bool
}

func (f *r7Flaky) Delete(ctx context.Context, tenant, layerID, id, version string) error {
	if f.down {
		return vector.ErrUnreachable
	}
	return f.Memory.Delete(ctx, tenant, layerID, id, version)
}

func (f *r7Flaky) DeleteLayer(ctx context.Context, tenant, layerID string) error {
	if f.down {
		return vector.ErrUnreachable
	}
	return f.Memory.DeleteLayer(ctx, tenant, layerID)
}
