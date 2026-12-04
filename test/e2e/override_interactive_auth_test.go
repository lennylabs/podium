package e2e

import (
	"path/filepath"
	"strings"
	"testing"
)

// Spec: §7.5.5, §6.3.2 — the interactive form of podium sync override reads
// the caller's effective view and re-materializes it with the caller
// credential, against a registry that verifies every session token: the
// checklist under --dry-run with no commands lists bob's view, including the
// restricted layer only bob sees, and exits 0 with the guidance line, and a
// piped checklist that selects everything and saves materializes bob's view
// and records the toggles in the lock.
func TestSyncOverride_InteractiveSendsTheCredential_E2E(t *testing.T) {
	t.Parallel()
	base, home, bob := lcE2EServer(t)
	env := lcClientEnv(t, home, bob)
	target := t.TempDir()

	res := runPodium(t, target, env, "sync", "override", "--registry", base, "--target", target, "--harness", "none", "--dry-run")
	if res.Exit != 0 || !strings.Contains(res.Stdout, "finance/secret/ledger") || !strings.Contains(res.Stderr, "interactive override needs a terminal") {
		t.Fatalf("dry-run checklist exit=%d stdout=%s stderr=%s, want 0 with bob's view", res.Exit, res.Stdout, res.Stderr)
	}

	res = runPodiumStdin(t, target, env, "all\nsave\n", "sync", "override", "--registry", base, "--target", target, "--harness", "none")
	if res.Exit != 0 {
		t.Fatalf("piped checklist exit=%d stdout=%s stderr=%s, want 0", res.Exit, res.Stdout, res.Stderr)
	}
	lock := readFile(t, filepath.Join(target, ".podium", "sync.lock"))
	for _, id := range []string{"finance/secret/ledger", "finance/ap/pay-invoice"} {
		if !strings.Contains(lock, id) {
			t.Errorf("lock lacks %s after the checklist saved:\n%s", id, lock)
		}
	}
}
