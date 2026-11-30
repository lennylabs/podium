package e2e

// End-to-end coverage of the §4.6 rule that a user-defined layer's implicit
// users entry, the registrant's verified subject, matches a caller's subject
// alone. It runs on the injected-session-token harness (startAuthServer),
// which boots the registry as a subprocess on every platform.

import (
	"testing"
)

// Spec: §4.6, §7.3.1 — bob registers a personal layer through the CLI, so the
// registry stores his subject as its users entry. A caller whose subject is
// opaque and whose email claim equals bob's subject does not see the layer on
// the layer list, while bob does. The assertion stays on the personal layer:
// an admin-defined layer's subject-or-email match is pinned in-process,
// because the email it reads also depends on the verification rules the
// identity provider applies to that claim.
func TestLayerCLI_PersonalLayerMatchesRegistrantSubjectOnly(t *testing.T) {
	t.Parallel()
	srv := startAuthServer(t, authServerSpec{
		Layers: []authLayer{{
			ID:         "seed",
			Files:      map[string]string{"seed/note/ARTIFACT.md": authAgent("seed note")},
			Visibility: authVisibility{Public: true},
		}},
	})
	bobEnv := acliEnv(t, srv, srv.token(authIdentity{Sub: "bob", Email: "bob@acme.com"}))
	impostorEnv := acliEnv(t, srv, srv.token(authIdentity{Sub: "u-999", Email: "bob"}))

	reg := runPodium(t, "", bobEnv,
		"layer", "register", "--id", "bob-notes", "--repo", immutableRepo, "--ref", "main", "--user-defined")
	cliWantExit(t, reg, 0, "bob registers a user-defined layer")
	assertAuthStackRan(t, bobEnv, "bob-notes", "bob")

	if _, seen := cliLayer(t, impostorEnv, "bob-notes"); seen {
		t.Errorf("a caller with sub=u-999 and email=bob lists bob's personal layer bob-notes")
	}
	if _, seen := cliLayer(t, impostorEnv, "seed"); !seen {
		t.Fatalf("the impostor does not list the public seed layer; the harness did not authenticate it, so the assertion above proves nothing")
	}
}
