package storetest

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/store"
)

// SCIMSuite runs the §6.3.1 SCIM directory conformance cases. Suite calls it.
func SCIMSuite(t *testing.T, factory Factory) {
	t.Helper()
	t.Run("SCIMDirectoryRoundTrip", func(t *testing.T) { scimDirectoryRoundTrip(t, factory(t)) })
	t.Run("SCIMUniquenessPerTenant", func(t *testing.T) { scimUniquenessPerTenant(t, factory(t)) })
	t.Run("SCIMVersionedWrites", func(t *testing.T) { scimVersionedWrites(t, factory(t)) })
	t.Run("SCIMConcurrentGroupUpdates", func(t *testing.T) { scimConcurrentGroupUpdates(t, factory(t)) })
	t.Run("SCIMUserNameKeyRequired", func(t *testing.T) { scimUserNameKeyRequired(t, factory(t)) })
	t.Run("SCIMLockedUpdates", func(t *testing.T) { scimLockedUpdates(t, factory(t)) })
}

// scimRowLocker is the locked update a SQL store offers to the SCIM receiver.
type scimRowLocker interface {
	UpdateSCIMUserLocked(ctx context.Context, tenantID, id string, apply func(store.SCIMUser) (store.SCIMUser, error)) (store.SCIMUser, error)
	UpdateSCIMGroupLocked(ctx context.Context, tenantID, id string, apply func(store.SCIMGroup) (store.SCIMGroup, error)) (store.SCIMGroup, error)
}

// Spec: §6.3.1 — a store that reads a SCIM resource under a lock in the
// write transaction applies the change to the row it read: a missing row is
// ErrNotFound, an error from apply writes nothing, and a success writes the
// result at the next version with the group's members carried through.
func scimLockedUpdates(t *testing.T, s store.Store) {
	t.Helper()
	l, ok := s.(scimRowLocker)
	if !ok {
		t.Skip("store does not read SCIM rows under a lock")
	}
	ctx := context.Background()
	mustCreateTenant(t, s, "a")
	u := scimMust(s.CreateSCIMUser(ctx, scimUser(store.SCIMUser{TenantID: "a", ID: "u1", UserName: "alice", Active: true})))(t, "create alice")
	g := scimMust(s.CreateSCIMGroup(ctx, store.SCIMGroup{TenantID: "a", ID: "g1", DisplayName: "eng", MemberIDs: []string{"u1"}}))(t, "create eng")
	refuse := errors.New("refused")
	_, missingUser := l.UpdateSCIMUserLocked(ctx, "a", "nope", func(u store.SCIMUser) (store.SCIMUser, error) { return u, nil })
	_, missingGroup := l.UpdateSCIMGroupLocked(ctx, "a", "nope", func(g store.SCIMGroup) (store.SCIMGroup, error) { return g, nil })
	_, refusedUser := l.UpdateSCIMUserLocked(ctx, "a", "u1", func(store.SCIMUser) (store.SCIMUser, error) { return store.SCIMUser{}, refuse })
	_, refusedGroup := l.UpdateSCIMGroupLocked(ctx, "a", "g1", func(store.SCIMGroup) (store.SCIMGroup, error) { return store.SCIMGroup{}, refuse })
	gotU := scimMust(l.UpdateSCIMUserLocked(ctx, "a", "u1", func(u store.SCIMUser) (store.SCIMUser, error) {
		u.Active = false
		return u, nil
	}))(t, "deactivate alice")
	gotG := scimMust(l.UpdateSCIMGroupLocked(ctx, "a", "g1", func(g store.SCIMGroup) (store.SCIMGroup, error) {
		g.MemberIDs = append(g.MemberIDs, "u2")
		return g, nil
	}))(t, "add u2")
	ok = errors.Is(missingUser, store.ErrNotFound) && errors.Is(missingGroup, store.ErrNotFound) &&
		errors.Is(refusedUser, refuse) && errors.Is(refusedGroup, refuse) &&
		!gotU.Active && gotU.Version == u.Version+1 &&
		gotG.Version == g.Version+1 && len(gotG.MemberIDs) == 2 && gotG.MemberIDs[0] == "u1" && gotG.MemberIDs[1] == "u2"
	if !ok {
		t.Fatalf("missing %v/%v, refused %v/%v, user %+v (was v%d), group %+v (was v%d)",
			missingUser, missingGroup, refusedUser, refusedGroup, gotU, u.Version, gotG, g.Version)
	}
}

// Spec: §6.3.1 — the store's unique index compares the userName key the
// receiver computes, so a user written without one is refused rather than
// stored outside the uniqueness rule.
func scimUserNameKeyRequired(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "a")
	_, createErr := s.CreateSCIMUser(ctx, store.SCIMUser{TenantID: "a", ID: "u1", UserName: "alice"})
	u := scimMust(s.CreateSCIMUser(ctx, scimUser(store.SCIMUser{TenantID: "a", ID: "u2", UserName: "bob"})))(t, "create bob")
	u.UserNameKey = ""
	_, updateErr := s.UpdateSCIMUser(ctx, u)
	if !errors.Is(createErr, store.ErrSCIMKeyRequired) || !errors.Is(updateErr, store.ErrSCIMKeyRequired) {
		t.Fatalf("create %v, update %v; want ErrSCIMKeyRequired for both", createErr, updateErr)
	}
}

// scimMust returns v through a check that fails the test on err, naming
// what: scimMust(s.Get(...))(t, "get").
func scimMust[T any](v T, err error) func(t *testing.T, what string) T {
	return func(t *testing.T, what string) T {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return v
	}
}

// scimUser sets the userName key the SCIM receiver computes, so the store's
// unique index sees the key the receiver would write.
func scimUser(u store.SCIMUser) store.SCIMUser {
	u.UserNameKey = scim.NameFold(u.UserName)
	return u
}

// scimView renders a tenant's directory for one comparison.
func scimView(t *testing.T, s store.Store, tenant string) string {
	t.Helper()
	ctx := context.Background()
	users := scimMust(s.ListSCIMUsers(ctx, tenant))(t, "ListSCIMUsers")
	groups := scimMust(s.ListSCIMGroups(ctx, tenant))(t, "ListSCIMGroups")
	var lines []string
	for _, u := range users {
		lines = append(lines, fmt.Sprintf("u %s %s %s %s %t v%d", u.ID, u.UserName, u.ExternalID, u.Email, u.Active, u.Version))
	}
	for _, g := range groups {
		lines = append(lines, fmt.Sprintf("g %s %s [%s] v%d", g.ID, g.DisplayName, strings.Join(g.MemberIDs, ","), g.Version))
	}
	return strings.Join(lines, "\n")
}

// Spec: §4.7.1, §6.3.1 — every tenant has its own SCIM directory in the
// metadata store: reads and writes are scoped to one tenant, ids and names
// repeat across tenants, members keep their order, and the group expansion
// returns the active members of the tenant's own group.
func scimDirectoryRoundTrip(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	for _, tenant := range []string{"a", "b"} {
		mustCreateTenant(t, s, tenant)
		scimMust(s.CreateSCIMUser(ctx, scimUser(store.SCIMUser{TenantID: tenant, ID: "u1", UserName: "alice@" + tenant, Email: "x@" + tenant, ExternalID: "e1", Active: true})))(t, "create u1")
		scimMust(s.CreateSCIMUser(ctx, scimUser(store.SCIMUser{TenantID: tenant, ID: "u2", UserName: "bob@" + tenant, Active: tenant == "a"})))(t, "create u2")
		scimMust(s.CreateSCIMUser(ctx, scimUser(store.SCIMUser{TenantID: tenant, ID: "u3", UserName: "carol@" + tenant, Active: true})))(t, "create u3")
		scimMust(s.CreateSCIMGroup(ctx, store.SCIMGroup{TenantID: tenant, ID: "g1", DisplayName: "eng", MemberIDs: []string{"u3", "u1", "u2", "u1", "ghost"}}))(t, "create g1")
	}
	want := map[string]string{
		"a": "u u1 alice@a e1 x@a true v1\nu u2 bob@a   true v1\nu u3 carol@a   true v1\ng g1 eng [u3,u1,u2,ghost] v1",
		"b": "u u1 alice@b e1 x@b true v1\nu u2 bob@b   false v1\nu u3 carol@b   true v1\ng g1 eng [u3,u1,u2,ghost] v1",
	}
	got := map[string]string{}
	members := map[string][]string{}
	for _, tenant := range []string{"a", "b"} {
		got[tenant] = scimView(t, s, tenant)
		members[tenant] = scimMust(s.SCIMGroupMembers(ctx, tenant, "eng"))(t, "SCIMGroupMembers")
	}
	missing := scimMust(s.SCIMGroupMembers(ctx, "a", "ops"))(t, "SCIMGroupMembers missing")
	_, errUser := s.GetSCIMUser(ctx, "c", "u1")
	_, errGroup := s.GetSCIMGroup(ctx, "a", "nope")
	other := scimMust(s.ListSCIMUsers(ctx, "c"))(t, "ListSCIMUsers c")
	u := scimMust(s.GetSCIMUser(ctx, "a", "u1"))(t, "GetSCIMUser")
	if got["a"] != want["a"] || got["b"] != want["b"] ||
		strings.Join(members["a"], ",") != "carol@a,alice@a,bob@a" || strings.Join(members["b"], ",") != "carol@b,alice@b" ||
		missing != nil || !errors.Is(errUser, store.ErrNotFound) || !errors.Is(errGroup, store.ErrNotFound) || len(other) != 0 ||
		u.CreatedAt.IsZero() || !u.UpdatedAt.Equal(u.CreatedAt) {
		t.Fatalf("directory:\n%s\n--\n%s\nwant:\n%s\n--\n%s\nmembers %v, missing group %v, other-tenant errors %v %v, tenant c %v, created %v updated %v",
			got["a"], got["b"], want["a"], want["b"], members, missing, errUser, errGroup, other, u.CreatedAt, u.UpdatedAt)
	}
}

// Spec: §6.3.1 — the store enforces per-tenant uniqueness of an id, of a
// userName without regard to letter case, and of a displayName, on create
// and on update.
func scimUniquenessPerTenant(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "a")
	mustCreateTenant(t, s, "b")
	scimMust(s.CreateSCIMUser(ctx, scimUser(store.SCIMUser{TenantID: "a", ID: "u1", UserName: "Alice@acme.com"})))(t, "alice")
	bob := scimMust(s.CreateSCIMUser(ctx, scimUser(store.SCIMUser{TenantID: "a", ID: "u2", UserName: "bob@acme.com"})))(t, "bob")
	scimMust(s.CreateSCIMGroup(ctx, store.SCIMGroup{TenantID: "a", ID: "g1", DisplayName: "eng"}))(t, "eng")
	ops := scimMust(s.CreateSCIMGroup(ctx, store.SCIMGroup{TenantID: "a", ID: "g2", DisplayName: "ops"}))(t, "ops")
	scimMust(s.CreateSCIMUser(ctx, scimUser(store.SCIMUser{TenantID: "b", ID: "u1", UserName: "alice@acme.com"})))(t, "other tenant alice")
	scimMust(s.CreateSCIMGroup(ctx, store.SCIMGroup{TenantID: "b", ID: "g1", DisplayName: "eng"}))(t, "other tenant eng")

	_, e1 := s.CreateSCIMUser(ctx, scimUser(store.SCIMUser{TenantID: "a", ID: "u3", UserName: "ALICE@acme.com"}))
	_, e2 := s.CreateSCIMUser(ctx, scimUser(store.SCIMUser{TenantID: "a", ID: "u1", UserName: "dave@acme.com"}))
	_, e3 := s.CreateSCIMGroup(ctx, store.SCIMGroup{TenantID: "a", ID: "g3", DisplayName: "eng"})
	_, e4 := s.CreateSCIMGroup(ctx, store.SCIMGroup{TenantID: "a", ID: "g1", DisplayName: "sales"})
	bob.UserName = "alice@ACME.com"
	_, e5 := s.UpdateSCIMUser(ctx, scimUser(bob))
	ops.DisplayName = "eng"
	_, e6 := s.UpdateSCIMGroup(ctx, ops)
	for i, err := range []error{e1, e2, e3, e4, e5, e6} {
		if !errors.Is(err, store.ErrSCIMConflict) {
			t.Errorf("case %d: err = %v, want ErrSCIMConflict", i+1, err)
		}
	}
	// A user may change the case of its own userName; Greek sigma forms
	// fold together.
	bob.UserName = "BOB@acme.com"
	scimMust(s.UpdateSCIMUser(ctx, scimUser(bob)))(t, "recase bob")
	scimMust(s.CreateSCIMUser(ctx, scimUser(store.SCIMUser{TenantID: "a", ID: "u4", UserName: "ΣΑΣ"})))(t, "sigma")
	if _, err := s.CreateSCIMUser(ctx, scimUser(store.SCIMUser{TenantID: "a", ID: "u5", UserName: "σας"})); !errors.Is(err, store.ErrSCIMConflict) {
		t.Errorf("σας after ΣΑΣ: err = %v, want ErrSCIMConflict", err)
	}
	if got := scimView(t, s, "a"); got != "u u1 Alice@acme.com   false v1\nu u2 BOB@acme.com   false v2\nu u4 ΣΑΣ   false v1\ng g1 eng [] v1\ng g2 ops [] v1" {
		t.Errorf("tenant a after refused writes:\n%s", got)
	}
}

// Spec: §6.3.1 — an update writes only the version it read, and a delete of
// a user removes its memberships and advances the version of each group
// that held it.
func scimVersionedWrites(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "a")
	u := scimMust(s.CreateSCIMUser(ctx, scimUser(store.SCIMUser{TenantID: "a", ID: "u1", UserName: "alice", Active: true})))(t, "alice")
	scimMust(s.CreateSCIMUser(ctx, scimUser(store.SCIMUser{TenantID: "a", ID: "u2", UserName: "bob", Active: true})))(t, "bob")
	g := scimMust(s.CreateSCIMGroup(ctx, store.SCIMGroup{TenantID: "a", ID: "g1", DisplayName: "eng", MemberIDs: []string{"u1", "u2"}}))(t, "eng")

	u.Active = false
	u2 := scimMust(s.UpdateSCIMUser(ctx, scimUser(u)))(t, "update alice")
	_, stale := s.UpdateSCIMUser(ctx, scimUser(u))
	_, missing := s.UpdateSCIMUser(ctx, scimUser(store.SCIMUser{TenantID: "a", ID: "nope", UserName: "x", Version: 1}))
	g.MemberIDs = []string{"u2", "u1"}
	g.DisplayName = "engineering"
	g2 := scimMust(s.UpdateSCIMGroup(ctx, g))(t, "update eng")
	_, staleGroup := s.UpdateSCIMGroup(ctx, g)
	_, missingGroup := s.UpdateSCIMGroup(ctx, store.SCIMGroup{TenantID: "a", ID: "nope", DisplayName: "x", Version: 1})
	if err := s.DeleteSCIMUser(ctx, "a", "u2"); err != nil {
		t.Fatalf("DeleteSCIMUser: %v", err)
	}
	if err := s.DeleteSCIMUser(ctx, "a", "u2"); err != nil {
		t.Fatalf("DeleteSCIMUser again: %v", err)
	}
	_, staleAfterDelete := s.UpdateSCIMGroup(ctx, g2)
	scimMust(s.CreateSCIMGroup(ctx, store.SCIMGroup{TenantID: "a", ID: "g2", DisplayName: "ops", MemberIDs: []string{"u1"}}))(t, "ops")
	if err := s.DeleteSCIMGroup(ctx, "a", "g2"); err != nil {
		t.Fatalf("DeleteSCIMGroup: %v", err)
	}
	if err := s.DeleteSCIMGroup(ctx, "a", "g2"); err != nil {
		t.Fatalf("DeleteSCIMGroup again: %v", err)
	}
	expansion := scimMust(s.SCIMGroupMembers(ctx, "a", "engineering"))(t, "SCIMGroupMembers")
	got := scimView(t, s, "a")
	if u2.Version != 2 || u2.Active || g2.Version != 2 || strings.Join(g2.MemberIDs, ",") != "u2,u1" ||
		!errors.Is(stale, store.ErrSCIMStale) || !errors.Is(missing, store.ErrNotFound) ||
		!errors.Is(staleGroup, store.ErrSCIMStale) || !errors.Is(missingGroup, store.ErrNotFound) ||
		!errors.Is(staleAfterDelete, store.ErrSCIMStale) || len(expansion) != 0 ||
		got != "u u1 alice   false v2\ng g1 engineering [u1] v3" {
		t.Fatalf("versioned writes: u2 %+v g2 %+v stale %v missing %v staleGroup %v missingGroup %v staleAfterDelete %v expansion %v\n%s",
			u2, g2, stale, missing, staleGroup, missingGroup, staleAfterDelete, expansion, got)
	}
}

// Spec: §6.3.1 — concurrent read-modify-write updates of one group, each
// retried on ErrSCIMStale, lose no member: the version check admits one
// writer per version.
func scimConcurrentGroupUpdates(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "a")
	scimMust(s.CreateSCIMGroup(ctx, store.SCIMGroup{TenantID: "a", ID: "g1", DisplayName: "eng"}))(t, "eng")
	const writers = 8
	errs := make(chan error, writers)
	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			id := fmt.Sprintf("u%d", w)
			for attempt := 0; attempt < 200; attempt++ {
				g, err := s.GetSCIMGroup(ctx, "a", "g1")
				if err != nil {
					errs <- err
					return
				}
				g.MemberIDs = append(g.MemberIDs, id)
				if _, err = s.UpdateSCIMGroup(ctx, g); err == nil {
					return
				} else if !errors.Is(err, store.ErrSCIMStale) {
					errs <- err
					return
				}
			}
			errs <- fmt.Errorf("writer %d: no attempt succeeded", w)
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	g := scimMust(s.GetSCIMGroup(ctx, "a", "g1"))(t, "GetSCIMGroup")
	ids := append([]string(nil), g.MemberIDs...)
	sort.Strings(ids)
	if len(ids) != writers || g.Version != writers+1 {
		t.Fatalf("after %d concurrent adds: members %v, version %d", writers, ids, g.Version)
	}
}
