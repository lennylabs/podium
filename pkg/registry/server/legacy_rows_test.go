package server_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// TestRegistration_HidesRowsAnEarlierReleaseLeft re-registers the ID of an
// unregistered layer whose version an earlier release left live, as its
// racing cycle did: a public caller is served nothing while the layer is
// unregistered, and after an admin registers the ID for bob, bob is served
// none of the earlier registration's versions.
//
// Spec: §8.4
func TestRegistration_HidesRowsAnEarlierReleaseLeft(t *testing.T) {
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
	writeSkills(t, dir, "private/plans/acquire")
	if _, err := ingestClaimed(t, st, "notes", dir, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteLayerConfig(ctx, "t", "notes"); err != nil {
		t.Fatal(err)
	}
	// The state an earlier release's racing cycle left: the row live again
	// after the unregister.
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`UPDATE manifests SET deleted_at = NULL WHERE layer = 'notes'`); err != nil {
		t.Fatal(err)
	}
	load := func(id layer.Identity) bool {
		reg, err := core.New(st, "t", nil).WithLayerRows(ctx, "t")
		if err != nil {
			t.Fatal(err)
		}
		_, err = reg.LoadArtifact(ctx, id, "private/plans/acquire", core.LoadArtifactOptions{})
		return err == nil
	}
	public := load(layer.Identity{IsPublic: true})
	if code, body := lifecycleCall(t, http.MethodPost, base+"/v1/layers", "root", true, map[string]any{
		"id": "notes", "source_type": "git", "repo": "https://example.invalid/team/notes.git", "ref": "main", "users": []string{"bob"},
	}); code != http.StatusCreated {
		t.Fatalf("admin re-register: %d %s", code, body)
	}
	bob := load(layer.Identity{Sub: "bob", IsAuthenticated: true})
	if got := fmt.Sprintf("public-while-unregistered=%v bob-after-registration=%v", public, bob); got != "public-while-unregistered=false bob-after-registration=false" {
		t.Errorf("a version an earlier release left live: %s", got)
	}
}
