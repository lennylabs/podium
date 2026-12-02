package serverboot

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

const legacyDirectory = `{"users":[{"ID":"u-1","UserName":"alice@acme.com","Active":true},{"ID":"u-2","UserName":"bob@acme.com","Active":true}],
"groups":[{"ID":"g-1","DisplayName":"finance","MemberIDs":["u-1","u-2"]}]}`

func writeLegacy(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "scim.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func openTestSQLite(t *testing.T) *store.SQLite {
	t.Helper()
	st, err := store.OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// Spec: §6.3.1, §13.4, §13.12 — a single-tenant start imports a directory
// file of an earlier release into the sole tenant, records the data
// migration under the digest of the file's content, and sets the file aside
// as <path>.imported.<time>.
func TestMigrateLegacySCIMFile_SingleTenantImports(t *testing.T) {
	buf := captureLog(t)
	ctx := t.Context()
	st := openTestSQLite(t)
	path := writeLegacy(t, legacyDirectory)
	if err := migrateLegacySCIMFile(ctx, st, path, false, "sole"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	members, _ := st.SCIMGroupMembers(ctx, "sole", "finance")
	sum := sha256.Sum256([]byte(legacyDirectory))
	done, _ := st.DataMigrationApplied(ctx, dataMigrationSCIMFilePrefix+hex.EncodeToString(sum[:]))
	_, statErr := os.Stat(path)
	if !slices.Equal(members, []string{"alice@acme.com", "bob@acme.com"}) || !done || !errors.Is(statErr, os.ErrNotExist) || len(setAside(t, path, "imported")) != 1 {
		t.Fatalf("after import: members %v, marker %t, file %v", members, done, statErr)
	}
	if !strings.Contains(buf.String(), "created 2 users and 1 groups") {
		t.Fatalf("log does not count the import:\n%s", buf)
	}
}

// Spec: §6.3.1, §13.12 — a multi-tenant start sets the file aside as
// <path>.unimported.<time>, imports nothing, and logs a warning naming both
// paths and the import command.
func TestMigrateLegacySCIMFile_MultiTenantMovesAside(t *testing.T) {
	buf := captureLog(t)
	ctx := t.Context()
	st := openTestSQLite(t)
	path := writeLegacy(t, legacyDirectory)
	if err := migrateLegacySCIMFile(ctx, st, path, true, "default-tenant"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	users, _ := st.ListSCIMUsers(ctx, "default-tenant")
	out := buf.String()
	if len(users) != 0 || len(setAside(t, path, "unimported")) != 1 || !strings.Contains(out, path+".unimported.") || !strings.Contains(out, "podium admin scim import --org") {
		t.Fatalf("multi-tenant: users %v, log %q", users, out)
	}
}

// Spec: §6.3.1 — when the name for the start time is taken, the set-aside
// file takes the next counter.
func TestSetAsideFile_CountsPastTakenNames(t *testing.T) {
	path := writeLegacy(t, "a")
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	base := path + ".imported.20261130T120000Z"
	for _, taken := range []string{base, base + "-2"} {
		if err := os.WriteFile(taken, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := setAsideFile(path, "imported", now)
	if err != nil || got != base+"-3" {
		t.Fatalf("setAsideFile = %q, %v; want %s-3", got, err, base)
	}
}

// Spec: §6.3.1, §13.12 — a file the start cannot read, parse, or rename
// refuses the start with config.scim_store_unavailable and stays in place;
// an unset variable or a missing file is nothing to do.
func TestMigrateLegacySCIMFile_Refusals(t *testing.T) {
	ctx := t.Context()
	st := openTestSQLite(t)
	if err := migrateLegacySCIMFile(ctx, st, "", false, "sole"); err != nil {
		t.Fatalf("unset: %v", err)
	}
	if err := migrateLegacySCIMFile(ctx, st, filepath.Join(t.TempDir(), "none.json"), true, "sole"); err != nil {
		t.Fatalf("missing file: %v", err)
	}
	bad := writeLegacy(t, "{not json")
	dirPath := t.TempDir()
	locked := writeLegacy(t, legacyDirectory)
	if err := os.Chmod(filepath.Dir(locked), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(locked), 0o700) })
	for name, c := range map[string]struct {
		path  string
		multi bool
	}{
		"unparseable":       {bad, false},
		"directory":         {dirPath, false},
		"unrenamable":       {locked, false},
		"unrenamable multi": {locked, true},
	} {
		err := migrateLegacySCIMFile(ctx, st, c.path, c.multi, "sole")
		if err == nil || !strings.HasPrefix(err.Error(), "config.scim_store_unavailable:") || !strings.Contains(err.Error(), c.path) {
			t.Errorf("%s: err = %v, want config.scim_store_unavailable naming the path", name, err)
		}
		if _, statErr := os.Stat(c.path); statErr != nil {
			t.Errorf("%s: file moved or removed: %v", name, statErr)
		}
	}
}

// Spec: §6.3.1, §13.12 — RunSCIMImport opens the metadata store the
// registry's configuration names and imports into the tenant --org names.
func TestRunSCIMImport_UsesTheConfiguredStore(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	db := filepath.Join(dir, "podium.db")
	t.Setenv("HOME", dir)
	t.Setenv("PODIUM_REGISTRY_STORE", "sqlite")
	t.Setenv("PODIUM_SQLITE_PATH", db)
	t.Setenv("PODIUM_CONFIG_FILE", "")
	st, err := store.OpenSQLite(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTenant(ctx, store.Tenant{ID: orgIDForName("acme"), Name: "acme"}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	var out bytes.Buffer
	if err := RunSCIMImport(ctx, []string{"--org", "acme", writeLegacy(t, legacyDirectory)}, &out); err != nil {
		t.Fatalf("RunSCIMImport: %v", err)
	}
	st, err = store.OpenSQLite(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if members, _ := st.SCIMGroupMembers(ctx, orgIDForName("acme"), "finance"); len(members) != 2 {
		t.Fatalf("finance after the import = %v; output %q", members, out.String())
	}
}

// Spec: §6.3.1, §13.12 — podium admin scim import resolves --org as request
// routing does and imports the file into that tenant; an org that names no
// active tenant is refused, and usage errors exit 2.
func TestImportSCIMFile(t *testing.T) {
	ctx := t.Context()
	st := openTestSQLite(t)
	globex := orgIDForName("globex")
	if err := st.CreateTenant(ctx, store.Tenant{ID: globex, Name: "globex"}); err != nil {
		t.Fatal(err)
	}
	path := writeLegacy(t, legacyDirectory)
	var out bytes.Buffer
	if err := importSCIMFile(ctx, st, "globex", path, false, &out); err != nil {
		t.Fatalf("import: %v", err)
	}
	members, _ := st.SCIMGroupMembers(ctx, globex, "finance")
	if len(members) != 2 || !strings.Contains(out.String(), "into tenant globex") || !strings.Contains(out.String(), "created 2 users and 1 groups") {
		t.Fatalf("members %v, output %q", members, out.String())
	}
	out.Reset()
	if err := importSCIMFile(ctx, st, "globex", path, true, &out); err != nil || !strings.Contains(out.String(), "merged 2 users and 1 groups") {
		t.Fatalf("second import with merge: %v %q", err, out.String())
	}
	if err := importSCIMFile(ctx, st, "initech", path, false, &out); err == nil || !strings.Contains(err.Error(), `"initech"`) {
		t.Fatalf("unknown org: %v", err)
	}
	if err := importSCIMFile(ctx, st, "globex", writeLegacy(t, "{"), false, &out); err == nil {
		t.Fatal("unparseable file imported")
	}
	var stderr bytes.Buffer
	for args, want := range map[string]int{"": 2, "--org globex": 2, "--org": 2, "--bogus x": 2, "-h": 0} {
		stderr.Reset()
		if got := SCIMImportExitCode(&stderr, RunSCIMImport(ctx, strings.Fields(args), &out)); got != want || !strings.Contains(stderr.String(), "usage: podium admin scim import") {
			t.Errorf("args %q: exit %d, want %d; stderr %q", args, got, want, stderr.String())
		}
	}
	if SCIMImportExitCode(&stderr, nil) != 0 || SCIMImportExitCode(&stderr, errors.New("x")) != 1 || SCIMImportExitCode(&stderr, flag.ErrHelp) != 0 {
		t.Error("exit codes")
	}
}
