package serverboot

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// failingTopicEmbedder is topicEmbedder whose Embed fails for any text that
// contains fail, standing in for an embedding call that errors on one input.
type failingTopicEmbedder struct {
	topicEmbedder
	fail string
}

func (e failingTopicEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	for _, t := range texts {
		if e.fail != "" && strings.Contains(t, e.fail) {
			return nil, errors.New("embedding provider unavailable")
		}
	}
	return e.topicEmbedder.Embed(ctx, texts)
}

// staleFixture ingests a public layer and a board layer whose
// finance/DOMAIN.md talks about the merger, and returns the store, the
// backend, and an ingest function for later board cycles.
func staleFixture(t *testing.T, open func(t *testing.T) (store.Store, vector.Provider), emb failingTopicEmbedder) (store.Store, vector.Provider, func(fstest.MapFS) error) {
	t.Helper()
	ctx := context.Background()
	st, vec := open(t)
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	ing := func(layerID string, files fstest.MapFS, e failingTopicEmbedder) error {
		civ := buildCollocatedVectorIngest(vec, e, false, nil)
		res, err := ingest.Ingest(ctx, st, ingest.Request{TenantID: "t", LayerID: layerID, Files: files,
			Embedder: civ.Embedder, VectorPut: civ.VectorPut, DomainVectorPut: civ.DomainVectorPut})
		if err != nil {
			return err
		}
		if len(res.EmbeddingFailures) > 0 {
			return errors.New(res.EmbeddingFailures[0].Reason)
		}
		return nil
	}
	if err := ing("pub", fstest.MapFS{
		"finance/DOMAIN.md":            {Data: []byte("---\ndescription: Finance overview\n---\n")},
		"finance/expenses/ARTIFACT.md": {Data: []byte(domainVectorArtifact("expense helper"))},
		"marketing/DOMAIN.md":          {Data: []byte("---\ndescription: Brand partnership programs\n---\n")},
		"marketing/brand/ARTIFACT.md":  {Data: []byte(domainVectorArtifact("brand helper"))},
	}, failingTopicEmbedder{}); err != nil {
		t.Fatal(err)
	}
	if err := ing("board", fstest.MapFS{
		"finance/DOMAIN.md":               {Data: []byte("---\ndescription: Project Nightingale acquisition of Globex\n---\n")},
		"finance/nightingale/ARTIFACT.md": {Data: []byte(domainVectorArtifact("deal room"))},
	}, failingTopicEmbedder{}); err != nil {
		t.Fatal(err)
	}
	return st, vec, func(files fstest.MapFS) error { return ing("board", files, emb) }
}

// topDomainForMerger opens both layers to everyone and returns bob's top
// search_domains hit for "merger".
func topDomainForMerger(t *testing.T, st store.Store, vec vector.Provider) string {
	t.Helper()
	reg := core.New(st, "t", []layer.Layer{
		{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}},
		{ID: "board", Precedence: 2, Visibility: layer.Visibility{Public: true}},
	}).WithVectorSearch(vec, topicEmbedder{})
	bob := layer.Identity{Sub: "bob@acme.com", Email: "bob@acme.com", IsAuthenticated: true}
	res, err := reg.SearchDomains(context.Background(), bob, core.SearchDomainsOptions{Query: "merger", TopK: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Domains) != 1 {
		t.Fatalf("SearchDomains = %+v, want one result", res.Domains)
	}
	return res.Domains[0].Path
}

// Spec: §4.7 — when a later cycle finds that a layer's DOMAIN.md has no text
// to embed, does not parse, or fails to embed, the layer's embedding for the
// path is deleted, so the path does not rank by the text the file no longer
// holds. Before the fix the earlier embedding stayed and ranked finance first
// for "merger" after the board layer removed that text.
func TestDomainVectors_StaleEmbeddingDeletedWhenTextGoes(t *testing.T) {
	cases := map[string]struct {
		domainMD string
		emb      failingTopicEmbedder
	}{
		"no embeddable text": {"---\nunlisted: false\n---\n", failingTopicEmbedder{}},
		"embed fails":        {"---\ndescription: Quarterly planning\n---\n", failingTopicEmbedder{fail: "Quarterly"}},
	}
	for name, tc := range cases {
		for backend, open := range domainVectorBackends(t) {
			t.Run(name+"/"+backend, func(t *testing.T) {
				st, vec, board := staleFixture(t, open, tc.emb)
				if got := topDomainForMerger(t, st, vec); got != "finance" {
					t.Fatalf("control: top domain before the change = %q, want finance", got)
				}
				_ = board(fstest.MapFS{
					"finance/DOMAIN.md":               {Data: []byte(tc.domainMD)},
					"finance/nightingale/ARTIFACT.md": {Data: []byte(domainVectorArtifact("deal room"))},
				})
				if got := topDomainForMerger(t, st, vec); got != "marketing" {
					t.Errorf("top domain for %q = %q after board's DOMAIN.md lost its text, want marketing", "merger", got)
				}
			})
		}
	}
}

// Spec: §4.7 — a full re-embed deletes a layer's domain embedding when the
// stored DOMAIN.md has nothing to embed or its embedding fails.
func TestReembed_DeletesStaleDomainEmbedding(t *testing.T) {
	for backend, open := range domainVectorBackends(t) {
		t.Run(backend, func(t *testing.T) {
			ctx := context.Background()
			st, vec, _ := staleFixture(t, open, failingTopicEmbedder{})
			// The stored board DOMAIN.md now holds no embeddable text, as a
			// record written while the vector backend was unavailable would.
			if err := st.PutDomain(ctx, store.DomainRecord{TenantID: "t", Layer: "board", Path: "finance",
				Raw: []byte("---\nunlisted: false\n---\n")}, ""); err != nil {
				t.Fatal(err)
			}
			reg := core.New(st, "t", []layer.Layer{{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).
				WithVectorSearch(vec, failingTopicEmbedder{fail: "Brand"})
			res, err := reg.Reembed(ctx, core.ReembedOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if got := domainRowsAt(t, vec, "finance"); got != 1 {
				t.Errorf("finance domain rows after re-embed = %d, want only pub's (1)", got)
			}
			if got := domainRowsAt(t, vec, "marketing"); got != 0 {
				t.Errorf("marketing domain rows after a failed re-embed = %d, want 0", got)
			}
			if len(res.Failed) != 1 || res.Failed[0].ArtifactID != "marketing" {
				t.Errorf("re-embed failures = %+v, want marketing", res.Failed)
			}
		})
	}
}
