package serverboot

import (
	"context"
	"fmt"
	"testing"
	"testing/fstest"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §4.6, §4.7 — the vector query is restricted to the layers the caller
// can see. Before the fix search_artifacts and search_domains asked the
// vector backend for the nearest rows of the whole tenant, four times top_k of
// them, and filtered the result to the caller's view afterwards, so rows of a
// layer the caller cannot see that sat nearer the query filled the window and
// pushed the caller's own vector-only match out of the results. Which results a
// caller received then depended on the content of layers that caller cannot
// see.
func TestVectorQuery_HiddenLayerRowsDoNotCrowdOutVisibleMatches(t *testing.T) {
	for name, open := range domainVectorBackends(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			st, vec := open(t)
			if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
				t.Fatal(err)
			}
			emb := topicEmbedder{}
			civ := buildCollocatedVectorIngest(vec, emb, false, nil)
			ingestLayer := func(layerID string, files fstest.MapFS) {
				t.Helper()
				if _, err := ingest.Ingest(ctx, st, ingest.Request{
					TenantID: "t", LayerID: layerID, Files: files,
					Embedder: civ.Embedder, VectorPut: civ.VectorPut, DomainVectorPut: civ.DomainVectorPut,
				}); err != nil {
					t.Fatalf("ingest %s: %v", layerID, err)
				}
			}
			layers := []layer.Layer{
				{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}},
				{ID: "board", Precedence: 2, Visibility: layer.Visibility{Users: []string{"alice@acme.com"}}},
			}
			reg := core.New(st, "t", layers).WithVectorSearch(vec, emb)
			bob := layer.Identity{Sub: "bob@acme.com", Email: "bob@acme.com", IsAuthenticated: true}
			artifacts := func() []string {
				t.Helper()
				res, err := reg.SearchArtifacts(ctx, bob, core.SearchArtifactsOptions{Query: "merger", TopK: 1})
				if err != nil {
					t.Fatalf("SearchArtifacts: %v", err)
				}
				var out []string
				for _, r := range res.Results {
					out = append(out, r.ID)
				}
				return out
			}
			domains := func() []string {
				t.Helper()
				res, err := reg.SearchDomains(ctx, bob, core.SearchDomainsOptions{Query: "merger", TopK: 1})
				if err != nil {
					t.Fatalf("SearchDomains: %v", err)
				}
				var out []string
				for _, d := range res.Domains {
					out = append(out, d.Path)
				}
				return out
			}

			// The query "merger" shares no term with any text below, so only
			// the vector ranker can match. The visible artifact and domain sit
			// at cosine 0.45 from the query.
			ingestLayer("pub", fstest.MapFS{
				"marketing/DOMAIN.md":           {Data: []byte("---\ndescription: Brand partnership programs\n---\n")},
				"marketing/vendor/ARTIFACT.md":  {Data: []byte(domainVectorArtifact("partnership checklist"))},
				"marketing/generic/ARTIFACT.md": {Data: []byte(domainVectorArtifact("unrelated helper"))},
			})
			if got := artifacts(); len(got) != 1 || got[0] != "marketing/vendor" {
				t.Fatalf("control: bob's search_artifacts before the hidden ingest = %v, want [marketing/vendor]", got)
			}
			if got := domains(); len(got) != 1 || got[0] != "marketing" {
				t.Fatalf("control: bob's search_domains before the hidden ingest = %v, want [marketing]", got)
			}

			// A layer bob cannot see ingests artifacts and domains that sit
			// exactly on the query.
			hidden := fstest.MapFS{}
			for i := range 6 {
				dir := fmt.Sprintf("deals/d%d", i)
				hidden[dir+"/DOMAIN.md"] = &fstest.MapFile{Data: []byte("---\ndescription: Nightingale deal room\n---\n")}
				hidden[dir+"/room/ARTIFACT.md"] = &fstest.MapFile{Data: []byte(domainVectorArtifact("nightingale target"))}
			}
			ingestLayer("board", hidden)

			if got := artifacts(); len(got) != 1 || got[0] != "marketing/vendor" {
				t.Errorf("bob's search_artifacts after a layer he cannot see ingested = %v, want [marketing/vendor]", got)
			}
			if got := domains(); len(got) != 1 || got[0] != "marketing" {
				t.Errorf("bob's search_domains after a layer he cannot see ingested = %v, want [marketing]", got)
			}
		})
	}
}
