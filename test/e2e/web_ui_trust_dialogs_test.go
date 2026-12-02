package e2e

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

// trustRefusalMessage is the reading by which the web UI's Trust section
// tells a refused trust policy from another refusal of a layer write
// (isTrustRefusal in web/ui/src/surfaces/trustpolicy.ts): the registry
// carries no constraint on most of them, and its message names a trust
// member or the trust policy.
var trustRefusalMessage = regexp.MustCompile(`(?i)\btrust[_ ]`)

// trustDialogSigner is a signer with an email identity, which needs no
// source binding, so a local layer's policy names it as it stands.
var trustDialogSigner = map[string]any{"issuer": "https://accounts.acme.com", "identity": "release-bot@acme.com"}

// Spec: §13.10, §7.3.1 (Layer trust policy, Patch semantics on the update
// body) — the register and update bodies the layer dialogs' Trust section
// builds are admitted by the running binary as the dialog builds them: a
// registration with trust_mode, trust_requirements, and
// trust_require_types, and an update that carries only the changed members,
// with expected_trust_requirements beside a replaced list. The refusals the
// section states under its field arrive as registry.invalid_argument with a
// message the section recognizes, a raced replacement with the constraint
// trust_requirements_changed, and the served bundle sends the members under
// the names the registry reads.
func TestWebUI_TrustDialogBodiesReachTheRegistry(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"my-skill/ARTIFACT.md": smallteamLowArtifact("ui artifact"),
	})
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_WEB_UI=true"},
		"serve", "--standalone", "--web-ui", "--layer-path", reg)
	requirement := map[string]any{"signers": []any{trustDialogSigner}}

	// The registration the dialog builds for a tenant layer with a policy.
	st, body := postJSON(t, srv.BaseURL+"/v1/layers", map[string]any{
		"id": "team-ops", "source_type": "local", "local_path": t.TempDir(),
		"user_defined": false, "public": false, "organization": true,
		"trust_mode": "warn", "trust_requirements": []any{requirement}, "trust_require_types": []string{"hook"},
	})
	if st != 200 && st != 201 {
		t.Fatalf("register = %d, want 200 or 201\nbody: %s\nlog:\n%s", st, body, srv.log())
	}

	// An update that changes the mode alone carries the mode alone.
	st, body = postJSON(t, srv.BaseURL+"/v1/layers/update?id=team-ops", map[string]any{"trust_mode": "require"})
	if st != 200 {
		t.Fatalf("update of the mode = %d, want 200\nbody: %s", st, body)
	}

	// A replaced list carries the list the dialog opened on.
	replaced := map[string]any{"signers": []any{trustDialogSigner, map[string]any{"issuer": "https://accounts.acme.com", "identity": "scan-bot@acme.com"}}}
	st, body = postJSON(t, srv.BaseURL+"/v1/layers/update?id=team-ops", map[string]any{
		"trust_requirements": []any{replaced}, "expected_trust_requirements": []any{requirement},
	})
	if st != 200 {
		t.Fatalf("update of the requirements = %d, want 200\nbody: %s", st, body)
	}

	// The same update from a dialog opened before it is refused as raced.
	st, body = postJSON(t, srv.BaseURL+"/v1/layers/update?id=team-ops", map[string]any{
		"trust_requirements": []any{requirement}, "expected_trust_requirements": []any{requirement},
	})
	envelope := decodeEnvelope(t, st, body)
	if envelope.Details["constraint"] != "trust_requirements_changed" {
		t.Errorf("raced update details = %v, want constraint trust_requirements_changed", envelope.Details)
	}

	// Refusals the section leaves to the registry, and one it also states
	// itself, are each recognized as trust policy refusals.
	for name, patch := range map[string]map[string]any{
		"an instance the registry does not configure": {"trust_requirements": []any{map[string]any{"signers": []any{map[string]any{
			"issuer": "https://accounts.acme.com", "identity": "release-bot@acme.com", "instance": "acme"}}}}},
		"a public key that does not parse": {"trust_requirements": []any{map[string]any{"signers": []any{map[string]any{
			"public_key": "-----BEGIN PUBLIC KEY-----\nAAAA\n-----END PUBLIC KEY-----\n"}}}}},
		"required types under none": {"trust_mode": "none"},
	} {
		st, body := postJSON(t, srv.BaseURL+"/v1/layers/update?id=team-ops", patch)
		envelope := decodeEnvelope(t, st, body)
		if !trustRefusalMessage.MatchString(envelope.Message) {
			t.Errorf("%s: message %q names no trust member, so the Trust section would not state it", name, envelope.Message)
		}
	}

	// The served bundle sends the members under these names.
	st, index := getRaw(t, srv.BaseURL+"/app/")
	if st != 200 {
		t.Fatalf("GET /app/ status = %d, want 200\nlog:\n%s", st, srv.log())
	}
	scripts := strings.Join(bundleScripts(t, srv, string(index)), "\n")
	for _, member := range []string{"trust_mode", "trust_requirements", "trust_require_types", "expected_trust_requirements"} {
		if !strings.Contains(scripts, member) {
			t.Errorf("the served bundle names no %q member; the Trust section sends it under some other name", member)
		}
	}
}

// refusalEnvelope is the §6.10 envelope of a refused layer write.
type refusalEnvelope struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details"`
}

// decodeEnvelope requires a 400 registry.invalid_argument refusal and
// returns its envelope.
func decodeEnvelope(t *testing.T, st int, body []byte) refusalEnvelope {
	t.Helper()
	var e refusalEnvelope
	if err := json.Unmarshal(body, &e); err != nil {
		t.Fatalf("decode the refusal: %v\nbody: %s", err, body)
	}
	if st != 400 || e.Code != "registry.invalid_argument" {
		t.Fatalf("refusal = %d %q, want 400 registry.invalid_argument\nbody: %s", st, e.Code, body)
	}
	return e
}
