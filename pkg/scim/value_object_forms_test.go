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

// Spec: §6.3.1 — only keys that name an attribute the directory holds are
// compared for duplicates. Keys naming one attribute the directory ignores,
// such as name.givenName with name.familyName or several phoneNumbers
// filters, are ignored together, so a deactivation in the same value object
// applies. Before the fix the request was refused with invalidSyntax and the
// user stayed active.
func TestHandler_ValueObjectIgnoredAttributesNotRefused(t *testing.T) {
	t.Parallel()
	st := scim.NewMemory()
	ts, ids := patchFixture(t, st)
	for _, obj := range []string{
		`{"active":false,"name.givenName":"Alice","name.familyName":"Smith"}`,
		`{"active":false,"phoneNumbers[type eq \"work\"].value":"1","phoneNumbers[type eq \"mobile\"].value":"2"}`,
	} {
		code, body := patchDo(t, ts.URL+"/scim/v2/Users/"+ids["alice"], patchOp(`{"op":"replace","value":`+obj+`}`))
		if code != http.StatusOK || body["active"] != false {
			t.Errorf("value object %s: %d %v, want 200 with active false", obj, code, body)
		}
	}
	if u, _ := st.GetUser(t.Context(), testTenant, ids["alice"]); u.Active {
		t.Fatal("alice is still active after the deactivation")
	}
}
