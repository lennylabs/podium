package core_test

import (
	"context"
	"testing"
	"testing/fstest"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// §4.7.3 "frequently-depended-on artifacts surface higher": the reverse-
// dependency in-degree breaks a BM25 tie so the more-depended-on artifact
// ranks first.
func TestSearchArtifacts_DependencyRerank(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"tools/aaa/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentManifest("shared helper"))},
		"tools/bbb/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentManifest("shared helper"))},
	}
	ctx := context.Background()

	// Control: equal BM25, no dependents, so the tie breaks alphabetically.
	ctrl := core.New(seedDepStore(t, fsys), tenant, depPublicLayers())
	res, err := ctrl.SearchArtifacts(ctx, publicID, core.SearchArtifactsOptions{Query: "helper"})
	if err != nil {
		t.Fatalf("SearchArtifacts: %v", err)
	}
	if len(res.Results) != 2 || res.Results[0].ID != "tools/aaa" {
		t.Fatalf("control order = %v, want tools/aaa first", ids(res.Results))
	}

	// tools/bbb gains two distinct dependents; its in-degree lifts it over the
	// alphabetical winner. A second edge kind from the same source must not
	// inflate the count.
	fsys["consumer/one/ARTIFACT.md"] = &fstest.MapFile{Data: []byte(agentManifest("routes tickets"))}
	fsys["consumer/two/ARTIFACT.md"] = &fstest.MapFile{Data: []byte(agentManifest("files reports"))}
	st := seedDepStore(t, fsys)
	putDep(t, st, store.DependencyEdge{From: "consumer/one", To: "tools/bbb", Kind: "delegates_to", Layer: "L"})
	putDep(t, st, store.DependencyEdge{From: "consumer/two", To: "tools/bbb", Kind: "delegates_to", Layer: "L"})
	putDep(t, st, store.DependencyEdge{From: "consumer/two", To: "tools/bbb", Kind: "mcpServers", Layer: "L"})
	reg := core.New(st, tenant, depPublicLayers())
	res, err = reg.SearchArtifacts(ctx, publicID, core.SearchArtifactsOptions{Query: "helper"})
	if err != nil {
		t.Fatalf("SearchArtifacts: %v", err)
	}
	if len(res.Results) != 2 || res.Results[0].ID != "tools/bbb" {
		t.Errorf("dependency-reranked order = %v, want tools/bbb first", ids(res.Results))
	}
}

func seedDepStore(t *testing.T, fsys fstest.MapFS) *store.Memory {
	t.Helper()
	st := store.NewMemory()
	if err := st.CreateTenant(context.Background(), store.Tenant{ID: tenant}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	if _, err := ingest.Ingest(context.Background(), st, ingest.Request{TenantID: tenant, LayerID: "L", Files: fsys}); err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	return st
}

func depPublicLayers() []layer.Layer {
	return []layer.Layer{{ID: "L", Visibility: layer.Visibility{Public: true}, Precedence: 1}}
}

func putDep(t *testing.T, st *store.Memory, e store.DependencyEdge) {
	t.Helper()
	if err := st.PutDependency(context.Background(), tenant, e, ""); err != nil {
		t.Fatalf("PutDependency: %v", err)
	}
}

// targetRecorder records the targets of each DependencySources read. With
// everything set it reads the edges of every target the tenant's edges name,
// which is the unbounded read the ranking made before it passed its
// candidates.
type targetRecorder struct {
	*store.Memory
	everything bool
	reads      [][]string
}

func (s *targetRecorder) DependencySources(ctx context.Context, tenantID string, targets []string) ([]store.DependencySource, error) {
	s.reads = append(s.reads, append([]string(nil), targets...))
	if s.everything {
		targets = []string{"tools/aaa", "tools/bbb", "other/unranked"}
	}
	return s.Memory.DependencySources(ctx, tenantID, targets)
}

// Spec: §4.7.3 — a ranked search reads only the edges that end at the IDs it
// ranks: the dependency read names tools/aaa and tools/bbb and never
// other/unranked, which the query does not match, and the results equal
// those of a read of every edge of the tenant.
func TestSearchArtifacts_DependencyReadNamesOnlyRankedIDs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	search := func(everything bool) (*targetRecorder, []string) {
		fsys := fstest.MapFS{
			"tools/aaa/ARTIFACT.md":      &fstest.MapFile{Data: []byte(agentManifest("shared helper"))},
			"tools/bbb/ARTIFACT.md":      &fstest.MapFile{Data: []byte(agentManifest("shared helper"))},
			"consumer/one/ARTIFACT.md":   &fstest.MapFile{Data: []byte(agentManifest("routes tickets"))},
			"other/unranked/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentManifest("files reports"))},
		}
		st := &targetRecorder{Memory: seedDepStore(t, fsys), everything: everything}
		putDep(t, st.Memory, store.DependencyEdge{From: "consumer/one", To: "tools/bbb", Kind: "delegates_to", Layer: "L"})
		putDep(t, st.Memory, store.DependencyEdge{From: "consumer/one", To: "other/unranked", Kind: "delegates_to", Layer: "L"})
		res, err := core.New(st, tenant, depPublicLayers()).SearchArtifacts(ctx, publicID, core.SearchArtifactsOptions{Query: "helper"})
		if err != nil {
			t.Fatalf("SearchArtifacts: %v", err)
		}
		return st, ids(res.Results)
	}
	bounded, got := search(false)
	_, unbounded := search(true)
	if len(bounded.reads) != 1 || len(bounded.reads[0]) != 2 || bounded.reads[0][0] == "other/unranked" || bounded.reads[0][1] == "other/unranked" {
		t.Errorf("dependency reads = %v, want one read of tools/aaa and tools/bbb alone", bounded.reads)
	}
	if len(got) != 2 || got[0] != "tools/bbb" || len(unbounded) != 2 || got[0] != unbounded[0] || got[1] != unbounded[1] {
		t.Errorf("results = %v, with every edge read %v; want tools/bbb first in both", got, unbounded)
	}
}
