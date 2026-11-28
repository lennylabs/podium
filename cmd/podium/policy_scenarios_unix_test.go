//go:build unix

package main

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness/policyscenarios"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/sync"
)

// Spec: §7.5 (Author attestation), §4.7.11 (Policy sources, Known keys,
// Machine file) — review round 1 of #271: podium sync loads each shared
// scenario of the consumer trust policy sources to the outcome that
// podium-mcp gives it (TestPolicyScenarios_MCP checks the same table), so
// the two consumers read one set of files one way.
func TestPolicyScenarios_Sync(t *testing.T) {
	root := policyscenarios.Root(t)
	for _, s := range policyscenarios.Scenarios() {
		home, machine, cwd := policyscenarios.Materialize(t, s, root)
		var stderr bytes.Buffer
		att, err := loadSyncAttestation(syncAttestationInputs{ctx: context.Background(), getenv: func(string) string { return "" },
			cwd: cwd, startDir: cwd, home: home, stderr: &stderr, now: time.Now(),
			machine: sync.MachineFileOptions{Dir: machine, TrustedUIDs: []uint32{uint32(os.Getuid())}, AllowSticky: true}})
		var pol *attest.Policy
		overlay := ""
		if err == nil {
			pol, overlay = att.Policy, att.Overlay
		}
		got := policyscenarios.Line(s.Name, err, pol, overlay, strings.Contains(stderr.String(), "constraint machine_file"))
		if want := policyscenarios.Want("sync", s.Name); got != want {
			t.Errorf("podium sync\n got %s\nwant %s (err %v)", got, want, err)
		}
	}
}

// Spec: §7.5 (Author attestation), §4.7.11 (Known keys) — review round 1 of
// #271 (F1): a protective block that the user's sync.yaml holds under an
// unknown key, at the top level, or under a merge key that the Known keys
// rule refuses refuses podium sync with config.attestation_policy_unavailable
// rather than being dropped, as it refuses podium-mcp and as the same body
// refuses podium sync in the machine file.
func TestLoadSyncAttestation_UserFileKnownKeys(t *testing.T) {
	for name, body := range map[string]string{
		"defaults.attestations": "defaults:\n  attestations:\n    policy: require\n",
		"top-level attestation": "attestation:\n  policy: require\n",
		"merge key":             "defaults:\n  <<: {attestation: {policy: require}}\n",
	} {
		_, err := loadSyncAttestation(syncInputs(nil, writeUserSync(t, body), "", &bytes.Buffer{}))
		if err == nil || !strings.Contains(err.Error(), attest.CodePolicyUnavailable) {
			t.Errorf("%s: user file = %v, want a refusal", name, err)
		}
		if _, err := loadSyncAttestation(machineInputs(t, nil, "", body, 0o644, &bytes.Buffer{})); err == nil {
			t.Errorf("%s: machine file accepted", name)
		}
	}
}
