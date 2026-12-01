package server_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// unservedEdgePass runs what a start and a sweep run over tenant t's edges:
// the rebuild of the edges an earlier release stored with no layer, then the
// unserved-row rules.
func unservedEdgePass(ctx context.Context, st store.Store) error {
	found, err := st.HasLegacyEdges(ctx, "t")
	if err != nil {
		return err
	}
	if found {
		recs, err := st.ListManifestsIncludingDeleted(ctx, "t")
		if err != nil {
			return err
		}
		if _, err := st.RebuildLegacyEdges(ctx, "t", ingest.StoredVersionEdges(recs)); err != nil {
			return err
		}
	}
	_, err = st.TombstoneUnservedRows(ctx, store.UnservedDependencyRows, time.Now())
	return err
}

// openEdgeSQLite opens a SQLite store with tenant t and a raw handle on its
// file, which writes the edges 0.7.0 left.
func openEdgeSQLite(t *testing.T) (*store.SQLite, *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "podium.db")
	st, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.CreateTenant(context.Background(), store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return st, db
}

// TestEdges_LegacyEdgeRebuiltFromItsVersion is the reviewer's
// misattribution case and its mirror. Alice's router recorded an edge under
// 0.7.0, which named no layer, and alice then removed the router; bob's layer
// publishes the router ID with no delegation. The pass does not give the edge
// to bob's layer: it rebuilds the edges of the stored versions, so alice's
// removed router records its edge under notes, soft-deleted with the
// removal, and bob's router records none. The mirror: unregistering and then
// restoring alice's layer serves no edge, because her router stays removed.
//
// Spec: §8.4
func TestEdges_LegacyEdgeRebuiltFromItsVersion(t *testing.T) {
	ctx := context.Background()
	st, db := openEdgeSQLite(t)
	base := lifecycleEndpoint(t, st)
	registerGitLayer(t, base, "alice", "notes")
	registerGitLayer(t, base, "bob", "bobs")
	dir := t.TempDir()
	writeRouterAndTarget(t, dir, "1.0.0", delegatingRouter)
	if _, err := ingestClaimed(t, st, "notes", dir, nil); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"plans", "finance"} {
		if err := os.RemoveAll(filepath.Join(dir, p)); err != nil {
			t.Fatal(err)
		}
	}
	writeSkills(t, dir, "misc/keep")
	if _, err := ingestClaimed(t, st, "notes", dir, nil); err != nil {
		t.Fatal(err)
	}
	// The state 0.7.0 left: its removal did not touch the edge, which names
	// no layer.
	if _, err := db.Exec(`UPDATE dependencies SET layer = '', deleted_at = NULL`); err != nil {
		t.Fatal(err)
	}
	dir2 := t.TempDir()
	writeRouterAndTarget(t, dir2, "2.0.0", plainRouter)
	if _, err := ingestClaimed(t, st, "bobs", dir2, nil); err != nil {
		t.Fatal(err)
	}
	if err := unservedEdgePass(ctx, st); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := db.QueryRow(`SELECT layer || ':' || (deleted_at IS NOT NULL) FROM dependencies`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	got := []string{fmt.Sprintf("edge=%s bob=%v", stored, bobsDependents(t, st))}
	if code, body := lifecycleCall(t, http.MethodDelete, base+"/v1/layers?id=notes", "alice", false, nil); code != http.StatusOK {
		t.Fatalf("unregister: %d %s", code, body)
	}
	if err := unservedEdgePass(ctx, st); err != nil {
		t.Fatal(err)
	}
	got = append(got, fmt.Sprintf("unregister bob=%v", bobsDependents(t, st)))
	if err := st.RestoreLayerConfig(ctx, "t", "notes"); err != nil {
		t.Fatal(err)
	}
	if err := unservedEdgePass(ctx, st); err != nil {
		t.Fatal(err)
	}
	got = append(got, fmt.Sprintf("restore bob=%v", bobsDependents(t, st)))
	want := "edge=notes:1 bob=[]\nunregister bob=[]\nrestore bob=[]"
	if s := strings.Join(got, "\n"); s != want {
		t.Errorf("legacy edge after the rebuild:\n%s\nwant:\n%s", s, want)
	}
}

// TestEdges_LegacyEdgeOfAServedVersionRebuilt pins that the rebuild records
// again, under its layer, the edge 0.7.0 stored for a version that is still
// served: the read hides the no-layer edge until the pass, and the pass
// loses no edge of a live artifact.
//
// Spec: §8.4
func TestEdges_LegacyEdgeOfAServedVersionRebuilt(t *testing.T) {
	ctx := context.Background()
	st, db := openEdgeSQLite(t)
	base := lifecycleEndpoint(t, st)
	registerGitLayer(t, base, "bob", "bobs")
	dir := t.TempDir()
	writeRouterAndTarget(t, dir, "1.0.0", delegatingRouter)
	if _, err := ingestClaimed(t, st, "bobs", dir, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE dependencies SET layer = ''`); err != nil {
		t.Fatal(err)
	}
	before := fmt.Sprint(bobsDependents(t, st))
	if err := unservedEdgePass(ctx, st); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := db.QueryRow(`SELECT group_concat(layer || ':' || (deleted_at IS NOT NULL)) FROM dependencies`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%s -> %v edges=%s", before, bobsDependents(t, st), stored); got != "[] -> [{plans/router finance/target delegates_to}] edges=bobs:0" {
		t.Errorf("a 0.7.0 edge of a served version: %s", got)
	}
}
