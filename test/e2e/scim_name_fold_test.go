package e2e

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// seedStaleKeys stores users in the default org's SCIM directory of the
// SQLite database at db with the userName keys given, as a binary whose
// Unicode tables folded those names differently would have stored them.
func seedStaleKeys(t *testing.T, db string, users ...store.SCIMUser) {
	t.Helper()
	st, err := store.OpenSQLite(db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	for _, u := range users {
		u.TenantID = core.OrgIDForName("default")
		if _, err := st.CreateSCIMUser(context.Background(), u); err != nil {
			t.Fatalf("seed %s: %v", u.ID, err)
		}
	}
}

// Spec: §6.3.1 — a start whose Unicode version differs from the one the store
// recorded for the folded userName keys recomputes them, so the uniqueness
// check compares the keys the running binary computes. Before the fix the
// stale key stayed, and a user whose userName folds to a stored one was
// created beside it.
func TestSCIMNameFold_StartRecomputesStaleKeys(t *testing.T) {
	t.Parallel()
	_, pemPath := injKeyPair(t)
	db := filepath.Join(t.TempDir(), "data", "podium.db")
	if err := os.MkdirAll(filepath.Dir(db), 0o700); err != nil {
		t.Fatal(err)
	}
	seedStaleKeys(t, db, store.SCIMUser{ID: "u-1", UserName: "ALICE@acme.com", UserNameKey: "stale-key", Active: true})
	srv, _ := scimvisStartServer(t, t.TempDir(), "engineering", pemPath, "PODIUM_SQLITE_PATH="+db, "PODIUM_SIGN=none")
	st, body := oidcSCIMDo(t, http.MethodPost, srv.BaseURL+"/scim/v2/Users",
		scimvisToken, "application/scim+json", oidcSCIMUserBody("alice@acme.com"))
	if st != http.StatusConflict {
		t.Fatalf("create alice@acme.com beside the stored ALICE@acme.com = %d %s, want 409", st, body)
	}
}

// Spec: §6.3.1, §6.10 — when the recomputed keys give two users of one tenant
// one key, the start holds that tenant and serves: it logs
// config.scim_name_fold_collision naming each user, answers the tenant's SCIM
// writes with 503 and that detail, keeps serving reads, and changes no key.
// podium admin scim users --delete removes one of the users, which releases
// the hold, and the running registry accepts writes again. U+A7CB folds to
// U+0264 under this Unicode version. Before the fix the start was refused.
//
// Matrix: §6.10 (config.scim_name_fold_collision)
func TestSCIMNameFold_CollisionHoldsTheTenant(t *testing.T) {
	t.Parallel()
	_, pemPath := injKeyPair(t)
	dir := t.TempDir()
	db := filepath.Join(dir, "data", "podium.db")
	if err := os.MkdirAll(filepath.Dir(db), 0o700); err != nil {
		t.Fatal(err)
	}
	seedStaleKeys(t, db,
		store.SCIMUser{ID: "u-1", UserName: "\uA7CBx@acme.com", UserNameKey: "stale-1", Active: true},
		store.SCIMUser{ID: "u-2", UserName: "\u0264x@acme.com", UserNameKey: "stale-2", Active: true})
	srv, _ := scimvisStartServer(t, t.TempDir(), "engineering", pemPath, "PODIUM_SQLITE_PATH="+db, "PODIUM_SIGN=none")
	for _, want := range []string{"config.scim_name_fold_collision", core.OrgIDForName("default"), "u-1", "u-2"} {
		if !strings.Contains(srv.log(), want) {
			t.Errorf("start log does not name %s:\n%s", want, srv.log())
		}
	}
	st, body := oidcSCIMDo(t, http.MethodPost, srv.BaseURL+"/scim/v2/Users", scimvisToken, "application/scim+json", oidcSCIMUserBody("carol@acme.com"))
	if st != http.StatusServiceUnavailable || !strings.Contains(string(body), "config.scim_name_fold_collision") {
		t.Fatalf("write to the held tenant = %d %s, want 503 naming config.scim_name_fold_collision", st, body)
	}
	if st, body := oidcSCIMDo(t, http.MethodGet, srv.BaseURL+"/scim/v2/Users/u-1", scimvisToken, "", nil); st != http.StatusOK {
		t.Fatalf("read of the held tenant = %d %s, want 200", st, body)
	}
	res := runPodium(t, dir, []string{"HOME=" + t.TempDir(), "PODIUM_SQLITE_PATH=" + db, "PODIUM_SIGN=none"},
		"admin", "scim", "users", "--org", "default", "--delete", "u-2")
	if res.Exit != 0 || !strings.Contains(res.Stdout, "released") {
		t.Fatalf("delete: exit %d\nstdout: %s\nstderr: %s", res.Exit, res.Stdout, res.Stderr)
	}
	if st, body := oidcSCIMDo(t, http.MethodPost, srv.BaseURL+"/scim/v2/Users", scimvisToken, "application/scim+json", oidcSCIMUserBody("carol@acme.com")); st != http.StatusCreated {
		t.Fatalf("write after the hold was released = %d %s, want 201", st, body)
	}
}
