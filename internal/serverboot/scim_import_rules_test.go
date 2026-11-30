package serverboot

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/store"
)

// setAside lists the files a start set aside for path, by kind, with their
// contents, in name order.
func setAside(t *testing.T, path, kind string) []string {
	t.Helper()
	names, err := filepath.Glob(path + "." + kind + ".*")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(names)
	stamp := regexp.MustCompile(`\.` + kind + `\.\d{8}T\d{6}Z(-\d+)?$`)
	var bodies []string
	for _, n := range names {
		if !stamp.MatchString(n) {
			t.Errorf("set-aside name %s does not carry the start time", n)
		}
		b, err := os.ReadFile(n)
		if err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, string(b))
	}
	return bodies
}

// Spec: §6.3.1 — inside one file, users whose userName values fold to one key
// are one user: the import keeps the active one, then the later-modified
// one, then the smaller id, points every member at the kept user, and logs
// the merge naming both ids. Records with an empty or control-character name,
// and members that name no importable user, are not imported and are named.
// Before the fix the first record won, so the inactive Alice was kept and the
// active one was dropped with its membership.
func TestMigrateLegacySCIMFile_FoldsDuplicatesInsideTheFile(t *testing.T) {
	buf := captureLog(t)
	ctx := t.Context()
	st := openTestSQLite(t)
	path := writeLegacy(t, `{"users":[
{"ID":"u-1","UserName":"Alice@acme.com","Active":false,"UpdatedAt":"2026-03-01T00:00:00Z"},
{"ID":"u-2","UserName":"alice@acme.com","Active":true,"UpdatedAt":"2026-01-01T00:00:00Z"},
{"ID":"u-3","UserName":"bob@acme.com","Active":true,"UpdatedAt":"2026-01-01T00:00:00Z"},
{"ID":"u-4","UserName":"BOB@acme.com","Active":true,"UpdatedAt":"2026-02-01T00:00:00Z"},
{"ID":"u-5","UserName":"","Active":true},
{"ID":"u-6","UserName":"eve\u0000@acme.com","Active":true}],
"groups":[{"ID":"g-1","DisplayName":"finance","MemberIDs":["u-1","u-3","u-5","u-9"]},{"ID":"g-2","DisplayName":"","MemberIDs":["u-2"]}]}`)
	if err := migrateLegacySCIMFile(ctx, st, path, false, "sole"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	users, _ := st.ListSCIMUsers(ctx, "sole")
	var ids []string
	for _, u := range users {
		ids = append(ids, u.ID)
	}
	sort.Strings(ids)
	g, _ := st.GetSCIMGroup(ctx, "sole", "g-1")
	members := slices.Clone(g.MemberIDs)
	sort.Strings(members)
	out := buf.String()
	if !slices.Equal(ids, []string{"u-2", "u-4"}) || !slices.Equal(members, []string{"u-2", "u-4"}) {
		t.Fatalf("users %v, finance members %v; want the active Alice u-2 and the later Bob u-4\n%s", ids, members, out)
	}
	for _, want := range []string{"u-1", "u-2", "u-3", "u-4", "u-5", "u-6", "u-9", "g-2"} {
		if !strings.Contains(out, want) {
			t.Errorf("log does not name %s:\n%s", want, out)
		}
	}
}

// Spec: §6.3.1 — the start import applies the merge rule against the tenant's
// directory: a file user whose userName folds to a stored user's key is the
// stored user, and a file group whose displayName names a stored group adds
// its members to it. Before the fix both file records were skipped, so the
// stored finance group never gained carol.
func TestMigrateLegacySCIMFile_MergesWithTheStoredDirectory(t *testing.T) {
	captureLog(t)
	ctx := t.Context()
	st := openTestSQLite(t)
	dir := scim.NewDirectory(st)
	bob, err := dir.CreateUser(ctx, "sole", scim.User{UserName: "bob@acme.com", Active: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dir.CreateGroup(ctx, "sole", scim.Group{DisplayName: "finance", MemberIDs: []string{bob.ID}}); err != nil {
		t.Fatal(err)
	}
	path := writeLegacy(t, `{"users":[{"ID":"u-1","UserName":"BOB@acme.com","Active":true},{"ID":"u-2","UserName":"carol@acme.com","Active":true}],
"groups":[{"ID":"g-1","DisplayName":"finance","MemberIDs":["u-1","u-2"]}]}`)
	if err := migrateLegacySCIMFile(ctx, st, path, false, "sole"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	members, _ := st.SCIMGroupMembers(ctx, "sole", "finance")
	sort.Strings(members)
	if _, err := st.GetSCIMUser(ctx, "sole", "u-1"); !errors.Is(err, store.ErrNotFound) || !slices.Equal(members, []string{"bob@acme.com", "carol@acme.com"}) {
		t.Fatalf("u-1 lookup %v, finance members %v; want u-1 mapped onto the stored bob and carol added", err, members)
	}
}

// Spec: §6.3.1, §13.12 — every replica's file is imported or set aside. A
// start whose file has the digest of a file an earlier start imported sets
// it aside as imported and says so; a start whose file differs imports it
// under the merge rule. Before the fix the marker covered any file, so the
// second replica's identical file stayed in place and a different file was
// never imported.
func TestMigrateLegacySCIMFile_EachReplicaFileIsImportedOrSetAside(t *testing.T) {
	buf := captureLog(t)
	ctx := t.Context()
	st := openTestSQLite(t)
	first := writeLegacy(t, legacyDirectory)
	if err := migrateLegacySCIMFile(ctx, st, first, false, "sole"); err != nil {
		t.Fatalf("first replica: %v", err)
	}
	same := writeLegacy(t, legacyDirectory)
	if err := migrateLegacySCIMFile(ctx, st, same, false, "sole"); err != nil {
		t.Fatalf("second replica, same file: %v", err)
	}
	if _, err := os.Stat(same); !errors.Is(err, os.ErrNotExist) || len(setAside(t, same, "imported")) != 1 || !strings.Contains(buf.String(), "same content") {
		t.Fatalf("an identical file was not set aside with an accurate log: %v\n%s", err, buf)
	}
	other := writeLegacy(t, `{"users":[{"ID":"u-7","UserName":"carol@acme.com","Active":true}],"groups":[{"ID":"g-1","DisplayName":"finance","MemberIDs":["u-7"]}]}`)
	if err := migrateLegacySCIMFile(ctx, st, other, false, "sole"); err != nil {
		t.Fatalf("third replica, different file: %v", err)
	}
	members, _ := st.SCIMGroupMembers(ctx, "sole", "finance")
	sort.Strings(members)
	if !slices.Equal(members, []string{"alice@acme.com", "bob@acme.com", "carol@acme.com"}) || len(setAside(t, other, "imported")) != 1 {
		t.Fatalf("a different file was not imported under the merge rule: finance %v", members)
	}
}

// Spec: §6.3.1 — a start never replaces a file an earlier start set aside:
// the name carries the start time and, when that name is taken, a counter.
// Before the fix the second start renamed its file over <path>.unimported
// and the first file was lost.
func TestMigrateLegacySCIMFile_SetAsideNeverReplacesAnEarlierFile(t *testing.T) {
	captureLog(t)
	ctx := t.Context()
	st := openTestSQLite(t)
	path := writeLegacy(t, `{"users":[{"ID":"u-1","UserName":"alice@acme.com","Active":true}]}`)
	second := `{"users":[{"ID":"u-2","UserName":"bob@acme.com","Active":true}]}`
	if err := migrateLegacySCIMFile(ctx, st, path, true, "default-tenant"); err != nil {
		t.Fatalf("first start: %v", err)
	}
	if err := os.WriteFile(path, []byte(second), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := migrateLegacySCIMFile(ctx, st, path, true, "default-tenant"); err != nil {
		t.Fatalf("second start: %v", err)
	}
	bodies := setAside(t, path, "unimported")
	if len(bodies) != 2 || !slices.Contains(bodies, second) {
		t.Fatalf("set-aside files %q; want both starts' files kept", bodies)
	}
}

// Spec: §6.3.1, §13.12 — a multi-tenant start also refuses a path that holds
// something other than a regular file, or a file it cannot parse, and leaves
// it in place. Before the fix a multi-tenant start renamed whatever the path
// held without reading it.
func TestMigrateLegacySCIMFile_MultiTenantChecksTheFile(t *testing.T) {
	ctx := t.Context()
	st := openTestSQLite(t)
	for name, path := range map[string]string{"directory": t.TempDir(), "unparseable": writeLegacy(t, "{not json")} {
		err := migrateLegacySCIMFile(ctx, st, path, true, "default-tenant")
		if err == nil || !strings.HasPrefix(err.Error(), "config.scim_store_unavailable:") {
			t.Errorf("%s: err = %v, want config.scim_store_unavailable", name, err)
		}
		if _, statErr := os.Stat(path); statErr != nil {
			t.Errorf("%s: moved: %v", name, statErr)
		}
	}
}

// groupWriteFails is a store whose group writes fail after the import began
// writing, as when another writer stores a conflicting group meanwhile.
type groupWriteFails struct {
	store.Store
}

func (groupWriteFails) CreateSCIMGroup(context.Context, store.SCIMGroup) (store.SCIMGroup, error) {
	return store.SCIMGroup{}, store.ErrSCIMConflict
}

// Spec: §6.3.1 — an import that fails after it began writing removes the
// records it created and restores the members of each group it extended.
// Before the fix the users it created stayed in the directory.
func TestMigrateLegacySCIMFile_FailedImportRollsBack(t *testing.T) {
	captureLog(t)
	ctx := t.Context()
	st := openTestSQLite(t)
	dir := scim.NewDirectory(st)
	bob, err := dir.CreateUser(ctx, "sole", scim.User{UserName: "bob@acme.com", Active: true})
	if err != nil {
		t.Fatal(err)
	}
	eng, err := dir.CreateGroup(ctx, "sole", scim.Group{DisplayName: "eng", MemberIDs: []string{bob.ID}})
	if err != nil {
		t.Fatal(err)
	}
	path := writeLegacy(t, `{"users":[{"ID":"u-1","UserName":"alice@acme.com","Active":true}],
"groups":[{"ID":"g-1","DisplayName":"eng","MemberIDs":["u-1"]},{"ID":"g-2","DisplayName":"finance","MemberIDs":["u-1"]}]}`)
	if err := migrateLegacySCIMFile(ctx, groupWriteFails{st}, path, false, "sole"); err == nil {
		t.Fatal("an import whose group write failed succeeded")
	}
	users, _ := st.ListSCIMUsers(ctx, "sole")
	g, _ := st.GetSCIMGroup(ctx, "sole", eng.ID)
	if len(users) != 1 || !slices.Equal(g.MemberIDs, []string{bob.ID}) {
		t.Fatalf("after the failed import: users %d, eng members %v; want only bob and eng restored", len(users), g.MemberIDs)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("file moved after a failed import: %v", err)
	}
}

// Spec: §6.3.1, §13.12 — without --merge, podium admin scim import writes
// nothing when a file record's id, folded userName, or displayName is already
// held, prints every conflict, and fails; with --merge it maps such records
// onto the stored ones and prints every mapping. Before the fix the command
// skipped the conflicting records and reported success, and --merge was a
// usage error.
func TestRunSCIMImport_ConflictsAndMerge(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	db := filepath.Join(dir, "podium.db")
	t.Setenv("HOME", dir)
	t.Setenv("PODIUM_REGISTRY_STORE", "sqlite")
	t.Setenv("PODIUM_SQLITE_PATH", db)
	t.Setenv("PODIUM_CONFIG_FILE", "")
	acme := orgIDForName("acme")
	st, err := store.OpenSQLite(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTenant(ctx, store.Tenant{ID: acme, Name: "acme"}); err != nil {
		t.Fatal(err)
	}
	d := scim.NewDirectory(st)
	bob, err := d.CreateUser(ctx, acme, scim.User{UserName: "bob@acme.com", Active: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.CreateGroup(ctx, acme, scim.Group{DisplayName: "finance", MemberIDs: []string{bob.ID}}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	file := writeLegacy(t, `{"users":[{"ID":"u-1","UserName":"Bob@acme.com","Active":true},{"ID":"u-2","UserName":"carol@acme.com","Active":true}],
"groups":[{"ID":"g-1","DisplayName":"finance","MemberIDs":["u-1","u-2"]}]}`)
	members := func() []string {
		st, err := store.OpenSQLite(db)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.Close() }()
		m, _ := st.SCIMGroupMembers(ctx, acme, "finance")
		sort.Strings(m)
		return m
	}

	var out, stderr bytes.Buffer
	code := SCIMImportExitCode(&stderr, RunSCIMImport(ctx, []string{"--org", "acme", file}, &out))
	if code != 1 || !strings.Contains(stderr.String(), "u-1") || !strings.Contains(stderr.String(), "finance") || !slices.Equal(members(), []string{"bob@acme.com"}) {
		t.Fatalf("without --merge: exit %d, stderr %q, finance %v; want exit 1 naming both conflicts and nothing written", code, stderr.String(), members())
	}
	out.Reset()
	stderr.Reset()
	code = SCIMImportExitCode(&stderr, RunSCIMImport(ctx, []string{"--org", "acme", "--merge", file}, &out))
	if code != 0 || !strings.Contains(out.String(), "u-1") || !strings.Contains(out.String(), bob.ID) || !slices.Equal(members(), []string{"bob@acme.com", "carol@acme.com"}) {
		t.Fatalf("with --merge: exit %d, stdout %q, stderr %q, finance %v", code, out.String(), stderr.String(), members())
	}
}
