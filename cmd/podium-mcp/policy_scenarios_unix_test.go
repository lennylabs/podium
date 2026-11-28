//go:build unix

package main

import (
	"os"
	"slices"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness/policyscenarios"
	"github.com/lennylabs/podium/pkg/attest"
	synccfg "github.com/lennylabs/podium/pkg/sync"
)

// Spec: §4.7.11 (Policy sources, User sources of the MCP server), §7.5 —
// review round 1 of #271: podium-mcp loads each shared scenario of the
// consumer trust policy sources to the outcome that podium sync gives it
// (TestPolicyScenarios_Sync checks the same table), apart from the
// workspace_file rule that the table names.
func TestPolicyScenarios_MCP(t *testing.T) {
	root := policyscenarios.Root(t)
	for _, s := range policyscenarios.Scenarios() {
		home, machine, cwd := policyscenarios.Materialize(t, s, root)
		a, err := loadConsumerAttestation(attestationInputs{
			getenv: func(string) string { return "" },
			paths:  systemPaths{machine: synccfg.MachineFileOptions{Dir: machine, TrustedUIDs: []uint32{uint32(os.Getuid())}, AllowSticky: true}},
			home:   home, cwd: cwd, now: time.Now(),
			stderr: func(string, ...any) {},
		})
		var pol *attest.Policy
		overlay, notice := "", false
		if err == nil {
			pol, overlay = a.policy, a.overlay
			notice = slices.Contains(a.notices, noticeText(constraintMachineFile))
		}
		got := policyscenarios.Line(s.Name, err, pol, overlay, notice)
		if want := policyscenarios.Want("mcp", s.Name); got != want {
			t.Errorf("podium-mcp\n got %s\nwant %s (err %v)", got, want, err)
		}
	}
}
