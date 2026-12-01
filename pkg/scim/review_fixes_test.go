package scim_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/scim"
)

// entraDeactivation is the PATCH Entra ID sends for a disabled user whose
// work phone, address, and title changed in the same sync, built from Entra's
// default SCIM attribute mappings.
const entraDeactivation = `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[
	{"op":"Replace","path":"active","value":"False"},
	{"op":"Add","path":"phoneNumbers[type eq \"work\"].value","value":"+1 555 0100"},
	{"op":"Add","path":"phoneNumbers[type eq \"mobile\"].value","value":"+1 555 0101"},
	{"op":"Add","path":"phoneNumbers[type eq \"fax\"].value","value":"+1 555 0102"},
	{"op":"Add","path":"addresses[type eq \"work\"].formatted","value":"1 Main St"},
	{"op":"Add","path":"addresses[type eq \"work\"].streetAddress","value":"1 Main St"},
	{"op":"Add","path":"addresses[type eq \"work\"].locality","value":"Springfield"},
	{"op":"Add","path":"addresses[type eq \"work\"].postalCode","value":"12345"},
	{"op":"Add","path":"addresses[type eq \"work\"].country","value":"US"},
	{"op":"Replace","path":"title","value":"Analyst"},
	{"op":"Replace","path":"displayName","value":"Alice A"},
	{"op":"Replace","path":"name.givenName","value":"Alice"},
	{"op":"Replace","path":"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User:department","value":"Finance"},
	{"op":"Replace","path":"emails[type eq \"work\"].value","value":"alice@acme.com"}
]}`

// Spec: §6.3.1 — a PATCH path whose attribute the directory does not hold is
// ignored whether or not it carries a filter, so Entra ID's default
// phoneNumbers and addresses paths do not refuse the request that carries a
// deactivation. Before the fix the request was refused with invalidPath and
// the user stayed active in the group.
func TestHandler_EntraDeactivationWithUnheldFilterPaths(t *testing.T) {
	t.Parallel()
	st := scim.NewMemory()
	ts, ids := patchFixture(t, st)
	code, body := patchDo(t, ts.URL+"/scim/v2/Users/"+ids["alice"], entraDeactivation)
	if code != http.StatusOK {
		t.Fatalf("Entra deactivation PATCH = %d %v, want 200", code, body)
	}
	if got := members(t, st, "finance"); !slices.Equal(got, []string{"bob@acme.com"}) {
		t.Fatalf("finance after the deactivation = %v, want [bob@acme.com]", got)
	}
	u, _ := st.GetUser(t.Context(), testTenant, ids["alice"])
	if u.Active || u.Email != "alice@acme.com" || u.UserName != "alice@acme.com" {
		t.Fatalf("alice = %+v, want inactive with the work email and her userName", u)
	}
	// A value object that names unheld attributes, filtered or not, is ignored.
	code, _ = patchDo(t, ts.URL+"/scim/v2/Users/"+ids["bob"],
		patchOp(`{"op":"replace","value":{"phoneNumbers[type eq \"work\"].value":"+1","title":"x","active":false}}`))
	if code != http.StatusOK {
		t.Fatalf("value object with unheld keys = %d, want 200", code)
	}
	if got := members(t, st, "finance"); len(got) != 0 {
		t.Fatalf("finance after bob's deactivation = %v, want none", got)
	}
}

// Spec: §6.3.1 — malformed paths, and unsupported forms of paths on held
// attributes, are refused with invalidPath and change nothing.
func TestHandler_PatchRefusesMalformedAndHeldAttributeForms(t *testing.T) {
	t.Parallel()
	st := scim.NewMemory()
	ts, ids := patchFixture(t, st)
	user := ts.URL + "/scim/v2/Users/" + ids["alice"]
	group := ts.URL + "/scim/v2/Groups/" + ids["finance"]
	cases := []struct{ name, url, op string }{
		{"unpaired bracket on an unheld attribute", user, `{"op":"add","path":"phoneNumbers[type eq \"work\"","value":"1"}`},
		{"closing bracket alone", user, `{"op":"add","path":"phoneNumbers]","value":"1"}`},
		{"empty attribute name", user, `{"op":"add","path":"[type eq \"work\"].value","value":"1"}`},
		{"text after the filter", user, `{"op":"add","path":"phoneNumbers[type eq \"work\"]value","value":"1"}`},
		{"filter on active", user, `{"op":"replace","path":"active[value eq \"x\"]","value":false}`},
		{"sub-attribute of userName", user, `{"op":"replace","path":"userName.first","value":"x"}`},
		{"filter on externalId", user, `{"op":"replace","path":"externalId[value eq \"x\"]","value":"y"}`},
		{"members sub-attribute", group, `{"op":"remove","path":"members.value"}`},
		{"members compound filter", group, `{"op":"remove","path":"members[value eq \"x\" and display eq \"y\"]"}`},
		{"filter on displayName", group, `{"op":"replace","path":"displayName[value eq \"x\"]","value":"y"}`},
		{"replace on the member filter", group, `{"op":"replace","path":"members[value eq \"x\"]","value":[{"value":"x"}]}`},
	}
	for _, c := range cases {
		code, body := patchDo(t, c.url, patchOp(c.op))
		if code != http.StatusBadRequest || body["scimType"] != "invalidPath" {
			t.Errorf("%s: %d %v, want 400 invalidPath", c.name, code, body)
		}
	}
	if got := members(t, st, "finance"); !slices.Equal(got, []string{"alice@acme.com", "bob@acme.com"}) {
		t.Fatalf("refused requests changed finance: %v", got)
	}
}

// Spec: §6.3.1 — a value object two of whose keys name one attribute is
// refused with invalidSyntax, because the order in which they would apply is
// undefined. Before the fix the outcome depended on map iteration order.
func TestHandler_ValueObjectDuplicateKeysRefused(t *testing.T) {
	t.Parallel()
	st := scim.NewMemory()
	ts, ids := patchFixture(t, st)
	cases := []struct{ url, op string }{
		{"/scim/v2/Users/" + ids["alice"], `{"op":"replace","value":{"active":true,"ACTIVE":false}}`},
		{"/scim/v2/Users/" + ids["alice"], `{"op":"replace","value":{"userName":"a@acme.com","urn:ietf:params:scim:schemas:core:2.0:User:userName":"b@acme.com"}}`},
		{"/scim/v2/Groups/" + ids["finance"], `{"op":"replace","value":{"displayName":"a","DisplayName":"b"}}`},
	}
	for _, c := range cases {
		code, body := patchDo(t, ts.URL+c.url, patchOp(c.op))
		if code != http.StatusBadRequest || body["scimType"] != "invalidSyntax" {
			t.Errorf("%s: %d %v, want 400 invalidSyntax", c.op, code, body)
		}
	}
	u, _ := st.GetUser(t.Context(), testTenant, ids["alice"])
	if !u.Active || u.UserName != "alice@acme.com" {
		t.Fatalf("alice changed by refused requests: %+v", u)
	}
}

// Spec: §6.3.1 — a PUT that omits active keeps the stored value, so it never
// reactivates a user an earlier request deactivated. Before the fix the PUT
// stored active as true and the user regained its group grants.
func TestHandler_PutWithoutActiveKeepsStoredValue(t *testing.T) {
	t.Parallel()
	for name, open := range idStores() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := open(t)
			ts, ids := patchFixture(t, st)
			url := ts.URL + "/scim/v2/Users/" + ids["alice"]
			if code, _ := patchDo(t, url, patchOp(`{"op":"replace","path":"active","value":false}`)); code != http.StatusOK {
				t.Fatalf("deactivate: %d", code)
			}
			code, body := scimDo(t, http.MethodPut, url, map[string]any{"userName": "alice@acme.com", "externalId": "x-1"})
			if code != http.StatusOK || body["active"] != false || body["externalId"] != "x-1" {
				t.Fatalf("PUT without active: %d %v, want 200 with active false and the new externalId", code, body)
			}
			if got := members(t, st, "finance"); !slices.Equal(got, []string{"bob@acme.com"}) {
				t.Fatalf("finance after the PUT = %v, want [bob@acme.com]", got)
			}
			code, body = scimDo(t, http.MethodPut, url, map[string]any{"userName": "alice@acme.com", "active": true})
			if code != http.StatusOK || body["active"] != true {
				t.Fatalf("PUT with active true: %d %v", code, body)
			}
		})
	}
}

// dirState renders every user and group of the test tenant for comparison.
func dirState(t *testing.T, st scim.Store) string {
	t.Helper()
	users, _ := st.ListUsers(context.Background(), testTenant, scim.Filter{})
	groups, _ := st.ListGroups(context.Background(), testTenant, scim.Filter{})
	var lines []string
	for _, u := range users {
		lines = append(lines, "u "+u.ID+" "+u.UserName+" "+u.ExternalID+" "+strings.ToLower(strings.TrimSpace(boolString(u.Active))))
	}
	for _, g := range groups {
		ids := slices.Clone(g.MemberIDs)
		sort.Strings(ids)
		lines = append(lines, "g "+g.ID+" "+g.DisplayName+" "+strings.Join(ids, ","))
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func boolString(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// rawDo sends one SCIM request with a raw body and returns the status and
// the decoded body.
func rawDo(t *testing.T, method, url string, body []byte) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

// Spec: §6.3.1, §13.12 — when the store file cannot be written, every write
// (create, replace, patch, and delete of users and groups) is undone and
// answered with 500 and no SCIM error type. Before the fix the change stayed
// in memory until the next restart and the IdP was told 400 invalidValue.
func TestFileStore_FailedSaveUndoesEveryWrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "scim.json")
	fs, err := scim.LoadFileStore(path, testTenant)
	if err != nil {
		t.Fatalf("LoadFileStore: %v", err)
	}
	ts, ids := patchFixture(t, fs)
	before := dirState(t, fs)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	users, groups := ts.URL+"/scim/v2/Users", ts.URL+"/scim/v2/Groups"
	writes := []struct {
		name, method, url, body string
	}{
		{"create user", http.MethodPost, users, `{"userName":"dave@acme.com","active":true}`},
		{"replace user", http.MethodPut, users + "/" + ids["alice"], `{"userName":"alice2@acme.com","active":false}`},
		{"patch user", http.MethodPatch, users + "/" + ids["alice"], patchOp(`{"op":"replace","path":"active","value":false}`)},
		{"delete user", http.MethodDelete, users + "/" + ids["alice"], ``},
		{"create group", http.MethodPost, groups, `{"displayName":"ops"}`},
		{"replace group", http.MethodPut, groups + "/" + ids["finance"], `{"displayName":"finance","members":[]}`},
		{"patch group", http.MethodPatch, groups + "/" + ids["finance"], patchOp(`{"op":"add","path":"members","value":[{"value":"` + ids["carol"] + `"}]}`)},
		{"delete group", http.MethodDelete, groups + "/" + ids["finance"], ``},
	}
	for _, w := range writes {
		code, body := rawDo(t, w.method, w.url, []byte(w.body))
		if code != http.StatusInternalServerError {
			t.Errorf("%s: status %d %v, want 500", w.name, code, body)
		}
		if st, ok := body["scimType"]; ok {
			t.Errorf("%s: scimType %v, want none", w.name, st)
		}
		if detail, _ := body["detail"].(string); strings.Contains(detail, dir) {
			t.Errorf("%s: detail names the store file: %q", w.name, detail)
		}
		if got := dirState(t, fs); got != before {
			t.Errorf("%s: directory changed by a write that was not saved:\n%s\nwant:\n%s", w.name, got, before)
		}
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	reloaded, err := scim.LoadFileStore(path, testTenant)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := dirState(t, reloaded); got != before {
		t.Fatalf("store file differs from the directory:\n%s\nwant:\n%s", got, before)
	}
}

// Spec: §6.3.1, §13.12 — a request body larger than the receiver's limit is
// refused with 413 and a SCIM error that carries no error type, and nothing is
// stored. The default limit is 1 MiB. Before the fix the receiver read any
// body and stored the user.
func TestHandler_OversizedBodyRefused(t *testing.T) {
	t.Parallel()
	st := scim.NewMemory()
	ts := idServer(t, st)
	big := `{"userName":"` + strings.Repeat("a", 2<<20) + `@acme.com","active":true}`
	code, body := rawDo(t, http.MethodPost, ts.URL+"/scim/v2/Users", []byte(big))
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("2 MiB POST = %d %v, want 413", code, body)
	}
	if st, ok := body["scimType"]; ok || body["status"] != "413" {
		t.Errorf("413 body = %v, want a SCIM error with status 413 and no scimType (%v)", body, st)
	}
	if users, _ := st.ListUsers(t.Context(), testTenant, scim.Filter{}); len(users) != 0 {
		t.Fatalf("oversized POST stored %d users", len(users))
	}
}

// Spec: §6.3.1, §13.12 — a handler's configured limit applies to POST, PUT,
// and PATCH alike, and a body within it is served.
func TestHandler_ConfiguredBodyLimit(t *testing.T) {
	t.Parallel()
	st := scim.NewMemory()
	ts := httptest.NewServer(&scim.Handler{Store: st, Tokens: map[string]string{"tok": testTenant}, MaxBodyBytes: 512})
	t.Cleanup(ts.Close)
	code, user := rawDo(t, http.MethodPost, ts.URL+"/scim/v2/Users", []byte(`{"userName":"alice@acme.com","active":true}`))
	if code != http.StatusCreated {
		t.Fatalf("small POST = %d", code)
	}
	pad := strings.Repeat("x", 600)
	for _, c := range []struct{ method, url, body string }{
		{http.MethodPost, ts.URL + "/scim/v2/Groups", `{"displayName":"` + pad + `"}`},
		{http.MethodPut, ts.URL + "/scim/v2/Users/" + user["id"].(string), `{"userName":"` + pad + `"}`},
		{http.MethodPatch, ts.URL + "/scim/v2/Users/" + user["id"].(string), patchOp(`{"op":"replace","path":"userName","value":"` + pad + `"}`)},
	} {
		if code, body := rawDo(t, c.method, c.url, []byte(c.body)); code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s %s with a 600-byte body = %d %v, want 413", c.method, c.url, code, body)
		}
	}
	if u, _ := st.GetUser(t.Context(), testTenant, user["id"].(string)); u.UserName != "alice@acme.com" {
		t.Fatalf("refused requests changed alice: %+v", u)
	}
}
