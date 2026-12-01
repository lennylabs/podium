package ingest_test

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §4.7 (Domain embeddings) — a cycle that embeds no DOMAIN.md deletes
// the layer's embedding of each DOMAIN.md it stores new, changed, or revived
// from a soft-deleted record, and leaves an unchanged one; a deletion that
// fails is reported as an embedding failure. A cycle that embeds DOMAIN.md
// files does not call it.
func TestIngest_UnembeddedDomainDeletesStaleEmbedding(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/x"}); err != nil {
		t.Fatal(err)
	}
	var deleted []string
	var failDelete error
	cycle := func(files fstest.MapFS) *ingest.Result {
		t.Helper()
		deleted = nil
		res, err := ingest.Ingest(ctx, st, ingest.Request{TenantID: "t", LayerID: "L", Files: files,
			DomainVectorDelete: func(_ context.Context, tenant, layerID, path string) error {
				deleted = append(deleted, tenant+"/"+layerID+"/"+path)
				return failDelete
			}})
		if err != nil {
			t.Fatal(err)
		}
		sort.Strings(deleted)
		return res
	}
	domain := func(desc string) *fstest.MapFile {
		return &fstest.MapFile{Data: []byte("---\ndescription: " + desc + "\n---\n")}
	}
	cycle(fstest.MapFS{"a/DOMAIN.md": domain("alpha"), "b/DOMAIN.md": domain("beta")})
	if strings.Join(deleted, ",") != "t/L/a,t/L/b" {
		t.Errorf("first cycle deleted %v, want a and b (new records)", deleted)
	}
	cycle(fstest.MapFS{"a/DOMAIN.md": domain("alpha"), "b/DOMAIN.md": domain("beta changed")})
	if strings.Join(deleted, ",") != "t/L/b" {
		t.Errorf("second cycle deleted %v, want b only (changed)", deleted)
	}
	// The layer is unregistered and registered again; its first cycle
	// revives a's record with the same text.
	if err := st.DeleteLayerConfig(ctx, "t", "L"); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/y"}); err != nil {
		t.Fatal(err)
	}
	cycle(fstest.MapFS{"a/DOMAIN.md": domain("alpha")})
	if strings.Join(deleted, ",") != "t/L/a" {
		t.Errorf("cycle after the registration deleted %v, want a (revived)", deleted)
	}
	failDelete = errors.New("index down")
	res := cycle(fstest.MapFS{"a/DOMAIN.md": domain("alpha again")})
	if len(res.EmbeddingFailures) != 1 || res.EmbeddingFailures[0].ArtifactID != "a" ||
		!strings.Contains(res.EmbeddingFailures[0].Reason, "vector delete: index down") {
		t.Errorf("embedding failures = %+v, want a's failed deletion", res.EmbeddingFailures)
	}
	// The failed deletion stays marked, and the next cycle retries it although
	// the record did not change.
	if pending, _ := st.ListDomainEmbeddingsPending(ctx, "t"); len(pending) != 1 || pending[0].Path != "a" {
		t.Errorf("pending after a failed deletion = %+v, want a", pending)
	}
	failDelete = nil
	cycle(fstest.MapFS{"a/DOMAIN.md": domain("alpha again")})
	if strings.Join(deleted, ",") != "t/L/a" {
		t.Errorf("unchanged cycle after a failed deletion deleted %v, want a's retry", deleted)
	}
	if pending, _ := st.ListDomainEmbeddingsPending(ctx, "t"); len(pending) != 0 {
		t.Errorf("pending after the retried deletion = %+v, want none", pending)
	}

	// A cycle that embeds DOMAIN.md files writes the embedding instead.
	failDelete = nil
	var puts int
	if _, err := ingest.Ingest(ctx, st, ingest.Request{TenantID: "t", LayerID: "L",
		Files:    fstest.MapFS{"a/DOMAIN.md": domain("alpha embedded")},
		Embedder: func(context.Context, string) ([]float32, error) { return []float32{1}, nil },
		DomainVectorPut: func(context.Context, string, string, string, []float32) error {
			puts++
			return nil
		},
		DomainVectorDelete: func(context.Context, string, string, string) error {
			t.Errorf("an embedding cycle called the stale-embedding deletion")
			return nil
		}}); err != nil {
		t.Fatal(err)
	}
	if puts != 1 {
		t.Errorf("embedding cycle wrote %d domain embedding(s), want 1", puts)
	}
}
