package scim_test

import (
	"net/http"
	"testing"

	"github.com/lennylabs/podium/pkg/scim"
)

// Spec: §6.3.1 — a userName, displayName, externalId, or email that holds a
// control character (U+0000 included) is refused with 400 invalidValue on
// every metadata store. Before the fix the memory and SQLite stores stored
// it, and Postgres answered 500, which an identity provider retries forever.
func TestHandler_ControlCharactersRefused(t *testing.T) {
	t.Parallel()
	for name, open := range idStores() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := open(t)
			ts, ids := patchFixture(t, st)
			users, groups := ts.URL+"/scim/v2/Users", ts.URL+"/scim/v2/Groups"
			for _, c := range []struct {
				name, method, url string
				body              map[string]any
			}{
				{"NUL in userName", http.MethodPost, users, map[string]any{"userName": "dave\x00@acme.com"}},
				{"tab in userName", http.MethodPost, users, map[string]any{"userName": "dave\t@acme.com"}},
				{"NUL in externalId", http.MethodPost, users, map[string]any{"userName": "dave@acme.com", "externalId": "x\x00"}},
				{"NUL in email", http.MethodPost, users, map[string]any{"userName": "dave@acme.com", "emails": []map[string]any{{"value": "d\x00@acme.com"}}}},
				{"BEL in displayName", http.MethodPost, groups, map[string]any{"displayName": "ops\a"}},
				{"PUT userName with DEL", http.MethodPut, users + "/" + ids["alice"], map[string]any{"userName": "alice\x7f@acme.com"}},
				{"PUT displayName with NUL", http.MethodPut, groups + "/" + ids["finance"], map[string]any{"displayName": "fin\x00ance"}},
			} {
				code, body := scimDo(t, c.method, c.url, c.body)
				if code != http.StatusBadRequest || body["scimType"] != "invalidValue" {
					t.Errorf("%s: %d %v, want 400 invalidValue", c.name, code, body)
				}
			}
			code, body := patchDo(t, users+"/"+ids["bob"], patchOp(`{"op":"replace","path":"userName","value":"bob\u0000@acme.com"}`))
			if code != http.StatusBadRequest || body["scimType"] != "invalidValue" {
				t.Errorf("PATCH userName with NUL: %d %v, want 400 invalidValue", code, body)
			}
			list, _ := st.ListUsers(t.Context(), testTenant, scim.Filter{})
			if len(list) != 3 {
				t.Errorf("directory holds %d users after refused writes, want 3", len(list))
			}
		})
	}
}
