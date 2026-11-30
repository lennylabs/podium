package scim_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/store"
)

// importFaults is a directory store whose writes fail on demand, as when
// another writer changes the directory while an import runs.
type importFaults struct {
	store.SCIMDirectoryStore
	updates       atomic.Int32
	failUpdateAt  int32
	failDeletes   bool
	failListUsers bool
	failListGroup bool
}

var errInjected = errors.New("injected")

func (s *importFaults) UpdateSCIMGroup(ctx context.Context, g store.SCIMGroup) (store.SCIMGroup, error) {
	if s.updates.Add(1) == s.failUpdateAt {
		return store.SCIMGroup{}, errInjected
	}
	return s.SCIMDirectoryStore.UpdateSCIMGroup(ctx, g)
}

func (s *importFaults) DeleteSCIMUser(ctx context.Context, tenant, id string) error {
	if s.failDeletes {
		return errInjected
	}
	return s.SCIMDirectoryStore.DeleteSCIMUser(ctx, tenant, id)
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
	Users:  []scim.LegacyUser{{ID: "u-1", UserName: "alice@acme.com", Active: true}},
	Groups: []scim.LegacyGroup{{ID: "g-1", DisplayName: "eng", MemberIDs: []string{"u-1"}}, {ID: "g-2", DisplayName: "ops", MemberIDs: []string{"u-1"}}},
}

// Spec: §6.3.1 — an import that fails while it extends stored groups removes
// the members it already added and the users it created, and reports the
// failure.
func TestImportLegacy_FailedExtensionRollsBack(t *testing.T) {
	t.Parallel()
	mem := store.NewMemory()
	bob := seedTwoGroups(t, mem)
	faults := &importFaults{SCIMDirectoryStore: mem, failUpdateAt: 2}
	_, err := scim.ImportLegacy(t.Context(), faults, "acme", twoGroupFile, true)
	if !errors.Is(err, scim.ErrPersist) || !strings.Contains(err.Error(), "removed") {
		t.Fatalf("err = %v, want the injected failure and a rollback", err)
	}
	users, _ := mem.ListSCIMUsers(t.Context(), "acme")
	groups, _ := mem.ListSCIMGroups(t.Context(), "acme")
	for _, g := range groups {
		if !slices.Equal(g.MemberIDs, []string{bob}) {
			t.Errorf("group %s holds %v after the rollback, want only bob", g.DisplayName, g.MemberIDs)
		}
	}
	if len(users) != 1 {
		t.Errorf("users after the rollback = %d, want 1", len(users))
	}
}

// Spec: §6.3.1 — when undoing a failed import also fails, the error says so.
func TestImportLegacy_FailedUndoIsReported(t *testing.T) {
	t.Parallel()
	mem := store.NewMemory()
	seedTwoGroups(t, mem)
	faults := &importFaults{SCIMDirectoryStore: mem, failUpdateAt: 1, failDeletes: true}
	_, err := scim.ImportLegacy(t.Context(), faults, "acme", twoGroupFile, true)
	if err == nil || !strings.Contains(err.Error(), "undoing the partial import also failed") {
		t.Fatalf("err = %v, want the failed undo named", err)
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
		if _, err := scim.ImportLegacy(t.Context(), faults, "acme", twoGroupFile, true); !errors.Is(err, scim.ErrPersist) {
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
	rep, err := scim.ImportLegacy(t.Context(), store.NewMemory(), "acme", f, true)
	if !errors.Is(err, scim.ErrImportConflict) || len(rep.Conflicts) != 2 {
		t.Fatalf("err %v, conflicts %q; want the id and displayName conflicts", err, rep.Conflicts)
	}
	mem := store.NewMemory()
	f = scim.LegacyFile{Users: []scim.LegacyUser{{ID: "u-9", UserName: "carol"}, {ID: "u-3", UserName: "CAROL"}}}
	if _, err := scim.ImportLegacy(t.Context(), mem, "acme", f, true); err != nil {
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
