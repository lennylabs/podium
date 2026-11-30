package sync

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// expandingListingBudgets returns a sync.yaml whose listing_budgets block
// nests levels anchors, each a sequence of nine aliases to the one before,
// so a copy that writes every alias out holds 9^levels scalars.
func expandingListingBudgets(levels int) string {
	var b strings.Builder
	b.WriteString("listing_budgets:\n  a0: &a0 [x, x, x, x, x, x, x, x, x]\n")
	for i := 1; i < levels; i++ {
		prev := "*a" + strconv.Itoa(i-1)
		b.WriteString("  a" + strconv.Itoa(i) + ": &a" + strconv.Itoa(i) + " [" + strings.Repeat(prev+", ", 8) + prev + "]\n")
	}
	return b.String()
}

// Spec: §7.5.2 — the copy of a listing_budgets block applies the alias limit
// of the YAML decoder: a 9^20 expansion is refused at once rather than
// copied, and a block whose aliases stay under the limit is copied in full.
func TestDetachNode_AliasLimit(t *testing.T) {
	t.Parallel()
	var cfg SyncConfig
	if err := yaml.Unmarshal([]byte(expandingListingBudgets(20)), &cfg); err != nil {
		t.Fatalf("Unmarshal: %v; the schema decode does not expand a yaml.Node field", err)
	}
	start := time.Now()
	_, err := detachNode(&cfg.ListingBudgets)
	if err == nil || !strings.Contains(err.Error(), "excessive aliasing") {
		t.Fatalf("detachNode = %v, want the alias limit", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("detachNode took %v to refuse the block", d)
	}

	var small SyncConfig
	if err := yaml.Unmarshal([]byte(expandingListingBudgets(3)), &small); err != nil {
		t.Fatal(err)
	}
	cp, err := detachNode(&small.ListingBudgets)
	if err != nil {
		t.Fatalf("detachNode of a 9^3 block = %v, want a copy", err)
	}
	if got := len(cp.Content[5].Content); got != 9 || cp.Content[5].Content[0].Kind != yaml.SequenceNode {
		t.Errorf("a2 copied as %d items, want nine detached sequences", got)
	}
}

// Spec: §7.5.2 — the limit is the yaml.v3 decoder's: no refusal below 1001
// nodes or 101 aliased nodes, 99% aliased nodes allowed up to 400,000 nodes,
// 10% from 4,000,000 nodes, and a linear ratio between them.
func TestExcessiveAliasing_MatchesTheDecoder(t *testing.T) {
	t.Parallel()
	cases := []struct {
		nodes, aliased int
		want           bool
	}{
		{1000, 1000, false},
		{100000, 100, false},
		{2000, 1980, false},
		{2000, 1981, true},
		{400_000, 396_000, false},
		{400_000, 396_001, true},
		{2_200_000, 1_198_000, false},
		{2_200_000, 1_200_000, true},
		{4_000_000, 400_000, false},
		{4_000_000, 400_001, true},
	}
	for _, c := range cases {
		if got := excessiveAliasing(c.nodes, c.aliased); got != c.want {
			t.Errorf("excessiveAliasing(%d, %d) = %v, want %v", c.nodes, c.aliased, got, c.want)
		}
	}
}

// Spec: §7.5.6, §7.5.2 — podium sync save-as over a listing_budgets block
// whose aliases expand beyond the decoder's limit fails at once with an
// error that names sync.yaml and listing_budgets, and writes neither
// sync.yaml nor the lock.
func TestSaveAs_RefusesAnExpandingListingBudgets(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, ".podium"), 0o755); err != nil {
		t.Fatal(err)
	}
	doc := expandingListingBudgets(20)
	if err := os.WriteFile(ConfigPath(ws), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteLock(ws, &LockFile{Version: 1}); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(ws, ".podium", "sync.lock")
	beforeLock, _ := os.ReadFile(lockPath)
	_, err := SaveAs(SaveAsOptions{Target: ws, Profile: "team"})
	if err == nil || !strings.HasPrefix(err.Error(), "sync.yaml: listing_budgets: ") || !strings.Contains(err.Error(), "excessive aliasing") {
		t.Fatalf("SaveAs = %v, want the alias limit naming sync.yaml and listing_budgets", err)
	}
	afterCfg, _ := os.ReadFile(ConfigPath(ws))
	afterLock, _ := os.ReadFile(lockPath)
	if string(afterCfg) != doc || !bytes.Equal(beforeLock, afterLock) {
		t.Error("a refused save-as changed sync.yaml or the lock")
	}
}
