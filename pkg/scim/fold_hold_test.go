package scim_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §6.3.1 — a userName that holds a code point the running Unicode
// version does not assign is refused with 400 invalidValue, on creation,
// replacement, and PATCH, so a later Unicode version cannot give two stored
// names one folded key. U+0378 is unassigned. Before the fix it was stored.
func TestHandler_UnassignedCodePointsRefused(t *testing.T) {
	t.Parallel()
	st := scim.NewMemory()
	ts, ids := patchFixture(t, st)
	users := ts.URL + "/scim/v2/Users"
	for name, c := range map[string]struct {
		method, url string
		body        map[string]any
	}{
		"POST": {http.MethodPost, users, map[string]any{"userName": "dave͸@acme.com"}},
		"PUT":  {http.MethodPut, users + "/" + ids["alice"], map[string]any{"userName": "alice͸@acme.com"}},
	} {
		if code, body := scimDo(t, c.method, c.url, c.body); code != http.StatusBadRequest || body["scimType"] != "invalidValue" {
			t.Errorf("%s: %d %v, want 400 invalidValue", name, code, body)
		}
	}
	if code, body := patchDo(t, users+"/"+ids["bob"], patchOp(`{"op":"replace","path":"userName","value":"bob͸@acme.com"}`)); code != http.StatusBadRequest || body["scimType"] != "invalidValue" {
		t.Errorf("PATCH: %d %v, want 400 invalidValue", code, body)
	}
	if list, _ := st.ListUsers(t.Context(), testTenant, scim.Filter{}); len(list) != 3 {
		t.Errorf("directory holds %d users after refused writes, want 3", len(list))
	}
}

// Spec: §6.3.1 — while the metadata store records a fold-collision hold on a
// tenant, the receiver answers every write to that tenant's directory with
// 503 and a detail that begins with config.scim_name_fold_collision, and
// changes nothing; reads and the groups: expansion keep serving the stored
// rows, and another tenant's writes go through. Before the fix there was no
// hold and the writes were accepted.
func TestHandler_HeldTenantRefusesWrites(t *testing.T) {
	t.Parallel()
	mem := store.NewMemory()
	dir := scim.NewDirectory(mem)
	ts, ids := patchFixture(t, dir)
	if err := mem.SetDataMigrationApplied(t.Context(), "scim-name-fold-held:"+testTenant, true); err != nil {
		t.Fatal(err)
	}
	users, groups := ts.URL+"/scim/v2/Users", ts.URL+"/scim/v2/Groups"
	for _, c := range []struct {
		name, method, url, body string
	}{
		{"POST user", http.MethodPost, users, `{"userName":"dave@acme.com"}`},
		{"PUT user", http.MethodPut, users + "/" + ids["alice"], `{"userName":"alice@acme.com","active":false}`},
		{"DELETE user", http.MethodDelete, users + "/" + ids["bob"], ``},
		{"POST group", http.MethodPost, groups, `{"displayName":"ops"}`},
		{"DELETE group", http.MethodDelete, groups + "/" + ids["finance"], ``},
	} {
		code, body := rawDo(t, c.method, c.url, []byte(c.body))
		if detail, _ := body["detail"].(string); code != http.StatusServiceUnavailable || !strings.HasPrefix(detail, "config.scim_name_fold_collision") {
			t.Errorf("%s on a held tenant: %d %v, want 503 with config.scim_name_fold_collision", c.name, code, body)
		}
	}
	if code, body := patchDo(t, groups+"/"+ids["finance"], patchOp(`{"op":"remove","path":"members"}`)); code != http.StatusServiceUnavailable {
		t.Errorf("PATCH group on a held tenant: %d %v, want 503", code, body)
	}
	if code, _ := scimDo(t, http.MethodGet, users, nil); code != http.StatusOK {
		t.Errorf("GET users on a held tenant = %d, want 200", code)
	}
	if members, err := dir.MembersOf(t.Context(), testTenant, "finance"); err != nil || len(members) == 0 {
		t.Errorf("group expansion on a held tenant = %v, %v", members, err)
	}
	other := httptest.NewServer(&scim.Handler{Store: dir, Tokens: map[string]string{"tok": "other-tenant"}})
	t.Cleanup(other.Close)
	if code, body := scimDo(t, http.MethodPost, other.URL+"/scim/v2/Users", map[string]any{"userName": "erin@acme.com"}); code != http.StatusCreated {
		t.Errorf("another tenant's write = %d %v, want 201", code, body)
	}
}
