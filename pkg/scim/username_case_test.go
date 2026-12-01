package scim_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/scim"
)

// Spec: §6.3.1 — RFC 7643 declares userName with caseExact false, so the
// uniqueness check ignores letter case: a POST, or a PUT of another user,
// whose userName differs from a stored one only in case answers 409
// uniqueness. displayName stays exact. Before the fix both POSTs were
// answered 201.
func TestHandler_UserNameUniquenessIgnoresCase(t *testing.T) {
	t.Parallel()
	for name, open := range idStores() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := open(t)
			ts := idServer(t, st)
			code, _ := scimDo(t, http.MethodPost, ts.URL+"/scim/v2/Users",
				map[string]any{"userName": "Alice@acme.com", "active": true})
			if code != http.StatusCreated {
				t.Fatalf("create Alice: %d", code)
			}
			code, body := scimDo(t, http.MethodPost, ts.URL+"/scim/v2/Users",
				map[string]any{"userName": "alice@ACME.com", "active": true})
			if code != http.StatusConflict || body["scimType"] != "uniqueness" {
				t.Fatalf("create alice@ACME.com: %d %v, want 409 uniqueness", code, body)
			}
			_, bob := scimDo(t, http.MethodPost, ts.URL+"/scim/v2/Users",
				map[string]any{"userName": "bob@acme.com", "active": true})
			code, body = scimDo(t, http.MethodPut, ts.URL+"/scim/v2/Users/"+bob["id"].(string),
				map[string]any{"userName": "ALICE@acme.com", "active": true})
			if code != http.StatusConflict || body["scimType"] != "uniqueness" {
				t.Fatalf("PUT bob as ALICE@acme.com: %d %v, want 409 uniqueness", code, body)
			}
			// A user may change the case of its own userName.
			code, _ = scimDo(t, http.MethodPut, ts.URL+"/scim/v2/Users/"+bob["id"].(string),
				map[string]any{"userName": "Bob@acme.com", "active": true})
			if code != http.StatusOK {
				t.Fatalf("PUT bob as Bob@acme.com: %d, want 200", code)
			}
			// A userName list filter finds the user in any letter case.
			for _, q := range []string{`userName eq "ALICE@acme.com"`, `userName sw "aLiCe"`, `userName co "ACME"`} {
				users, err := st.ListUsers(t.Context(), testTenant, scim.Filter{
					Attribute: "userName", Operator: strings.Fields(q)[1], Value: strings.Trim(strings.Fields(q)[2], `"`),
				})
				if err != nil || len(users) == 0 {
					t.Errorf("filter %s found %d users (%v), want the stored user", q, len(users), err)
				}
			}
			// displayName stays case-exact.
			for _, dn := range []string{"Finance", "finance"} {
				if code, _ := scimDo(t, http.MethodPost, ts.URL+"/scim/v2/Groups", map[string]any{"displayName": dn}); code != http.StatusCreated {
					t.Fatalf("create group %s: %d, want 201", dn, code)
				}
			}
		})
	}
}
