package scim_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/store"
)

// heldStores opens the metadata stores the held-tenant tests run on.
func heldStores(t *testing.T) map[string]store.Store {
	t.Helper()
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return map[string]store.Store{"memory": store.NewMemory(), "sqlite": db}
}

// seedHeldTenant stores the reviewer's directory: a user whose userName
// starts with U+A7CB, stored under the key an earlier Unicode version gave
// it, and carol, whose U+0264 name folds to the key the first user now
// computes, both members of eng, and the tenant held.
func seedHeldTenant(t *testing.T, st store.Store) {
	t.Helper()
	ctx := t.Context()
	for _, u := range []store.SCIMUser{
		{TenantID: testTenant, ID: "u-ram", UserName: "Ɤx@acme.com", UserNameKey: "Ɤ" + scim.NameFold("x@acme.com"), Active: true},
		{TenantID: testTenant, ID: "u-carol", UserName: "ɤx@acme.com", UserNameKey: scim.NameFold("ɤx@acme.com"), Active: true},
	} {
		if _, err := st.CreateSCIMUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	for _, g := range []store.SCIMGroup{
		{TenantID: testTenant, ID: "g-eng", DisplayName: "eng", MemberIDs: []string{"u-ram", "u-carol"}},
		{TenantID: testTenant, ID: "g-ops", DisplayName: "ops"},
	} {
		if _, err := st.CreateSCIMGroup(ctx, g); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SetDataMigrationApplied(ctx, scim.FoldHoldMarker(testTenant), true); err != nil {
		t.Fatal(err)
	}
}

// Spec: §6.3.1 — a held tenant still revokes access: deactivating a user,
// deactivating the user whose stored key the running fold would change,
// removing a member, deleting a user, and deleting a group all apply, and
// the groups: expansion follows them. Creating a user and changing a
// userName are refused with 503. Before the fix every write to the held
// tenant answered 503, so carol kept her grant.
func TestHandler_HeldTenantStillRevokes(t *testing.T) {
	t.Parallel()
	for name, st := range heldStores(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			seedHeldTenant(t, st)
			dir := scim.NewDirectory(st)
			ts := httptest.NewServer(&scim.Handler{Store: dir, Tokens: map[string]string{"tok": testTenant}})
			t.Cleanup(ts.Close)
			users, groups := ts.URL+"/scim/v2/Users", ts.URL+"/scim/v2/Groups"
			for _, c := range []struct {
				name, method, url, body string
				want                    int
			}{
				{"deactivate carol", http.MethodPatch, users + "/u-carol", patchOp(`{"op":"replace","path":"active","value":false}`), http.StatusOK},
				{"deactivate the U+A7CB user", http.MethodPatch, users + "/u-ram", patchOp(`{"op":"replace","path":"active","value":false}`), http.StatusOK},
				{"remove a member", http.MethodPatch, groups + "/g-eng", patchOp(`{"op":"remove","path":"members[value eq \"u-ram\"]"}`), http.StatusOK},
				{"delete carol", http.MethodDelete, users + "/u-carol", ``, http.StatusNoContent},
				{"delete a group", http.MethodDelete, groups + "/g-ops", ``, http.StatusNoContent},
			} {
				if code, body := rawDo(t, c.method, c.url, []byte(c.body)); code != c.want {
					t.Errorf("%s on a held tenant: %d %v, want %d", c.name, code, body, c.want)
				}
			}
			if members, err := dir.MembersOf(t.Context(), testTenant, "eng"); err != nil || len(members) != 0 {
				t.Errorf("eng after the revocations = %v, %v; want no member", members, err)
			}
			for _, c := range []struct{ name, method, url, body string }{
				{"create a user", http.MethodPost, users, `{"userName":"dave@acme.com"}`},
				{"rename by PATCH", http.MethodPatch, users + "/u-ram", patchOp(`{"op":"replace","path":"userName","value":"ram@acme.com"}`)},
				{"rename by PUT", http.MethodPut, users + "/u-ram", `{"userName":"ram@acme.com"}`},
			} {
				code, body := rawDo(t, c.method, c.url, []byte(c.body))
				if detail, _ := body["detail"].(string); code != http.StatusServiceUnavailable || !strings.HasPrefix(detail, "config.scim_name_fold_collision") {
					t.Errorf("%s on a held tenant: %d %v, want 503 with config.scim_name_fold_collision", c.name, code, body)
				}
			}
			ram, err := st.GetSCIMUser(t.Context(), testTenant, "u-ram")
			if err != nil || ram.UserName != "Ɤx@acme.com" || ram.Active || !strings.HasPrefix(ram.UserNameKey, "Ɤ") {
				t.Errorf("u-ram after the writes = %+v, %v; want deactivated with its name and stored key kept", ram, err)
			}
			users2, _ := st.ListSCIMUsers(t.Context(), testTenant)
			if slices.ContainsFunc(users2, func(u store.SCIMUser) bool { return u.ID == "u-carol" }) {
				t.Error("carol is still stored after her deletion")
			}
		})
	}
}

// Spec: §6.3.1 — the unassigned-code-point check applies to a userName a
// request creates or changes. A user that a release with an earlier Unicode
// version stored with such a code point can still be deactivated, by PATCH
// and by a PUT that repeats its userName. Before the fix both were refused
// with invalidValue.
func TestHandler_UnchangedUserNameSkipsTheUnassignedCheck(t *testing.T) {
	t.Parallel()
	mem := store.NewMemory()
	name := "x͸@acme.com"
	if _, err := mem.CreateSCIMUser(t.Context(), store.SCIMUser{TenantID: testTenant, ID: "u-old", UserName: name, UserNameKey: scim.NameFold(name), Active: true}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(&scim.Handler{Store: scim.NewDirectory(mem), Tokens: map[string]string{"tok": testTenant}})
	t.Cleanup(ts.Close)
	url := ts.URL + "/scim/v2/Users/u-old"
	if code, body := rawDo(t, http.MethodPatch, url, []byte(patchOp(`{"op":"replace","path":"active","value":false}`))); code != http.StatusOK {
		t.Errorf("PATCH deactivation: %d %v, want 200", code, body)
	}
	if code, body := rawDo(t, http.MethodPut, url, []byte(`{"userName":"x͸@acme.com","active":false,"externalId":"e-1"}`)); code != http.StatusOK {
		t.Errorf("PUT that repeats the userName: %d %v, want 200", code, body)
	}
}
