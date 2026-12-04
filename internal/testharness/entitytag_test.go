package testharness

import "testing"

// Spec: §7.2 (Response caching) — EntityTag reproduces the tag of the spec
// formula: the content hash, `+`, and the first 32 hexadecimal digits of the
// SHA-256 digest of the members object. The digests below were computed with
// shasum over the literal objects.
func TestEntityTag_MatchesTheSpecFormula(t *testing.T) {
	t.Parallel()
	// {"delivery_record":3,"layer":"team-finance","artifact_revision":"2025-01-01T00:00:00.000000Z","overrides":null,"attestations":null,"attestation_outcome":null}
	if got, want := EntityTag("sha256:abc", "team-finance", "2025-01-01T00:00:00.000000Z", 3), `"sha256:abc+29b9782dba175185f84aedca3cb1c948"`; got != want {
		t.Errorf("EntityTag = %s, want %s", got, want)
	}
	// {"delivery_record":2,"layer":null,"artifact_revision":"1970-01-01T00:00:00.000000Z","overrides":null,"attestations":null,"attestation_outcome":null}
	if got, want := EntityTag("sha256:abc", "", "1970-01-01T00:00:00.000000Z", 2), `"sha256:abc+effd7fcf47d2bc3ecb8838bb2ea10886"`; got != want {
		t.Errorf("EntityTag (no layer) = %s, want %s", got, want)
	}
}
