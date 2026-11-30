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
// edges with its own time. The unserved-row pass gives an edge an earlier
// release stored with no layer the layer of a served version of its from
// artifact, or of its most recently soft-deleted version together with that
// version's time, deletes such an edge whose from artifact is not stored, and
// leaves one whose from artifact names no layer; the layered edge then
// follows its layer through unregister and restore, an unregister claims an
// edge with no layer that its artifacts recorded after the pass, and a later
// pass changes nothing.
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
	mustPut(t, s, rec("notes", "removed/legacy"))
	mustPut(t, s, rec("kept", "kept/a"))
	mustPut(t, s, rec("", "nolayer/a"))
	must(t, s.PutDependency(ctx, "t", edge("removed/a", "notes"), ""))
	for _, from := range []string{"removed/legacy", "kept/a", "nolayer/a", "never/stored"} {
		must(t, s.PutDependency(ctx, "t", edge(from, ""), ""))
	}
	must(t, s.SoftDeleteArtifacts(ctx, "t", "notes", []string{"removed/a", "removed/legacy"}, time.Now(), ""))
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
	first, err := s.TombstoneUnservedRows(ctx, store.UnservedDependencyRows, time.Now())
	must(t, err)
	got = append(got, fmt.Sprintf("pass=%+v %s", first, dependents()))
	// A replica of an earlier release records an edge with no layer after
	// the pass; the unregister claims it for the layer that stores kept/a.
	must(t, s.PutDependency(ctx, "t", edge("kept/a", ""), ""))
	must(t, s.DeleteLayerConfig(ctx, "t", "kept"))
	got = append(got, "unregistered "+dependents())
	must(t, s.RestoreLayerConfig(ctx, "t", "kept"))
	second, err := s.TombstoneUnservedRows(ctx, store.UnservedDependencyRows, time.Now())
	must(t, err)
	got = append(got, fmt.Sprintf("restored pass=%+v %s", second, dependents()))
	want := strings.Join([]string{
		"removed kept/a@,never/stored@,nolayer/a@,removed/legacy@ in-degree=4",
		"pass={OnUnregisteredLayer:0 WithoutLayer:0 LegacyLayered:2 LegacyDeleted:1} kept/a@kept,nolayer/a@ in-degree=2",
		"unregistered nolayer/a@ in-degree=1",
		"restored pass={OnUnregisteredLayer:0 WithoutLayer:0 LegacyLayered:0 LegacyDeleted:0} kept/a@kept,kept/a@kept,nolayer/a@ in-degree=2",
	}, "\n")
	if strings.Join(got, "\n") != want {
		t.Errorf("edges and their artifact:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
	}
}
