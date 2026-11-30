package scim_test

import (
	"net/http"
	"testing"

	"github.com/lennylabs/podium/pkg/scim"
)

// Spec: §6.3.1 — two value-object keys name one attribute when the path
// parsing of a path gives them one attribute, so `emails` together with
// `emails[type eq "work"].value` is refused with invalidSyntax and changes
// nothing. Before the fix only the raw key was compared, and the email that
// one request stored depended on map iteration order.
func TestHandler_ValueObjectPathFormsOfOneAttributeRefused(t *testing.T) {
	t.Parallel()
	st := scim.NewMemory()
	ts, ids := patchFixture(t, st)
	for _, obj := range []string{
		`{"emails":[{"value":"one@acme.com","primary":true}],"emails[type eq \"work\"].value":"two@acme.com"}`,
		`{"emails[type eq \"work\"].value":"one@acme.com","EMAILS.value":"two@acme.com"}`,
	} {
		code, body := patchDo(t, ts.URL+"/scim/v2/Users/"+ids["alice"], patchOp(`{"op":"replace","value":`+obj+`}`))
		if code != http.StatusBadRequest || body["scimType"] != "invalidSyntax" {
			t.Errorf("value object %s: %d %v, want 400 invalidSyntax", obj, code, body)
		}
	}
	if u, _ := st.GetUser(t.Context(), testTenant, ids["alice"]); u.Email != "" {
		t.Fatalf("alice's email = %q after refused requests, want empty", u.Email)
	}
}
