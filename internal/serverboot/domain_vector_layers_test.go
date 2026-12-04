package serverboot

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// topicEmbedder places text on an axis by the topic it names, standing in for
// an embedding model that puts related text close together: "merger" and
// "nightingale" on axis 3, "partnership" between axes 0 and 3, and everything
// else on axis 0.
type topicEmbedder struct{}

func (topicEmbedder) ID() string      { return "topic" }
func (topicEmbedder) Model() string   { return "topic" }
func (topicEmbedder) Dimensions() int { return 8 }
func (topicEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		v := make([]float32, 8)
		lt := strings.ToLower(t)
		switch {
		case strings.Contains(lt, "nightingale"), strings.Contains(lt, "merger"):
			v[3] = 1
		case strings.Contains(lt, "partnership"):
			v[0], v[3] = 1, 0.5
		default:
			v[0] = 1
		}
		out[i] = v
	}
	return out, nil
}

func domainVectorArtifact(desc string) string {
	return "---\ntype: agent\nversion: 1.0.0\ndescription: " + desc + "\nsensitivity: low\n---\n\nbody of " + desc + "\n"
}

// domainVectorBackends opens each metadata store and vector backend pair the
// test runs against: the in-process pair and the standalone SQLite pair.
func domainVectorBackends(t *testing.T) map[string]func(t *testing.T) (store.Store, vector.Provider) {
	t.Helper()
	return map[string]func(t *testing.T) (store.Store, vector.Provider){
		"memory": func(t *testing.T) (store.Store, vector.Provider) {
			return store.NewMemory(), vector.NewMemory(8)
		},
		"sqlite": func(t *testing.T) (store.Store, vector.Provider) {
			dir := t.TempDir()
			st, err := store.OpenSQLite(filepath.Join(dir, "podium.db"))
			if err != nil {
				t.Fatalf("OpenSQLite: %v", err)
			}
			t.Cleanup(func() { _ = st.Close() })
			v, err := vector.OpenSQLiteVec(vector.SQLiteVecConfig{Path: filepath.Join(dir, "vec.db"), Dimensions: 8})
			if err != nil {
				t.Fatalf("OpenSQLiteVec: %v", err)
			}
			t.Cleanup(func() { _ = v.Close() })
			return st, v
		},
	}
}

// domainRowsAt counts the domain-index rows the vector backend holds for path.
func domainRowsAt(t *testing.T, v vector.Provider, path string) int {
	t.Helper()
	probe := make([]float32, 8)
	probe[0] = 1
	matches, err := v.Query(context.Background(), "t", probe, 100, vector.AnyLayer())
	if err != nil {
		t.Fatalf("vector Query: %v", err)
	}
	n := 0
	for _, m := range matches {
		if m.ArtifactID == path && strings.HasPrefix(m.Version, "@domain") {
			n++
		}
	}
	return n
}

// Spec: §4.7 — "Visibility filtering applies identically" to domain
// embeddings. A layer the caller cannot see that ingests a DOMAIN.md at a
// path a visible layer also documents must neither replace the visible
// layer's embedding nor rank the path for that caller. Before the fix the
// domain index held one row per path, written by whichever layer ingested
// last, so bob's search_domains ranked the public finance domain by the
// hidden board layer's DOMAIN.md text.
func TestDomainVectors_HiddenLayerDOMAINmdNeitherReplacesNorRanks(t *testing.T) {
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
			alice := layer.Identity{Sub: "alice@acme.com", Email: "alice@acme.com", IsAuthenticated: true}
			top := func(id layer.Identity) string {
				t.Helper()
				res, err := reg.SearchDomains(ctx, id, core.SearchDomainsOptions{Query: "merger", TopK: 1})
				if err != nil {
					t.Fatalf("SearchDomains: %v", err)
				}
				if res.Degraded || len(res.Domains) != 1 {
					t.Fatalf("SearchDomains = %+v, want one hybrid result", res)
				}
				return res.Domains[0].Path
			}

			ingestLayer("pub", fstest.MapFS{
				"finance/DOMAIN.md":            {Data: []byte("---\ndescription: Finance overview\n---\n")},
				"finance/expenses/ARTIFACT.md": {Data: []byte(domainVectorArtifact("expense helper"))},
				"marketing/DOMAIN.md":          {Data: []byte("---\ndescription: Brand partnership programs\n---\n")},
				"marketing/brand/ARTIFACT.md":  {Data: []byte(domainVectorArtifact("brand helper"))},
			})
			if got := top(bob); got != "marketing" {
				t.Fatalf("control: bob's top domain for %q before the hidden ingest = %q, want marketing", "merger", got)
			}

			ingestLayer("board", fstest.MapFS{
				"finance/DOMAIN.md":               {Data: []byte("---\ndescription: Project Nightingale acquisition of Globex\n---\n")},
				"finance/nightingale/ARTIFACT.md": {Data: []byte(domainVectorArtifact("deal room"))},
			})
			if got := top(bob); got != "marketing" {
				t.Errorf("bob's top domain for %q = %q after a layer he cannot see ingested finance/DOMAIN.md, want marketing", "merger", got)
			}
			if got := domainRowsAt(t, vec, "finance"); got != 2 {
				t.Errorf("domain index holds %d rows for finance, want one per contributing layer (2)", got)
			}
			// alice sees both layers, so the board layer's DOMAIN.md ranks finance for her.
			if got := top(alice); got != "finance" {
				t.Errorf("alice's top domain for %q = %q, want finance (ranked by the board DOMAIN.md she can see)", "merger", got)
			}

			// A full re-embed rewrites the domain index per layer and keeps both rows.
			if _, err := reg.Reembed(ctx, core.ReembedOptions{}); err != nil {
				t.Fatalf("Reembed: %v", err)
			}
			if got := top(bob); got != "marketing" {
				t.Errorf("after re-embed, bob's top domain for %q = %q, want marketing", "merger", got)
			}
			if got := domainRowsAt(t, vec, "finance"); got != 2 {
				t.Errorf("after re-embed the domain index holds %d rows for finance, want 2", got)
			}
		})
	}
}
