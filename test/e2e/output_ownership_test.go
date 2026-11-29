package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness/cmdharness"
)

// writeOutputRecord writes a destination whose output record lists ops/pay
// with a skill directory, a file in it, and a reserved file, beside a file
// the record does not list.
func writeOutputRecord(t *testing.T, dest string) {
	t.Helper()
	for rel, body := range map[string]string{
		".claude/skills/pay/SKILL.md":  "x",
		".claude/skills/pay/notes.txt": "mine",
		".podium/outputs.json": `{"version":1,"units":[` +
			`{"kind":"directory","path":".claude/skills/pay","id":"ops/pay","reserved":false},` +
			`{"kind":"file","path":".claude/skills/pay/SKILL.md","id":"ops/pay","reserved":false},` +
			`{"kind":"file","path":".git/HEAD","id":"ops/pay","reserved":false},` +
			`{"kind":"file","path":"other/x","id":"finance/x","reserved":true}]}`,
	} {
		p := filepath.Join(dest, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Spec: §6.6.2 (Release, Recorded paths and removal) — podium output
// release removes every unit of the ID from the record and deletes its
// recorded output, keeps a file the record does not list with its
// directory, reports a unit that breaks the rule for recorded paths, and
// exits 1 for an ID the record does not list.
func TestOutputRelease_RemovesTheRecordedOutput(t *testing.T) {
	dest := t.TempDir()
	writeOutputRecord(t, dest)
	res := runPodium(t, dest, nil, "output", "release", "ops/pay", "--target", dest)
	if res.Exit != 0 || !strings.Contains(res.Stderr, "recorded_path") {
		t.Fatalf("release = %d\nstdout %s\nstderr %s", res.Exit, res.Stdout, res.Stderr)
	}
	if _, err := os.Stat(filepath.Join(dest, ".claude/skills/pay/SKILL.md")); !os.IsNotExist(err) {
		t.Fatalf("SKILL.md: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, ".claude/skills/pay/notes.txt")); string(b) != "mine" {
		t.Fatal("an unlisted file was removed")
	}
	rec, _ := os.ReadFile(filepath.Join(dest, ".podium/outputs.json"))
	if strings.Contains(string(rec), "ops/pay") || !strings.Contains(string(rec), "finance/x") {
		t.Fatalf("record = %s", rec)
	}
	if _, err := os.Stat(filepath.Join(dest, ".podium/outputs.json.lock")); !os.IsNotExist(err) {
		t.Fatalf("lock left behind: %v", err)
	}
	if res := runPodium(t, dest, nil, "output", "release", "ops/pay", "--target", dest); res.Exit != 1 {
		t.Fatalf("second release = %d: %s", res.Exit, res.Stderr)
	}
	if res := runPodium(t, dest, nil, "output", "release", "--target", dest); res.Exit != 2 {
		t.Fatalf("no ID = %d", res.Exit)
	}
	if err := os.WriteFile(filepath.Join(dest, ".podium/outputs.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := runPodium(t, dest, nil, "output", "release", "finance/x", "--target", dest); res.Exit != 2 || !strings.Contains(res.Stderr, "record") {
		t.Fatalf("unreadable record = %d: %s", res.Exit, res.Stderr)
	}
}

// Spec: §6.6.2 (Locking), §13.12 — a PODIUM_LOCK_STALE_AFTER below 10
// seconds or that is not a duration fails podium sync, podium output
// release, and podium-mcp at their start with config.invalid naming the
// variable, also under a policy whose every rule is none; an empty value
// takes the default.
func TestLockStaleAfter_RefusedAtTheStart(t *testing.T) {
	dest := t.TempDir()
	for _, raw := range []string{"5s", "soon"} {
		env := []string{"PODIUM_LOCK_STALE_AFTER=" + raw}
		for _, args := range [][]string{
			{"sync", "--registry", dest, "--target", dest},
			{"output", "release", "a", "--target", dest},
		} {
			res := runPodium(t, dest, env, args...)
			if res.Exit != 2 || !strings.Contains(res.Stderr, "config.invalid") || !strings.Contains(res.Stderr, "PODIUM_LOCK_STALE_AFTER") {
				t.Errorf("%s with %s = %d: %s", args[0], raw, res.Exit, res.Stderr)
			}
		}
		mcp := runBin(t, cmdharness.Bin(t, "podium-mcp"), dest, append(env, "PODIUM_REGISTRY=http://127.0.0.1:1", "HOME="+t.TempDir()), nil, 30*time.Second)
		if mcp.Exit == 0 || !strings.Contains(mcp.Stderr, "PODIUM_LOCK_STALE_AFTER") {
			t.Errorf("podium-mcp with %s = %d: %s", raw, mcp.Exit, mcp.Stderr)
		}
	}
	if res := runPodium(t, dest, []string{"PODIUM_LOCK_STALE_AFTER= "}, "output", "release", "a", "--target", dest); res.Exit != 1 {
		t.Errorf("an empty value = %d: %s", res.Exit, res.Stderr)
	}
}
