package scim_test

import (
	"net/http"
	"net/url"
	"testing"
)

// Spec: §6.3.1 — the userName list filter and the userName uniqueness check
// compare under one fold, Unicode simple case folding, so an identity
// provider that looks a user up before creating it finds the user the
// uniqueness check would report. Before the fix the filter lowercased while
// uniqueness used simple folding: "ſam" collided with "sam" but a lookup of
// "sam" found nothing, and "İx" and "ix" were two users that one lookup of
// "ix" returned together.
func TestHandler_UserNameFilterAndUniquenessShareOneFold(t *testing.T) {
	t.Parallel()
	for name, open := range idStores() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ts := idServer(t, open(t))
			users := ts.URL + "/scim/v2/Users"
			count := func(filter string) int {
				code, body := scimDo(t, http.MethodGet, users+"?filter="+url.QueryEscape(filter), nil)
				if code != http.StatusOK {
					t.Fatalf("GET %s: %d", filter, code)
				}
				return int(body["totalResults"].(float64))
			}
			if code, _ := scimDo(t, http.MethodPost, users, map[string]any{"userName": "ſam@acme.com"}); code != http.StatusCreated {
				t.Fatalf("create ſam: %d", code)
			}
			if n := count(`userName eq "sam@acme.com"`); n != 1 {
				t.Errorf(`filter userName eq "sam@acme.com" after creating "ſam@acme.com" = %d users, want 1`, n)
			}
			if code, _ := scimDo(t, http.MethodPost, users, map[string]any{"userName": "sam@acme.com"}); code != http.StatusConflict {
				t.Errorf("create sam after ſam = %d, want 409", code)
			}
			for _, u := range []string{"İx@acme.com", "ix@acme.com"} {
				if code, _ := scimDo(t, http.MethodPost, users, map[string]any{"userName": u}); code != http.StatusCreated {
					t.Fatalf("create %s: %d, want 201 (İ folds only to itself)", u, code)
				}
			}
			if n := count(`userName eq "ix@acme.com"`); n != 1 {
				t.Errorf(`filter userName eq "ix@acme.com" = %d users, want 1`, n)
			}
			if n := count(`userName sw "SAM"`); n != 1 {
				t.Errorf(`filter userName sw "SAM" = %d users, want 1`, n)
			}
		})
	}
}
