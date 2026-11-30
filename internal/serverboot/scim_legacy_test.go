package serverboot

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
// file of an earlier release into the sole tenant once, records the data
// migration, and renames the file to <path>.imported. A later start whose
// marker is set leaves a file it finds in place and imports nothing.
func TestMigrateLegacySCIMFile_SingleTenantImportsOnce(t *testing.T) {
	buf := captureLog(t)
	ctx := t.Context()
	st := openTestSQLite(t)
	path := writeLegacy(t, legacyDirectory)
	if err := migrateLegacySCIMFile(ctx, st, path, false, "sole"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	members, _ := st.SCIMGroupMembers(ctx, "sole", "finance")
	done, _ := st.DataMigrationApplied(ctx, DataMigrationSCIMDirectoryFile)
	_, statErr := os.Stat(path)
	_, importedErr := os.Stat(path + ".imported")
	if !slices.Equal(members, []string{"alice@acme.com", "bob@acme.com"}) || !done || !errors.Is(statErr, os.ErrNotExist) || importedErr != nil {
		t.Fatalf("after import: members %v, marker %t, file %v, renamed %v", members, done, statErr, importedErr)
	}
	// A second file at the path after the marker is set is left alone.
	if err := os.WriteFile(path, []byte(`{"users":[{"ID":"u-9","UserName":"mallory@acme.com","Active":true}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := migrateLegacySCIMFile(ctx, st, path, false, "sole"); err != nil {
		t.Fatalf("second start: %v", err)
	}
	if _, err := st.GetSCIMUser(ctx, "sole", "u-9"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("second file imported: %v", err)
	}
	if _, err := os.Stat(path); err != nil || !strings.Contains(buf.String(), "imported by an earlier start") {
		t.Fatalf("second file not left in place with a warning: %v\n%s", err, buf)
	}
}

// Spec: §6.3.1, §13.12 — a multi-tenant start renames the file to
// <path>.unimported, imports nothing, and logs a warning naming both paths
// and the import command.
func TestMigrateLegacySCIMFile_MultiTenantMovesAside(t *testing.T) {
	buf := captureLog(t)
	ctx := t.Context()
	st := openTestSQLite(t)
	path := writeLegacy(t, legacyDirectory)
	if err := migrateLegacySCIMFile(ctx, st, path, true, "default-tenant"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	users, _ := st.ListSCIMUsers(ctx, "default-tenant")
	_, asideErr := os.Stat(path + ".unimported")
	out := buf.String()
	if len(users) != 0 || asideErr != nil || !strings.Contains(out, path+".unimported") || !strings.Contains(out, "podium admin scim import --org") {
		t.Fatalf("multi-tenant: users %v, aside %v, log %q", users, asideErr, out)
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
	if err := importSCIMFile(ctx, st, "globex", path, &out); err != nil {
		t.Fatalf("import: %v", err)
	}
	members, _ := st.SCIMGroupMembers(ctx, globex, "finance")
	if len(members) != 2 || !strings.Contains(out.String(), "imported 2 users and 1 groups into tenant globex") {
		t.Fatalf("members %v, output %q", members, out.String())
	}
	out.Reset()
	if err := importSCIMFile(ctx, st, "globex", path, &out); err != nil || !strings.Contains(out.String(), "skipped 2 users and 1 groups") {
		t.Fatalf("second import: %v %q", err, out.String())
	}
	if err := importSCIMFile(ctx, st, "initech", path, &out); err == nil || !strings.Contains(err.Error(), `"initech"`) {
		t.Fatalf("unknown org: %v", err)
	}
	if err := importSCIMFile(ctx, st, "globex", writeLegacy(t, "{"), &out); err == nil {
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
