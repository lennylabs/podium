package main

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/identity"
)

// Spec: §4.6, §7.7 — the identity `podium login` prints marks an email that
// the ID token does not mark verified, because the registry records only a
// verified email for users: and SCIM matching. A verified email is printed
// unmarked.
func TestDecodeIdentity_MarksUnverifiedEmail(t *testing.T) {
	token := func(payload string) string {
		return "header." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".sig"
	}
	cases := []struct {
		name    string
		payload string
		want    string
		notWant string
	}{
		{"verified", `{"sub":"alice","email":"alice@acme.com","email_verified":true}`, "email=alice@acme.com", "(unverified)"},
		{"verified string", `{"sub":"alice","email":"alice@acme.com","email_verified":"true"}`, "email=alice@acme.com", "(unverified)"},
		{"false", `{"sub":"alice","email":"alice@acme.com","email_verified":false}`, "email=alice@acme.com (unverified)", ""},
		{"absent", `{"sub":"alice","email":"alice@acme.com"}`, "email=alice@acme.com (unverified)", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := decodeIdentity(token(tc.payload))
			if !strings.Contains(got, tc.want) {
				t.Errorf("decodeIdentity = %q, want it to contain %q", got, tc.want)
			}
			if tc.notWant != "" && strings.Contains(got, tc.notWant) {
				t.Errorf("decodeIdentity = %q, want no %q", got, tc.notWant)
			}
		})
	}
}

// Spec: §4.6 — `podium login` marks an email unverified exactly when
// identity.EmailVerified, the predicate the registry's verifiers apply,
// reports the email_verified value unverified.
func TestDecodeIdentity_AgreesWithEmailVerified(t *testing.T) {
	for _, raw := range []string{`true`, `false`, `"true"`, `"True"`, `"false"`, `1`, `null`, `{}`} {
		payload := `{"sub":"alice","email":"alice@acme.com","email_verified":` + raw + `}`
		token := "header." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".sig"
		var v any
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			t.Fatal(err)
		}
		marked := strings.Contains(decodeIdentity(token), "(unverified)")
		if marked == identity.EmailVerified(v) {
			t.Errorf("email_verified %s: marked unverified = %v, identity.EmailVerified = %v", raw, marked, identity.EmailVerified(v))
		}
	}
}
