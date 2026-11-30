package server_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// writeRouterAndTarget writes plans/router, whose frontmatter is router, and
// finance/target at targetVersion into dir.
func writeRouterAndTarget(t *testing.T, dir, targetVersion, router string) {
	t.Helper()
	for p, b := range map[string]string{
		"plans/router/ARTIFACT.md": router,
		"finance/target/SKILL.md":  "---\nname: target\nversion: " + targetVersion + "\ndescription: Target notes for the quarterly plan.\n---\n\nbody\n",
	} {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

const (
	delegatingRouter = "---\ntype: agent\nversion: 1.0.0\ndescription: Routes the quarterly acquisition plan requests.\ndelegates_to:\n  - finance/target\n---\n\nRoutes.\n"
	plainRouter      = "---\ntype: agent\nversion: 2.0.0\ndescription: Bob's router, which delegates to nothing.\n---\n\nRoutes.\n"
)

// bobsDependents returns dependents_of(finance/target) for bob.
func bobsDependents(t *testing.T, st store.Store) []core.DependentsEdge {
	t.Helper()
	ctx := context.Background()
	reg, err := core.New(st, "t", nil).WithLayerRows(ctx, "t")
	if err != nil {
		t.Fatal(err)
	}
	edges, err := reg.DependentsOf(ctx, layer.Identity{Sub: "bob", IsAuthenticated: true}, "finance/target")
	if err != nil {
		t.Fatal(err)
	}
	return edges
}

// TestEdges_LegacyEdgeNotInheritedByNextRegistrant is the reviewer's first
// case: an edge an earlier release stored names no layer. Whether a start's
// unserved-row pass gives it the layer of its from artifact first, or a
// replica of the earlier release writes it after that pass, the unregister
// and the purge of the layer take it, and bob, who registers the ID
// afterwards with a router that delegates to nothing, is served no edge, also
// after the next sweep.
//
// Spec: §8.4
func TestEdges_LegacyEdgeNotInheritedByNextRegistrant(t *testing.T) {
	for _, startPass := range []bool{true, false} {
		t.Run(fmt.Sprintf("start-pass=%v", startPass), func(t *testing.T) {
			legacyEdgeAcrossRegistrations(t, startPass)
		})
	}
}

// legacyEdgeAcrossRegistrations runs one order of
// TestEdges_LegacyEdgeNotInheritedByNextRegistrant.
func legacyEdgeAcrossRegistrations(t *testing.T, startPass bool) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "podium.db")
	st, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	base := lifecycleEndpoint(t, st)
	registerGitLayer(t, base, "alice", "notes")
	dir := t.TempDir()
	writeRouterAndTarget(t, dir, "1.0.0", delegatingRouter)
	if _, err := ingestClaimed(t, st, "notes", dir, nil); err != nil {
		t.Fatal(err)
	}
	// What an edge an earlier release stored looks like after the additive
	// column: layer ''.
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`UPDATE dependencies SET layer = ''`); err != nil {
		t.Fatal(err)
	}
	// The upgraded registry's start, or a replica of the earlier release that
	// wrote the edge after it.
	if startPass {
		if _, err := st.TombstoneUnservedRows(ctx, store.UnservedDependencyRows, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if code, body := lifecycleCall(t, http.MethodDelete, base+"/v1/layers?id=notes", "alice", false, nil); code != http.StatusOK {
		t.Fatalf("unregister: %d %s", code, body)
	}
	if _, err := st.PurgeExpiredLayerDeletions(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	registerGitLayer(t, base, "bob", "notes")
	dir2 := t.TempDir()
	writeRouterAndTarget(t, dir2, "1.0.0", plainRouter)
	if _, err := ingestClaimed(t, st, "notes", dir2, nil); err != nil {
		t.Fatal(err)
	}
	// The next sweep finds no edge without a layer to give bob's layer.
	if _, err := st.TombstoneUnservedRows(ctx, store.UnservedDependencyRows, time.Now()); err != nil {
		t.Fatal(err)
	}
	if edges := bobsDependents(t, st); len(edges) != 0 {
		t.Errorf("bob is served the earlier registration's edge: %v", edges)
	}
}

// TestEdges_RemovedArtifactEdgeNotInheritedByOtherLayer is the reviewer's
// second case: alice removes the router and the target from her source, and
// bob's layer then publishes the same IDs with a router that delegates to
// nothing. The removal tombstones alice's edge, so bob is served no edge.
//
// Spec: §7.3.1 (Removed artifacts), §8.4
func TestEdges_RemovedArtifactEdgeNotInheritedByOtherLayer(t *testing.T) {
	for name, st := range lifecycleStores(t) {
		t.Run(name, func(t *testing.T) {
			base := lifecycleEndpoint(t, st)
			registerGitLayer(t, base, "alice", "notes")
			registerGitLayer(t, base, "bob", "bobs")
			dir := t.TempDir()
			writeRouterAndTarget(t, dir, "1.0.0", delegatingRouter)
			if _, err := ingestClaimed(t, st, "notes", dir, nil); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(filepath.Join(dir, "plans")); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(filepath.Join(dir, "finance")); err != nil {
				t.Fatal(err)
			}
			writeSkills(t, dir, "misc/keep")
			res, err := ingestClaimed(t, st, "notes", dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			dir2 := t.TempDir()
			writeRouterAndTarget(t, dir2, "2.0.0", plainRouter)
			res2, err := ingestClaimed(t, st, "bobs", dir2, nil)
			if err != nil {
				t.Fatal(err)
			}
			got := fmt.Sprintf("removed=%v accepted=%d dependents=%v", res.Removed, res2.Accepted, bobsDependents(t, st))
			if want := "removed=[finance/target plans/router] accepted=2 dependents=[]"; got != want {
				t.Errorf("after alice's removal and bob's publish:\n got %s\nwant %s", got, want)
			}
		})
	}
}

// TestEdges_DependentsOfReadsTheEdgeLayer pins the read rule on its own: an
// edge that names a layer that does not serve its from artifact to the
// caller is not returned, although another layer serves the same ID.
//
// Spec: §8.4, §4.7.3
func TestEdges_DependentsOfReadsTheEdgeLayer(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	base := lifecycleEndpoint(t, st)
	registerGitLayer(t, base, "alice", "notes")
	registerGitLayer(t, base, "bob", "bobs")
	dir := t.TempDir()
	writeRouterAndTarget(t, dir, "2.0.0", plainRouter)
	if _, err := ingestClaimed(t, st, "bobs", dir, nil); err != nil {
		t.Fatal(err)
	}
	for _, layerID := range []string{"notes", "bobs"} {
		if err := st.PutDependency(ctx, "t", store.DependencyEdge{From: "plans/router", To: "finance/target", Kind: "delegates_to", Layer: layerID}, ""); err != nil {
			t.Fatal(err)
		}
	}
	if got := fmt.Sprint(bobsDependents(t, st)); got != "[{plans/router finance/target delegates_to}]" {
		t.Errorf("bob's dependents = %s, want the bobs edge alone", got)
	}
}
