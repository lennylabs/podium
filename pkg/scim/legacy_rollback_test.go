package scim_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/store"
)

// importFaults is a directory store whose import transaction fails on
// demand or lets another writer run first, as when another writer changes the
// directory after the import read it.
type importFaults struct {
	store.SCIMDirectoryStore
	importErr     error
	before        func()
	failListUsers bool
	failListGroup bool
}

var errInjected = errors.New("injected")

func (s *importFaults) ImportSCIMDirectory(ctx context.Context, imp store.SCIMImport) error {
	if s.before != nil {
		s.before()
	}
	if s.importErr != nil {
		return s.importErr
	}
	return s.SCIMDirectoryStore.ImportSCIMDirectory(ctx, imp)
}

func (s *importFaults) ListSCIMUsers(ctx context.Context, tenant string) ([]store.SCIMUser, error) {
	if s.failListUsers {
		return nil, errInjected
	}
	return s.SCIMDirectoryStore.ListSCIMUsers(ctx, tenant)
}

func (s *importFaults) ListSCIMGroups(ctx context.Context, tenant string) ([]store.SCIMGroup, error) {
	if s.failListGroup {
		return nil, errInjected
	}
	return s.SCIMDirectoryStore.ListSCIMGroups(ctx, tenant)
}

// seedTwoGroups stores bob in the groups eng and ops of tenant acme.
func seedTwoGroups(t *testing.T, mem *store.Memory) string {
	t.Helper()
	dir := scim.NewDirectory(mem)
	bob, err := dir.CreateUser(t.Context(), "acme", scim.User{UserName: "bob@acme.com", Active: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"eng", "ops"} {
		if _, err := dir.CreateGroup(t.Context(), "acme", scim.Group{DisplayName: name, MemberIDs: []string{bob.ID}}); err != nil {
			t.Fatal(err)
		}
	}
	return bob.ID
}

var twoGroupFile = scim.LegacyFile{
	Users:  []scim.LegacyUser{{ID: "u-1", UserName: "alice@acme.com", Active: true}, {ID: "u-2", UserName: "carol@acme.com", Active: true}},
	Groups: []scim.LegacyGroup{{ID: "g-1", DisplayName: "eng", MemberIDs: []string{"u-1"}}, {ID: "g-2", DisplayName: "ops", MemberIDs: []string{"u-1"}}},
}

// Spec: §6.3.1 — an import is one transaction. When another writer stores a
// record the import conflicts with, after the import read the directory, the
// import writes nothing, and the other writer's records and the memberships
// it gave them stay as that writer left them.
func TestImportLegacy_ConcurrentWriterKeepsItsRecords(t *testing.T) {
	t.Parallel()
	mem := store.NewMemory()
	bob := seedTwoGroups(t, mem)
	dir := scim.NewDirectory(mem)
	var alice scim.User
	faults := &importFaults{SCIMDirectoryStore: mem, before: func() {
		var err error
		if alice, err = dir.CreateUser(t.Context(), "acme", scim.User{UserName: "ALICE@acme.com", Active: true}); err != nil {
			t.Error(err)
		}
		groups, _ := mem.ListSCIMGroups(t.Context(), "acme")
		if _, err := dir.PatchGroup(t.Context(), "acme", groups[0].ID, func(g scim.Group) (scim.Group, error) {
			g.MemberIDs = append(g.MemberIDs, alice.ID)
			return g, nil
		}); err != nil {
			t.Error(err)
		}
	}}
	_, err := scim.ImportLegacy(t.Context(), faults, "acme", twoGroupFile, scim.ImportOptions{Merge: true})
	if !errors.Is(err, scim.ErrImportConflict) {
		t.Fatalf("err = %v, want ErrImportConflict", err)
	}
	users, _ := mem.ListSCIMUsers(t.Context(), "acme")
	groups, _ := mem.ListSCIMGroups(t.Context(), "acme")
	if len(users) != 2 || !slices.Contains(groups[0].MemberIDs, alice.ID) || !slices.Contains(groups[0].MemberIDs, bob) {
		t.Fatalf("users %d, %s members %v; want bob and the other writer's alice, with alice's membership kept", len(users), groups[0].DisplayName, groups[0].MemberIDs)
	}
}

// Spec: §6.3.1 — an import whose transaction fails writes nothing, and the
// failure of the store is reported as ErrPersist.
func TestImportLegacy_FailedTransactionWritesNothing(t *testing.T) {
	t.Parallel()
	mem := store.NewMemory()
	seedTwoGroups(t, mem)
	_, err := scim.ImportLegacy(t.Context(), &importFaults{SCIMDirectoryStore: mem, importErr: errInjected}, "acme", twoGroupFile, scim.ImportOptions{Merge: true})
	users, _ := mem.ListSCIMUsers(t.Context(), "acme")
	if !errors.Is(err, scim.ErrPersist) || len(users) != 1 {
		t.Fatalf("err = %v, users %d; want ErrPersist and nothing written", err, len(users))
	}
	for want, injected := range map[error]error{scim.ErrImportDone: store.ErrSCIMImportDone, scim.ErrDirectoryNotEmpty: store.ErrSCIMNotEmpty} {
		if _, err := scim.ImportLegacy(t.Context(), &importFaults{SCIMDirectoryStore: mem, importErr: injected}, "acme", twoGroupFile, scim.ImportOptions{Merge: true}); !errors.Is(err, want) {
			t.Errorf("store %v: err = %v, want %v", injected, err, want)
		}
	}
	if _, err := scim.ImportLegacy(t.Context(), mem, "acme", twoGroupFile, scim.ImportOptions{OnlyIntoEmpty: true}); !errors.Is(err, scim.ErrDirectoryNotEmpty) {
		t.Errorf("into a populated directory: err = %v, want ErrDirectoryNotEmpty", err)
	}
}

// Spec: §6.3.1 — an import that cannot read the tenant's directory writes
// nothing and returns the failure.
func TestImportLegacy_UnreadableDirectory(t *testing.T) {
	t.Parallel()
	for name, faults := range map[string]*importFaults{
		"users":  {SCIMDirectoryStore: store.NewMemory(), failListUsers: true},
		"groups": {SCIMDirectoryStore: store.NewMemory(), failListGroup: true},
	} {
		if _, err := scim.ImportLegacy(t.Context(), faults, "acme", twoGroupFile, scim.ImportOptions{Merge: true}); !errors.Is(err, scim.ErrPersist) {
			t.Errorf("%s: err = %v, want ErrPersist", name, err)
		}
	}
}

// Spec: §6.3.1 — two file users with one id and different userName values
// are a conflict, as are two file groups with one displayName, and the
// preference between folded users falls through to the modification time
// and then the smaller id.
func TestImportLegacy_FileConflictsAndPreference(t *testing.T) {
	t.Parallel()
	f := scim.LegacyFile{
		Users:  []scim.LegacyUser{{ID: "u-1", UserName: "alice"}, {ID: "u-1", UserName: "bob"}},
		Groups: []scim.LegacyGroup{{ID: "g-1", DisplayName: "eng"}, {ID: "g-2", DisplayName: "eng"}},
	}
	rep, err := scim.ImportLegacy(t.Context(), store.NewMemory(), "acme", f, scim.ImportOptions{Merge: true})
	if !errors.Is(err, scim.ErrImportConflict) || len(rep.Conflicts) != 2 {
		t.Fatalf("err %v, conflicts %q; want the id and displayName conflicts", err, rep.Conflicts)
	}
	mem := store.NewMemory()
	f = scim.LegacyFile{Users: []scim.LegacyUser{{ID: "u-9", UserName: "carol"}, {ID: "u-3", UserName: "CAROL"}}}
	if _, err := scim.ImportLegacy(t.Context(), mem, "acme", f, scim.ImportOptions{Merge: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := mem.GetSCIMUser(t.Context(), "acme", "u-3"); err != nil {
		t.Fatalf("the smaller id was not kept: %v", err)
	}
}

// Spec: §6.3.1 — a list whose store read fails answers ErrPersist, and a
// retry loop whose request is cancelled stops with the cancellation.
func TestDirectory_ListFailuresAndCancelledRetries(t *testing.T) {
	t.Parallel()
	dir := scim.NewDirectory(&importFaults{SCIMDirectoryStore: store.NewMemory(), failListUsers: true, failListGroup: true})
	_, usersErr := dir.ListUsers(t.Context(), "acme", scim.Filter{})
	_, groupsErr := dir.ListGroups(t.Context(), "acme", scim.Filter{})
	if !errors.Is(usersErr, scim.ErrPersist) || !errors.Is(groupsErr, scim.ErrPersist) {
		t.Fatalf("list failures: users %v, groups %v; want ErrPersist", usersErr, groupsErr)
	}
	mem := store.NewMemory()
	d := scim.NewDirectory(mem)
	u, err := d.CreateUser(t.Context(), "acme", scim.User{UserName: "alice", Active: true})
	if err != nil {
		t.Fatal(err)
	}
	g, err := d.CreateGroup(t.Context(), "acme", scim.Group{DisplayName: "eng"})
	if err != nil {
		t.Fatal(err)
	}
	sw := &staleWrites{SCIMDirectoryStore: mem}
	sw.n.Store(100)
	stale := scim.NewDirectory(sw)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, userErr := stale.PatchUser(ctx, "acme", u.ID, func(u scim.User) (scim.User, error) { return u, nil })
	_, groupErr := stale.PatchGroup(ctx, "acme", g.ID, func(g scim.Group) (scim.Group, error) { return g, nil })
	if !errors.Is(userErr, context.Canceled) || !errors.Is(groupErr, context.Canceled) {
		t.Fatalf("cancelled retries: user %v, group %v; want context.Canceled", userErr, groupErr)
	}
}
