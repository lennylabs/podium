package core

import (
	"context"
	"errors"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// domainsFail fails ListDomains.
type domainsFail struct{ store.Store }

func (domainsFail) ListDomains(context.Context, string) ([]store.DomainRecord, error) {
	return nil, errors.New("store down")
}

// Spec: §8.4 — the sweep's rewrite writes only rows the store serves in the
// layer the selection named, writes nothing without vector search, and
// reports every DOMAIN.md record when the records cannot be read.
func TestRewriteServedVectors_SkipsRowsNotServedThere(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{"a", "b"} {
		if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: l, SourceType: "local", LocalPath: "/" + l}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: "x", Version: "1.0.0",
		ContentHash: "sha256:x", Type: "agent", Description: "d", Layer: "b"}); err != nil {
		t.Fatal(err)
	}
	rows := store.RemovedRows{
		// x@1.0.0 is served by layer b, not by the selected layer a; y is gone.
		Versions: []store.ManifestRecord{
			{ArtifactID: "x", Version: "1.0.0", Layer: "a"},
			{ArtifactID: "y", Version: "1.0.0", Layer: "a"},
		},
		Domains: []store.StoredDomain{{DomainRecord: store.DomainRecord{Layer: "a", Path: "hr"}}},
	}
	if got := New(st, "t", nil).RewriteServedVectors(ctx, "t", rows); got != nil {
		t.Errorf("without vector search = %v, want nil", got)
	}
	vec := vector.NewMemory(8)
	reg := New(st, "t", nil).WithVectorSearch(vec, staticEmbedder{dim: 8})
	if got := reg.RewriteServedVectors(ctx, "t", rows); len(got) != 0 {
		t.Errorf("failures = %v, want none", got)
	}
	unit := make([]float32, 8)
	unit[0] = 1
	if got, _ := vec.Query(ctx, "t", unit, 10, vector.Layers("a", "b")); len(got) != 0 {
		t.Errorf("vectors written for rows not served in the selected layer: %v", got)
	}
	failing := New(domainsFail{st}, "t", nil).WithVectorSearch(vec, staticEmbedder{dim: 8})
	got := failing.RewriteServedVectors(ctx, "t", store.RemovedRows{Domains: rows.Domains})
	if len(got) != 1 || got[0].ArtifactID != "hr" || got[0].Version != DomainVectorVersion("a") {
		t.Errorf("failures when the records cannot be read = %v, want hr@%s", got, DomainVectorVersion("a"))
	}
}
