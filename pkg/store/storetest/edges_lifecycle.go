package storetest

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// edgesFollowTheirArtifact covers the dependency edges that would outlive the
// artifact that recorded them. A removal tombstones the removed artifact's
// edges with its own time. HasLegacyEdges reports the edges an earlier
// release stored with no layer, except those of an artifact with a version
// that names no layer, and RebuildLegacyEdges deletes them and records the
// derived edges of the stored versions with each version's layer and
// soft-delete time, skipping a version that is gone and an edge already
// stored; a rebuild that finds no such edge changes nothing. The rebuilt
// edges follow their layer through unregister and restore.
//
// Spec: §7.3.1 (Removed artifacts), §8.4
func edgesFollowTheirArtifact(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	rec := func(layerID, id string) store.ManifestRecord {
		r := manifestRec("t", id, "1.0.0", "h-"+id)
		r.Layer = layerID
		return r
	}
	edge := func(from, layerID string) store.DependencyEdge {
		return store.DependencyEdge{From: from, To: "target", Kind: "delegates_to", Layer: layerID}
	}
	for _, id := range []string{"notes", "kept"} {
		must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: id, SourceType: "local", LocalPath: "/" + id}))
	}
	mustPut(t, s, rec("notes", "removed/a"))
	mustPut(t, s, rec("notes", "old/a"))
	mustPut(t, s, rec("kept", "kept/a"))
	mustPut(t, s, rec("", "nolayer/a"))
	must(t, s.PutDependency(ctx, "t", edge("removed/a", "notes"), ""))
	for _, from := range []string{"kept/a", "old/a", "nolayer/a", "gone/x"} {
		must(t, s.PutDependency(ctx, "t", edge(from, ""), ""))
	}
	must(t, s.SoftDeleteArtifacts(ctx, "t", "notes", []string{"removed/a", "old/a"}, time.Now(), ""))
	dependents := func() string {
		deps, err := s.DependentsOf(ctx, "t", "target")
		must(t, err)
		deg, err := s.DependencyInDegree(ctx, "t")
		must(t, err)
		var from []string
		for _, e := range deps {
			from = append(from, e.From+"@"+e.Layer)
		}
		sort.Strings(from)
		return fmt.Sprintf("%s in-degree=%d", strings.Join(from, ","), deg["target"])
	}
	got := []string{"removed " + dependents()}
	derived := []store.VersionEdge{
		{Version: "1.0.0", Edge: edge("kept/a", "kept")},
		{Version: "1.0.0", Edge: edge("old/a", "notes")},
		{Version: "1.0.0", Edge: edge("removed/a", "notes")},
		{Version: "9.9.9", Edge: edge("kept/a", "kept")},
	}
	has, err := s.HasLegacyEdges(ctx, "t")
	must(t, err)
	first, err := s.RebuildLegacyEdges(ctx, "t", derived)
	must(t, err)
	got = append(got, fmt.Sprintf("has=%v rebuild=%+v %s", has, first, dependents()))
	has, err = s.HasLegacyEdges(ctx, "t")
	must(t, err)
	second, err := s.RebuildLegacyEdges(ctx, "t", derived)
	must(t, err)
	got = append(got, fmt.Sprintf("has=%v again=%+v %s", has, second, dependents()))
	must(t, s.DeleteLayerConfig(ctx, "t", "kept"))
	got = append(got, "unregistered "+dependents())
	must(t, s.RestoreLayerConfig(ctx, "t", "kept"))
	got = append(got, "restored "+dependents())
	want := strings.Join([]string{
		"removed gone/x@,kept/a@,nolayer/a@,old/a@ in-degree=4",
		"has=true rebuild={Deleted:3 Recorded:2} kept/a@kept,nolayer/a@ in-degree=2",
		"has=false again={Deleted:0 Recorded:0} kept/a@kept,nolayer/a@ in-degree=2",
		"unregistered nolayer/a@ in-degree=1",
		"restored kept/a@kept,nolayer/a@ in-degree=2",
	}, "\n")
	if strings.Join(got, "\n") != want {
		t.Errorf("edges and their artifact:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
	}
}
