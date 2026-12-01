package e2e

// End-to-end coverage for the §4.6 verified email through the spawned registry
// under injected-session-token: a token whose email claim names alice but is
// not marked verified reaches neither alice's users: layer nor the group layer
// the SCIM directory grants alice, and PODIUM_ACCEPT_UNVERIFIED_EMAIL restores
// the match. The opt-out is read by the boot sequence inside the binary, so a
// package test cannot reach it.

import (
	"net/http"
	"testing"
)

// verifiedEmailSpec is a registry with alice's users: layer and a finance
// layer whose SCIM membership lists alice by email.
func verifiedEmailSpec(extraEnv ...string) authServerSpec {
	return authServerSpec{
		SCIMToken: "verified-email-scim",
		SCIMUsers: map[string][]string{"alice@acme.com": {"finance"}},
		ExtraEnv:  extraEnv,
		Layers: []authLayer{
			{
				ID:         "alice-only",
				Files:      map[string]string{"alice/notes/ARTIFACT.md": authAgent("alice notes")},
				Visibility: authVisibility{Users: []string{"alice@acme.com"}},
			},
			{
				ID:         "finance",
				Files:      map[string]string{"finance/ledger/ARTIFACT.md": authAgent("finance ledger")},
				Visibility: authVisibility{Groups: []string{"finance"}},
			},
		},
	}
}

// Spec: §4.6, §6.3.2 — an unverified email claim matches no users: entry and
// no SCIM member name, and a verified one matches both.
func TestAuthVerifiedEmail_UnverifiedEmailMatchesNothing(t *testing.T) {
	t.Parallel()
	srv := startAuthServer(t, verifiedEmailSpec())

	mallory := srv.token(authIdentity{Sub: "auth0|mallory", Email: "alice@acme.com", UnverifiedEmail: true})
	alice := srv.token(authIdentity{Sub: "auth0|alice", Email: "alice@acme.com"})
	for _, id := range []string{"alice/notes", "finance/ledger"} {
		if st := srv.loadStatus(id, mallory); st != http.StatusNotFound {
			t.Errorf("unverified email load %s = %d, want 404\nlog:\n%s", id, st, srv.log())
		}
		if st := srv.loadStatus(id, alice); st != http.StatusOK {
			t.Errorf("verified email load %s = %d, want 200\nlog:\n%s", id, st, srv.log())
		}
	}
}

// Spec: §13.12 — PODIUM_ACCEPT_UNVERIFIED_EMAIL=true makes the registry record
// the email claim whatever email_verified holds.
func TestAuthVerifiedEmail_AcceptUnverifiedEmail(t *testing.T) {
	t.Parallel()
	srv := startAuthServer(t, verifiedEmailSpec("PODIUM_ACCEPT_UNVERIFIED_EMAIL=true"))

	unverified := srv.token(authIdentity{Sub: "auth0|alice", Email: "alice@acme.com", UnverifiedEmail: true})
	for _, id := range []string{"alice/notes", "finance/ledger"} {
		if st := srv.loadStatus(id, unverified); st != http.StatusOK {
			t.Errorf("accepted unverified email load %s = %d, want 200\nlog:\n%s", id, st, srv.log())
		}
	}
}
