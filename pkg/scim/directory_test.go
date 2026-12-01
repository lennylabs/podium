package scim_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/store"
)

// failingWrites is a metadata store whose writes fail, as a store that lost
// its database connection does.
type failingWrites struct{ store.SCIMDirectoryStore }

var errDisk = errors.New("disk I/O error at /var/lib/podium/podium.db")

func (failingWrites) CreateSCIMUser(context.Context, store.SCIMUser) (store.SCIMUser, error) {
	return store.SCIMUser{}, errDisk
}
func (failingWrites) UpdateSCIMUser(context.Context, store.SCIMUser) (store.SCIMUser, error) {
	return store.SCIMUser{}, errDisk
}
func (failingWrites) DeleteSCIMUser(context.Context, string, string) error { return errDisk }
func (failingWrites) CreateSCIMGroup(context.Context, store.SCIMGroup) (store.SCIMGroup, error) {
	return store.SCIMGroup{}, errDisk
}
func (failingWrites) UpdateSCIMGroup(context.Context, store.SCIMGroup) (store.SCIMGroup, error) {
	return store.SCIMGroup{}, errDisk
}
func (failingWrites) DeleteSCIMGroup(context.Context, string, string) error { return errDisk }

// Spec: §6.3.1 — a write the metadata store does not commit changes nothing
// and is answered with 500, no SCIM error type, and a detail that does not
// describe the store.
func TestDirectory_UncommittedWriteAnswers500(t *testing.T) {
	t.Parallel()
	mem := store.NewMemory()
	_, ids := patchFixture(t, scim.NewDirectory(mem))
	failing := idServer(t, scim.NewDirectory(failingWrites{mem}))
	users, groups := failing.URL+"/scim/v2/Users", failing.URL+"/scim/v2/Groups"
	before := dirState(t, scim.NewDirectory(mem))
	for _, w := range []struct{ name, method, url, body string }{
		{"create user", http.MethodPost, users, `{"userName":"dave@acme.com"}`},
		{"replace user", http.MethodPut, users + "/" + ids["alice"], `{"userName":"alice2@acme.com"}`},
		{"patch user", http.MethodPatch, users + "/" + ids["alice"], patchOp(`{"op":"replace","path":"active","value":false}`)},
		{"delete user", http.MethodDelete, users + "/" + ids["alice"], ``},
		{"create group", http.MethodPost, groups, `{"displayName":"ops"}`},
		{"replace group", http.MethodPut, groups + "/" + ids["finance"], `{"displayName":"finance"}`},
		{"patch group", http.MethodPatch, groups + "/" + ids["finance"], patchOp(`{"op":"remove","path":"members"}`)},
		{"delete group", http.MethodDelete, groups + "/" + ids["finance"], ``},
	} {
		code, body := rawDo(t, w.method, w.url, []byte(w.body))
		detail, _ := body["detail"].(string)
		if _, typed := body["scimType"]; code != http.StatusInternalServerError || typed || strings.Contains(detail, "podium.db") {
			t.Errorf("%s: %d %v, want 500 with no scimType and no store detail", w.name, code, body)
		}
	}
	if got := dirState(t, scim.NewDirectory(mem)); got != before {
		t.Fatalf("directory changed:\n%s\nwant:\n%s", got, before)
	}
}

// staleWrites answers ErrSCIMStale to the first n updates, as a store does
// while writers on other replicas keep changing the row.
type staleWrites struct {
	store.SCIMDirectoryStore
	n, calls atomic.Int32
}

func (s *staleWrites) UpdateSCIMUser(ctx context.Context, u store.SCIMUser) (store.SCIMUser, error) {
	if s.calls.Add(1) <= s.n.Load() {
		return store.SCIMUser{}, store.ErrSCIMStale
	}
	return s.SCIMDirectoryStore.UpdateSCIMUser(ctx, u)
}

func (s *staleWrites) UpdateSCIMGroup(ctx context.Context, g store.SCIMGroup) (store.SCIMGroup, error) {
	if s.calls.Add(1) <= s.n.Load() {
		return store.SCIMGroup{}, store.ErrSCIMStale
	}
	return s.SCIMDirectoryStore.UpdateSCIMGroup(ctx, g)
}

// Spec: §6.3.1 — a replace or patch whose version another writer changed
// reads the resource again and reapplies the request, up to 8 attempts in
// all, and then answers 503 and changes nothing.
func TestDirectory_ConcurrentChangeRetriesThenBusy(t *testing.T) {
	t.Parallel()
	mem := store.NewMemory()
	_, ids := patchFixture(t, scim.NewDirectory(mem))
	sw := &staleWrites{SCIMDirectoryStore: mem}
	ts := idServer(t, scim.NewDirectory(sw))

	sw.n.Store(7)
	code, body := patchDo(t, ts.URL+"/scim/v2/Users/"+ids["alice"], patchOp(`{"op":"replace","path":"active","value":false}`))
	if code != http.StatusOK || body["active"] != false || sw.calls.Load() != 8 {
		t.Fatalf("PATCH after 7 stale attempts = %d %v after %d calls, want 200 on the 8th", code, body, sw.calls.Load())
	}
	sw.calls.Store(0)
	sw.n.Store(100)
	code, body = patchDo(t, ts.URL+"/scim/v2/Groups/"+ids["finance"], patchOp(`{"op":"remove","path":"members"}`))
	if _, typed := body["scimType"]; code != http.StatusServiceUnavailable || typed || sw.calls.Load() != 8 {
		t.Fatalf("PATCH that is always stale = %d %v after %d calls, want 503 after 8", code, body, sw.calls.Load())
	}
	sw.calls.Store(0)
	code, _ = scimDo(t, http.MethodPut, ts.URL+"/scim/v2/Users/"+ids["bob"], map[string]any{"userName": "bob2@acme.com"})
	if code != http.StatusServiceUnavailable {
		t.Fatalf("PUT that is always stale = %d, want 503", code)
	}
	if got := members(t, scim.NewDirectory(mem), "finance"); !slices.Equal(got, []string{"bob@acme.com"}) {
		t.Fatalf("finance = %v, want [bob@acme.com]: the 503 changed nothing", got)
	}
}

// Spec: §6.3.1 — the directory lives in the metadata store, so a reopened
// SQLite store serves what an earlier process stored.
func TestDirectory_PersistsAcrossReopen(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "podium.db")
	db, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	ts, _ := patchFixture(t, scim.NewDirectory(db))
	ts.Close()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db2, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db2.Close() })
	if got := members(t, scim.NewDirectory(db2), "finance"); !slices.Equal(got, []string{"alice@acme.com", "bob@acme.com"}) {
		t.Fatalf("finance after reopen = %v", got)
	}
}

// Spec: §6.3.1, §13.12 — an import of a directory file of an earlier release
// keeps each record's id, names, attributes, and members, and skips records
// the tenant's directory already holds or that lack a required attribute.
func TestImportLegacy(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "scim.json")
	if err := os.WriteFile(path, []byte(`{"users":[
		{"ID":"u-1","UserName":"alice@acme.com","Email":"a@acme.com","ExternalID":"x1","Active":true,"CreatedAt":"2026-01-02T03:04:05Z"},
		{"ID":"u-2","UserName":"bob@acme.com","Active":false},
		{"ID":"u-3","UserName":"","Active":true},
		{"ID":"u-4","UserName":"CAROL@acme.com","Active":true}],
		"groups":[{"ID":"g-1","DisplayName":"finance","MemberIDs":["u-1","u-2"]},{"ID":"g-2","DisplayName":"ops"},{"ID":"g-3","DisplayName":""}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := scim.ReadLegacyFile(path)
	if err != nil {
		t.Fatalf("ReadLegacyFile: %v", err)
	}
	withCarol := func(groups ...store.SCIMGroup) *store.Memory {
		mem := store.NewMemory()
		if _, err := mem.CreateSCIMUser(ctx, store.SCIMUser{TenantID: "acme", ID: "u-9", UserName: "carol@acme.com", UserNameKey: scim.NameFold("carol@acme.com")}); err != nil {
			t.Fatal(err)
		}
		for _, g := range groups {
			if _, err := mem.CreateSCIMGroup(ctx, g); err != nil {
				t.Fatal(err)
			}
		}
		return mem
	}

	// An id the tenant holds under another displayName refuses the import,
	// with merge or without, and nothing is written.
	held := withCarol(store.SCIMGroup{TenantID: "acme", ID: "g-2", DisplayName: "ops-new"})
	rep, err := scim.ImportLegacy(ctx, held, "acme", f, scim.ImportOptions{Merge: true})
	users, _ := held.ListSCIMUsers(ctx, "acme")
	if !errors.Is(err, scim.ErrImportConflict) || len(rep.Conflicts) != 1 || !strings.Contains(rep.Conflicts[0], "g-2") || len(users) != 1 {
		t.Fatalf("id conflict: err %v, conflicts %q, users %d", err, rep.Conflicts, len(users))
	}

	// Without merge, a userName the tenant holds is a conflict.
	if rep, err := scim.ImportLegacy(ctx, withCarol(), "acme", f, scim.ImportOptions{}); !errors.Is(err, scim.ErrImportConflict) || len(rep.Conflicts) != 1 || !strings.Contains(rep.Conflicts[0], "u-4") {
		t.Fatalf("userName conflict without merge: err %v, conflicts %q", err, rep.Conflicts)
	}

	// With merge, CAROL is the stored carol, and the records without a name
	// are named and not imported.
	mem := withCarol()
	rep, err = scim.ImportLegacy(ctx, mem, "acme", f, scim.ImportOptions{Merge: true})
	if err != nil {
		t.Fatalf("ImportLegacy: %v", err)
	}
	want := scim.ImportReport{CreatedUsers: 2, CreatedGroups: 2, MergedUsers: 1, NotImportedUsers: 1, NotImportedGroups: 1}
	rep.Notes, rep.Conflicts = nil, nil
	if !reflect.DeepEqual(rep, want) {
		t.Errorf("report = %+v, want %+v", rep, want)
	}
	dir := scim.NewDirectory(mem)
	u, err := dir.GetUser(ctx, "acme", "u-1")
	if err != nil || u.Email != "a@acme.com" || u.ExternalID != "x1" || !u.Active || u.CreatedAt.Year() != 2026 {
		t.Errorf("u-1 = %+v, %v", u, err)
	}
	if got := members(t, dir, "finance"); !slices.Equal(got, []string{"alice@acme.com"}) {
		t.Errorf("finance = %v, want [alice@acme.com] (bob is inactive)", got)
	}
	if _, err := scim.ImportLegacy(ctx, mem, "", f, scim.ImportOptions{Merge: true}); err == nil {
		t.Error("import with no tenant succeeded")
	}
	for name, body := range map[string]string{"empty": "", "bad": "{not json"} {
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := scim.ReadLegacyFile(p)
		if (name == "bad") != (err != nil) || (name == "empty" && len(f.Users)+len(f.Groups) != 0) {
			t.Errorf("%s file: %+v, %v", name, f, err)
		}
	}
	if _, err := scim.ReadLegacyFile(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("a missing file read without error")
	}
}
