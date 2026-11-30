package main

import (
	"encoding/base64"
	"strings"
	"testing"
)

// Spec: §4.6, §7.7 — the identity `podium login` prints marks an email that
// the ID token does not mark verified, because the registry records only a
// verified email for users: and SCIM matching. A verified email is printed
// unmarked.
func TestDecodeIdentity_MarksUnverifiedEmail(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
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
