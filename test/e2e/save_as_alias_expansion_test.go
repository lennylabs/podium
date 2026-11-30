package e2e

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// podium sync save-as in a workspace whose committed sync.yaml holds a
// listing_budgets block of twenty nested anchors, each a sequence of nine
// aliases to the one before, refuses the block under the YAML decoder's
// alias limit. Copying the block in full would write 9^20 scalars, so the
// command finishes within seconds, exits 1 naming sync.yaml and
// listing_budgets, and leaves sync.yaml and the lock as they were.
//
// Spec: §7.5.6, §7.5.2
func TestCLI_SaveAsRefusesAnExpandingListingBudgets(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	cliWantExit(t, runPodium(t, "", nil, "sync", "--registry", cliReg(t), "--target", ws, "--harness", "none"), 0, "sync")

	var b strings.Builder
	b.WriteString("listing_budgets:\n  a0: &a0 [x, x, x, x, x, x, x, x, x]\n")
	for i := 1; i < 20; i++ {
		prev := "*a" + strconv.Itoa(i-1)
		b.WriteString("  a" + strconv.Itoa(i) + ": &a" + strconv.Itoa(i) + " [" + strings.Repeat(prev+", ", 8) + prev + "]\n")
	}
	cfgPath := filepath.Join(ws, ".podium", "sync.yaml")
	if err := os.WriteFile(cfgPath, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(ws, ".podium", "sync.lock")
	lockBefore := readFile(t, lockPath)

	start := time.Now()
	res := runPodium(t, ws, nil, "sync", "save-as", "--target", ws, "--profile", "team")
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("save-as took %v to refuse the block", d)
	}
	cliWantExit(t, res, 1, "save-as over an expanding listing_budgets block")
	cliContains(t, res.Stderr, "sync.yaml: listing_budgets: ", "the file and the block")
	cliContains(t, res.Stderr, "excessive aliasing", "the alias limit")
	if got := readFile(t, cfgPath); got != b.String() {
		t.Errorf("sync.yaml after the refused save-as:\n%s", got)
	}
	if got := readFile(t, lockPath); got != lockBefore {
		t.Errorf("the lock changed after the refused save-as:\n%s", got)
	}
}
