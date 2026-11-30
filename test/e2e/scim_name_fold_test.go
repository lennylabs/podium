package e2e

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness/cmdharness"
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
// one key, the start fails with config.scim_name_fold_collision naming the
// tenant and each user, and changes no key. Before the fix the registry
// started with the two users.
//
// Matrix: §6.10 (config.scim_name_fold_collision)
func TestSCIMNameFold_CollisionRefusesStart(t *testing.T) {
	t.Parallel()
	db := filepath.Join(t.TempDir(), "data", "podium.db")
	if err := os.MkdirAll(filepath.Dir(db), 0o700); err != nil {
		t.Fatal(err)
	}
	seedStaleKeys(t, db,
		store.SCIMUser{ID: "u-1", UserName: "Bob@acme.com", UserNameKey: "stale-1", Active: true},
		store.SCIMUser{ID: "u-2", UserName: "bob@acme.com", UserNameKey: "stale-2", Active: true})
	out := expectStartRefused(t, "config.scim_name_fold_collision", "PODIUM_SQLITE_PATH="+db, "PODIUM_SIGN=none")
	for _, want := range []string{core.OrgIDForName("default"), `u-1 ("Bob@acme.com")`, `u-2 ("bob@acme.com")`} {
		if !strings.Contains(out, want) {
			t.Errorf("refusal does not name %s:\n%s", want, out)
		}
	}
	st, err := store.OpenSQLite(db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if u, err := st.GetSCIMUser(context.Background(), core.OrgIDForName("default"), "u-1"); err != nil || u.UserNameKey != "stale-1" {
		t.Fatalf("u-1 after the refused start = %+v, %v; want its key unchanged", u, err)
	}
}

// expectStartRefused starts a standalone registry on a free port and returns
// its output after checking that it exits non-zero naming wantCode.
func expectStartRefused(t *testing.T, wantCode string, extraEnv ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	reg := writeRegistry(t, map[string]string{"seed/ARTIFACT.md": agentArtifact("seed")})
	cmd := exec.CommandContext(ctx, cmdharness.Bin(t, "podium"), "serve", "--standalone", "--layer-path", reg, "--bind", "127.0.0.1:0")
	cmd.Env = mergeEnv(append([]string{"HOME=" + t.TempDir()}, extraEnv...)...)
	cmd.Stdin = bytes.NewReader(nil)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err == nil {
		t.Fatalf("the start exited 0, want a refusal with %s\n%s", wantCode, out.String())
	}
	if !strings.Contains(out.String(), wantCode) {
		t.Errorf("output missing %q:\n%s", wantCode, out.String())
	}
	return out.String()
}
