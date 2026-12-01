package scim_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"testing"

	"github.com/lennylabs/podium/pkg/scim"
)

// patchDo sends a raw PATCH body with the test bearer token and returns the
// status and the decoded response.
func patchDo(t *testing.T, url, body string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPatch, url, bytes.NewReader([]byte(body)))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer tok")
	req.Header.Set("Content-Type", "application/scim+json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("PATCH %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	return resp.StatusCode, out
}

func patchOp(ops string) string {
	return `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[` + ops + `]}`
}

func members(t *testing.T, st scim.Store, group string) []string {
	t.Helper()
	got, err := st.MembersOf(t.Context(), testTenant, group)
	if err != nil {
		t.Fatalf("MembersOf(%s): %v", group, err)
	}
	sort.Strings(got)
	return got
}

// patchFixture creates alice, bob, and carol and a finance group holding
// alice and bob, on the given store, and returns the server and the ids.
func patchFixture(t *testing.T, st scim.Store) (*httptest.Server, map[string]string) {
	t.Helper()
	ts := idServer(t, st)
	ids := map[string]string{}
	for _, name := range []string{"alice", "bob", "carol"} {
		code, body := scimDo(t, http.MethodPost, ts.URL+"/scim/v2/Users",
			map[string]any{"userName": name + "@acme.com", "active": true})
		if code != http.StatusCreated {
			t.Fatalf("create %s: %d", name, code)
		}
		ids[name] = body["id"].(string)
	}
	code, body := scimDo(t, http.MethodPost, ts.URL+"/scim/v2/Groups", map[string]any{
		"displayName": "finance",
		"members":     []map[string]string{{"value": ids["alice"]}, {"value": ids["bob"]}},
	})
	if code != http.StatusCreated {
		t.Fatalf("create finance: %d", code)
	}
	ids["finance"] = body["id"].(string)
	return ts, ids
}

// Spec: §6.3.1 — PATCH /scim/v2/Groups/{id} applies the member operations
// Okta and Entra ID send. Before the fix every PATCH answered 405, so a
// member the IdP removed kept the group's layer grants.
func TestHandler_PatchGroupMembers(t *testing.T) {
	t.Parallel()
	for name, open := range idStores() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := open(t)
			ts, ids := patchFixture(t, st)
			url := ts.URL + "/scim/v2/Groups/" + ids["finance"]
			steps := []struct {
				name, body string
				want       []string
			}{
				{"okta remove by member filter",
					patchOp(`{"op":"remove","path":"members[value eq \"` + ids["alice"] + `\"]"}`),
					[]string{"bob@acme.com"}},
				{"entra Add with a value list",
					patchOp(`{"op":"Add","path":"members","value":[{"value":"` + ids["carol"] + `"},{"value":"` + ids["bob"] + `"}]}`),
					[]string{"bob@acme.com", "carol@acme.com"}},
				{"entra Remove with a value list",
					patchOp(`{"op":"Remove","path":"members","value":[{"value":"` + ids["bob"] + `"}]}`),
					[]string{"carol@acme.com"}},
				{"remove of a member the group does not hold",
					patchOp(`{"op":"remove","path":"members[value eq \"` + ids["alice"] + `\"]"}`),
					[]string{"carol@acme.com"}},
				{"replace the member list",
					patchOp(`{"op":"replace","path":"members","value":[{"value":"` + ids["alice"] + `"},{"value":"` + ids["alice"] + `"}]}`),
					[]string{"alice@acme.com"}},
				{"okta replace without a path keeps members and renames",
					patchOp(`{"op":"replace","value":{"id":"` + ids["finance"] + `","displayName":"finance"}}`),
					[]string{"alice@acme.com"}},
				{"add without a path merges members",
					patchOp(`{"op":"add","value":{"members":[{"value":"` + ids["bob"] + `"}]}}`),
					[]string{"alice@acme.com", "bob@acme.com"}},
				{"replace without a path sets members",
					patchOp(`{"op":"replace","value":{"members":[{"value":"` + ids["carol"] + `"}]}}`),
					[]string{"carol@acme.com"}},
				{"single member object and an ignored attribute",
					patchOp(`{"op":"add","path":"members","value":{"value":"` + ids["bob"] + `"}},{"op":"replace","path":"externalId","value":"x"}`),
					[]string{"bob@acme.com", "carol@acme.com"}},
				{"remove every member",
					patchOp(`{"op":"remove","path":"members"}`),
					[]string{}},
			}
			for _, s := range steps {
				code, body := patchDo(t, url, s.body)
				if code != http.StatusOK {
					t.Fatalf("%s: %d %v", s.name, code, body)
				}
				if got := members(t, st, "finance"); !slices.Equal(got, s.want) {
					t.Fatalf("%s: MembersOf(finance) = %v, want %v", s.name, got, s.want)
				}
			}
			code, body := patchDo(t, url, patchOp(`{"op":"replace","path":"urn:ietf:params:scim:schemas:core:2.0:Group:displayName","value":"payroll"}`))
			if code != http.StatusOK || body["displayName"] != "payroll" {
				t.Fatalf("rename by qualified path: %d %v", code, body)
			}
		})
	}
}

// Spec: §6.3.1 — the group expansion returns only active members, and
// PATCH /scim/v2/Users/{id} sets active in the forms Okta (a value object
// with a boolean) and Entra ID (a path with the string "False") send. Before
// the fix a user deactivated by PUT kept every group grant, and a PATCH
// deactivation answered 405.
func TestHandler_DeactivatedUserLeavesGroupExpansion(t *testing.T) {
	t.Parallel()
	for name, open := range idStores() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := open(t)
			ts, ids := patchFixture(t, st)
			code, _ := scimDo(t, http.MethodPut, ts.URL+"/scim/v2/Users/"+ids["alice"],
				map[string]any{"userName": "alice@acme.com", "active": false})
			if code != http.StatusOK {
				t.Fatalf("PUT alice inactive: %d", code)
			}
			if got := members(t, st, "finance"); !slices.Equal(got, []string{"bob@acme.com"}) {
				t.Fatalf("after PUT active=false: MembersOf(finance) = %v, want [bob@acme.com]", got)
			}
			code, body := patchDo(t, ts.URL+"/scim/v2/Users/"+ids["bob"], patchOp(`{"op":"replace","value":{"active":false}}`))
			if code != http.StatusOK || body["active"] != false {
				t.Fatalf("okta deactivate bob: %d %v", code, body)
			}
			if got := members(t, st, "finance"); len(got) != 0 {
				t.Fatalf("after PATCH deactivation: MembersOf(finance) = %v, want none", got)
			}
			code, body = patchDo(t, ts.URL+"/scim/v2/Users/"+ids["alice"], patchOp(`{"op":"Replace","path":"active","value":"True"}`))
			if code != http.StatusOK || body["active"] != true {
				t.Fatalf("entra reactivate alice: %d %v", code, body)
			}
			code, _ = patchDo(t, ts.URL+"/scim/v2/Users/"+ids["alice"], patchOp(`{"op":"Replace","path":"active","value":"False"},{"op":"Replace","path":"active","value":"TRUE"}`))
			if code != http.StatusOK {
				t.Fatalf("entra string forms: %d", code)
			}
			if got := members(t, st, "finance"); !slices.Equal(got, []string{"alice@acme.com"}) {
				t.Fatalf("after reactivation: MembersOf(finance) = %v, want [alice@acme.com]", got)
			}
			code, _ = patchDo(t, ts.URL+"/scim/v2/Users/"+ids["alice"], patchOp(`{"op":"remove","path":"active"}`))
			if code != http.StatusOK {
				t.Fatalf("remove active: %d", code)
			}
			if got := members(t, st, "finance"); len(got) != 0 {
				t.Fatalf("after remove of active: MembersOf(finance) = %v, want none", got)
			}
		})
	}
}

// Spec: §6.3.1 — a creation or replacement that omits active stores it as
// true, so a push that never names active keeps the user's group grants.
func TestHandler_OmittedActiveIsTrue(t *testing.T) {
	t.Parallel()
	st := scim.NewMemory()
	ts := idServer(t, st)
	code, user := scimDo(t, http.MethodPost, ts.URL+"/scim/v2/Users", map[string]any{"userName": "dave@acme.com"})
	if code != http.StatusCreated || user["active"] != true {
		t.Fatalf("create without active: %d %v, want active true", code, user)
	}
	code, user = scimDo(t, http.MethodPut, ts.URL+"/scim/v2/Users/"+user["id"].(string), map[string]any{"userName": "dave@acme.com"})
	if code != http.StatusOK || user["active"] != true {
		t.Fatalf("replace without active: %d %v, want active true", code, user)
	}
	_, _ = scimDo(t, http.MethodPost, ts.URL+"/scim/v2/Groups", map[string]any{
		"displayName": "ops", "members": []map[string]string{{"value": user["id"].(string)}},
	})
	if got := members(t, st, "ops"); !slices.Equal(got, []string{"dave@acme.com"}) {
		t.Fatalf("MembersOf(ops) = %v, want [dave@acme.com]", got)
	}
}

// Spec: §6.3.1 — PATCH on a user sets userName, externalId, and the email in
// the path forms IdPs send, and ignores attributes the directory does not
// hold.
func TestHandler_PatchUserAttributes(t *testing.T) {
	t.Parallel()
	st := scim.NewMemory()
	ts, ids := patchFixture(t, st)
	url := ts.URL + "/scim/v2/Users/" + ids["carol"]
	code, body := patchDo(t, url, patchOp(
		`{"op":"replace","path":"urn:ietf:params:scim:schemas:core:2.0:User:userName","value":"carol.r@acme.com"},`+
			`{"op":"add","path":"externalId","value":"ext-9"},`+
			`{"op":"Replace","path":"emails[type eq \"work\"].value","value":"carol.r@acme.com"},`+
			`{"op":"Add","path":"name.givenName","value":"Carol"},`+
			`{"op":"Add","path":"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User:department","value":"Finance"}`))
	if code != http.StatusOK {
		t.Fatalf("patch carol: %d %v", code, body)
	}
	u, err := st.GetUser(t.Context(), testTenant, ids["carol"])
	if err != nil {
		t.Fatalf("GetUser: %v", err)
	}
	if u.UserName != "carol.r@acme.com" || u.ExternalID != "ext-9" || u.Email != "carol.r@acme.com" || !u.Active {
		t.Fatalf("carol = %+v", u)
	}
	code, _ = patchDo(t, url, patchOp(`{"op":"replace","value":{"emails":[{"value":"a@acme.com"},{"value":"c@acme.com","primary":true}],"externalId":"ext-10"}}`))
	if code != http.StatusOK {
		t.Fatalf("patch value object: %d", code)
	}
	if u, _ = st.GetUser(t.Context(), testTenant, ids["carol"]); u.Email != "c@acme.com" || u.ExternalID != "ext-10" {
		t.Fatalf("after value object: %+v", u)
	}
	code, _ = patchDo(t, url, patchOp(`{"op":"add","path":"emails","value":{"value":"d@acme.com"}}`))
	if code != http.StatusOK {
		t.Fatalf("patch emails object: %d", code)
	}
	if u, _ = st.GetUser(t.Context(), testTenant, ids["carol"]); u.Email != "d@acme.com" {
		t.Fatalf("after emails object: %+v", u)
	}
	code, _ = patchDo(t, url, patchOp(`{"op":"remove","path":"externalId"},{"op":"remove","path":"emails"}`))
	if code != http.StatusOK {
		t.Fatalf("patch removals: %d", code)
	}
	if u, _ = st.GetUser(t.Context(), testTenant, ids["carol"]); u.Email != "" || u.ExternalID != "" {
		t.Fatalf("after removals: %+v", u)
	}
}

// Spec: §6.3.1 — the receiver refuses a malformed or unsupported PATCH with
// HTTP 400 and the SCIM error type the spec names, a PATCH that breaks the
// required-attribute or uniqueness rule like a PUT, and a PATCH of a missing
// resource with 404. A refused request changes nothing, including the
// operations before the one that failed.
func TestHandler_PatchRefusals(t *testing.T) {
	t.Parallel()
	st := scim.NewMemory()
	ts, ids := patchFixture(t, st)
	_, _ = scimDo(t, http.MethodPost, ts.URL+"/scim/v2/Groups", map[string]any{"displayName": "payroll"})
	group := ts.URL + "/scim/v2/Groups/" + ids["finance"]
	user := ts.URL + "/scim/v2/Users/" + ids["alice"]
	cases := []struct {
		name, url, body string
		status          int
		scimType        string
	}{
		{"body does not parse", group, `{`, 400, "invalidSyntax"},
		{"no operation", group, patchOp(``), 400, "invalidSyntax"},
		{"unknown op", group, patchOp(`{"op":"move","path":"members"}`), 400, "invalidSyntax"},
		{"group remove without a path", group, patchOp(`{"op":"remove"}`), 400, "noTarget"},
		{"user remove without a path", user, patchOp(`{"op":"remove"}`), 400, "noTarget"},
		{"add on the member filter", group, patchOp(`{"op":"add","path":"members[value eq \"x\"]","value":[{"value":"x"}]}`), 400, "invalidPath"},
		{"other group filter", group, patchOp(`{"op":"remove","path":"members[display eq \"x\"]"}`), 400, "invalidPath"},
		{"filter on a held user attribute", user, patchOp(`{"op":"replace","path":"userName[value eq \"x\"]","value":"x"}`), 400, "invalidPath"},
		{"remove displayName", group, patchOp(`{"op":"remove","path":"displayName"}`), 400, "invalidValue"},
		{"remove userName", user, patchOp(`{"op":"remove","path":"userName"}`), 400, "invalidValue"},
		{"active not a boolean", user, patchOp(`{"op":"replace","path":"active","value":"maybe"}`), 400, "invalidValue"},
		{"userName not a string", user, patchOp(`{"op":"replace","path":"userName","value":7}`), 400, "invalidValue"},
		{"externalId not a string", user, patchOp(`{"op":"replace","path":"externalId","value":7}`), 400, "invalidValue"},
		{"email value not a string", user, patchOp(`{"op":"replace","path":"emails[type eq \"work\"].value","value":7}`), 400, "invalidValue"},
		{"emails not a list", user, patchOp(`{"op":"replace","path":"emails","value":7}`), 400, "invalidValue"},
		{"displayName not a string", group, patchOp(`{"op":"replace","path":"displayName","value":["x"]}`), 400, "invalidValue"},
		{"value object not an object", group, patchOp(`{"op":"replace","value":"x"}`), 400, "invalidValue"},
		{"user value object not an object", user, patchOp(`{"op":"replace","value":[1]}`), 400, "invalidValue"},
		{"value object displayName not a string", group, patchOp(`{"op":"replace","value":{"displayName":1}}`), 400, "invalidValue"},
		{"value object members not a list", group, patchOp(`{"op":"add","value":{"members":"x"}}`), 400, "invalidValue"},
		{"members not a list", group, patchOp(`{"op":"add","path":"members","value":"x"}`), 400, "invalidValue"},
		{"member without a value", group, patchOp(`{"op":"add","path":"members","value":[{"display":"x"}]}`), 400, "invalidValue"},
		{"empty userName", user, patchOp(`{"op":"replace","path":"userName","value":""}`), 400, "invalidValue"},
		{"duplicate displayName", group, patchOp(`{"op":"replace","path":"displayName","value":"payroll"}`), 409, "uniqueness"},
		{"duplicate userName", user, patchOp(`{"op":"replace","value":{"userName":"bob@acme.com"}}`), 409, "uniqueness"},
		{"later op fails", group, patchOp(`{"op":"remove","path":"members"},{"op":"move"}`), 400, "invalidSyntax"},
		{"later op refused after a valid one", group, patchOp(`{"op":"remove","path":"members"},{"op":"remove","path":"displayName"}`), 400, "invalidValue"},
		{"missing group", ts.URL + "/scim/v2/Groups/g-missing", patchOp(`{"op":"remove","path":"members"}`), 404, ""},
		{"missing user", ts.URL + "/scim/v2/Users/u-missing", patchOp(`{"op":"replace","path":"active","value":false}`), 404, ""},
	}
	for _, c := range cases {
		code, body := patchDo(t, c.url, c.body)
		if code != c.status || (c.scimType != "" && body["scimType"] != c.scimType) {
			t.Errorf("%s: %d %v, want %d %s", c.name, code, body, c.status, c.scimType)
		}
	}
	if got := members(t, st, "finance"); !slices.Equal(got, []string{"alice@acme.com", "bob@acme.com"}) {
		t.Fatalf("refused requests changed finance: %v", got)
	}
	if u, _ := st.GetUser(t.Context(), testTenant, ids["alice"]); u.UserName != "alice@acme.com" || !u.Active {
		t.Fatalf("refused requests changed alice: %+v", u)
	}
}

// Spec: §6.3.1 — a request's operations apply inside one store write, so
// concurrent PATCH requests on one group keep every change. Run with -race.
func TestHandler_ConcurrentPatchesKeepEveryMember(t *testing.T) {
	t.Parallel()
	st := scim.NewMemory()
	ts, ids := patchFixture(t, st)
	const n = 24
	userIDs := make([]string, n)
	for i := range n {
		u, err := st.CreateUser(context.Background(), testTenant, scim.User{UserName: fmt.Sprintf("u%d@acme.com", i), Active: true})
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		userIDs[i] = u.ID
	}
	url := ts.URL + "/scim/v2/Groups/" + ids["finance"]
	codes := make(chan int, n)
	var wg sync.WaitGroup
	for _, id := range userIDs {
		wg.Go(func() {
			req, _ := http.NewRequest(http.MethodPatch, url, bytes.NewReader([]byte(
				patchOp(`{"op":"add","path":"members","value":[{"value":"`+id+`"}]}`))))
			req.Header.Set("Authorization", "Bearer tok")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				codes <- -1
				return
			}
			_ = resp.Body.Close()
			codes <- resp.StatusCode
		})
	}
	wg.Wait()
	close(codes)
	for c := range codes {
		if c != http.StatusOK {
			t.Fatalf("concurrent PATCH answered %d", c)
		}
	}
	if got := members(t, st, "finance"); len(got) != n+2 {
		t.Fatalf("finance holds %d members after %d concurrent adds, want %d", len(got), n, n+2)
	}
}

// Spec: §6.3.1, §13.12 — a file-backed PATCH that cannot persist reports the
// failure rather than answering success.
func TestFileStore_PatchReportsSaveFailure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fs, err := scim.LoadFileStore(filepath.Join(dir, "scim.json"), testTenant)
	if err != nil {
		t.Fatalf("LoadFileStore: %v", err)
	}
	u, err := fs.CreateUser(t.Context(), testTenant, scim.User{UserName: "alice", Active: true})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	g, err := fs.CreateGroup(t.Context(), testTenant, scim.Group{DisplayName: "eng"})
	if err != nil {
		t.Fatalf("create group: %v", err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	deactivate := func(u scim.User) (scim.User, error) { u.Active = false; return u, nil }
	if _, err := fs.PatchUser(t.Context(), testTenant, u.ID, deactivate); err == nil {
		t.Error("PatchUser on an unwritable directory reported success")
	}
	keep := func(g scim.Group) (scim.Group, error) { return g, nil }
	if _, err := fs.PatchGroup(t.Context(), testTenant, g.ID, keep); err == nil {
		t.Error("PatchGroup on an unwritable directory reported success")
	}
	if _, err := fs.PatchUser(t.Context(), testTenant, "u-missing", deactivate); err == nil {
		t.Error("PatchUser of a missing user reported success")
	}
	if _, err := fs.PatchGroup(t.Context(), testTenant, "g-missing", keep); err == nil {
		t.Error("PatchGroup of a missing group reported success")
	}
}
