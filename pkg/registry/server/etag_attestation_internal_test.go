package server

import (
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/version"
)

// Spec: §7.2 — the entity tag covers the attestation members, so it changes
// with them, and a revalidation whose members could not be read has none.
func TestValidatorFor_AttestationMembers(t *testing.T) {
	t.Parallel()
	const v2 = version.DeliveryRecordV2
	plain := &core.LoadArtifactResult{ContentHash: "sha256:aa"}
	verified := &core.LoadArtifactResult{ContentHash: "sha256:aa", AttestationOutcome: &core.ServedOutcome{Outcome: "verified"}}
	failed := &core.LoadArtifactResult{ContentHash: "sha256:aa", AttestationOutcome: &core.ServedOutcome{Outcome: "failed"}}
	linked := &core.LoadArtifactResult{ContentHash: "sha256:aa", Attestations: []core.AttestationReference{{Digest: "sha256:d", Verdict: "verified"}}}
	tags := []string{validatorFor(plain, v2), validatorFor(verified, v2), validatorFor(failed, v2), validatorFor(linked, v2)}
	seen := map[string]bool{}
	for _, tag := range tags {
		if !strings.HasPrefix(tag, `"sha256:aa+`) || len(tag) != len(`"sha256:aa+"`)+32 || seen[tag] {
			t.Errorf("tags %v", tags)
		}
		seen[tag] = true
	}
	if validatorFor(&core.LoadArtifactResult{ContentHash: "sha256:aa", ProvenanceUnavailable: true}, v2) != "" ||
		validatorFor(&core.LoadArtifactResult{AttestationOutcome: verified.AttestationOutcome}, v2) != "" {
		t.Error("a tag where none applies")
	}
}
