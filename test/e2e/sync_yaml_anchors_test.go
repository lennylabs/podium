package e2e

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// anchorRefusal is the text every sync.yaml and sync.lock reader states when
// it refuses a YAML anchor or alias.
const anchorRefusal = "YAML anchors and aliases are not accepted"

// nestedAliases returns a block under key of twenty nested anchors, each a
// sequence of nine aliases to the one before, which expands to 9^20 scalars.
func nestedAliases(key string) string {
	var b strings.Builder
	b.WriteString(key + ":\n  a0: &a0 [x, x, x, x, x, x, x, x, x]\n")
	for i := 1; i < 20; i++ {
		prev := "*a" + strconv.Itoa(i-1)
		b.WriteString("  a" + strconv.Itoa(i) + ": &a" + strconv.Itoa(i) + " [" + strings.Repeat(prev+", ", 8) + prev + "]\n")
	}
	return b.String()
}

// wideAliases returns a body whose key holds 2,000 aliases of one
// 100,000-byte scalar: 108 KB that a copy writes out as 200 MB.
func wideAliases(key, item string) string {
	return "x-s: &s " + strings.Repeat("x", 100_000) + "\n" + key + ":\n" + item + "[" + strings.TrimSuffix(strings.Repeat("*s, ", 2000), ", ") + "]\n"
}

// Spec: §7.5.2 (YAML anchors and aliases), §7.5.6 — a workspace sync.yaml
// that holds an anchor or an alias, in listing_budgets, a profile, a
// target, or a key the schema does not name, does not load. podium sync
// save-as and a one-shot podium sync refuse it at once with the file and the
// line, podium status takes no value from the file, and none of them
// writes sync.yaml or the lock. save-as exits 1, and sync, a reader of the
// defaults.attestation block, exits 2 with config.attestation_policy_unavailable.
func TestCLI_SyncYAMLAnchorsAreRefused(t *testing.T) {
	t.Parallel()
	reg := cliReg(t)
	bodies := map[string]string{
		"nested listing_budgets": nestedAliases("listing_budgets"),
		"wide listing_budgets":   wideAliases("listing_budgets", "  claude-code:\n    types: "),
		"wide profile":           wideAliases("profiles", "  team:\n    include: "),
		"wide target":            wideAliases("targets", "  - id: t\n    include: "),
		"unknown key":            nestedAliases("x-unknown"),
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ws := t.TempDir()
			cliWantExit(t, runPodium(t, "", nil, "sync", "--registry", reg, "--target", ws, "--harness", "none"), 0, "the first sync")
			cfgPath := filepath.Join(ws, ".podium", "sync.yaml")
			cfg := "defaults:\n  registry: https://podium.acme.com\n" + body
			if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
				t.Fatal(err)
			}
			lockPath := filepath.Join(ws, ".podium", "sync.lock")
			lockBefore := readFile(t, lockPath)
			where := ": line 4: anchor &a0: "
			if strings.HasPrefix(body, "x-s:") {
				where = ": line 3: anchor &s: "
			}

			start := time.Now()
			res := runPodium(t, ws, nil, "sync", "save-as", "--target", ws, "--profile", "team")
			cliWantExit(t, res, 1, "save-as")
			cliContains(t, res.Stderr, "sync.yaml"+where, "save-as names the file and the line")
			cliContains(t, res.Stderr, anchorRefusal, "save-as states the refusal")

			res = runPodium(t, ws, nil, "sync", "--registry", reg, "--target", ws, "--harness", "none")
			cliWantExit(t, res, 2, "a one-shot sync")
			cliContains(t, res.Stderr, "error: config.attestation_policy_unavailable: ", "sync names the code")
			cliContains(t, res.Stderr, cfgPath+where, "sync names the file and the line")
			cliContains(t, res.Stderr, anchorRefusal, "sync states the refusal")

			for _, args := range [][]string{{"sync", "--check"}, {"sync", "--config", cfgPath}} {
				res = runPodium(t, ws, nil, args...)
				cliWantExit(t, res, 2, strings.Join(args, " "))
				cliContains(t, res.Stderr, "error: config.attestation_policy_unavailable: ", strings.Join(args, " ")+" names the code")
				cliContains(t, res.Stderr, cfgPath+where, strings.Join(args, " ")+" names the file and the line")
			}

			res = runPodium(t, ws, nil, "status")
			cliWantExit(t, res, 0, "status")
			cliContains(t, res.Stdout, "registry:           (unset", "status takes no registry from the file")

			if d := time.Since(start); d > 20*time.Second {
				t.Errorf("the three commands took %v to refuse the file", d)
			}
			if got := readFile(t, cfgPath); got != cfg {
				t.Errorf("sync.yaml changed after the refused commands (%d bytes, was %d)", len(got), len(cfg))
			}
			if got := readFile(t, lockPath); got != lockBefore {
				t.Errorf("the lock changed after the refused commands:\n%s", got)
			}
		})
	}
}

// Spec: §7.5.3, §7.5.2 (YAML anchors and aliases) — a committed lock that
// holds an anchor or an alias cannot be read: podium sync names it on
// standard error and runs as if no prior lock existed, so the cleanup
// removes nothing the lock records, and the lock it writes holds no anchor.
func TestCLI_SyncLockAnchorsAreRefused(t *testing.T) {
	t.Parallel()
	reg := cliReg(t)
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, ".podium"), 0o755); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(ws, "old.md")
	if err := os.WriteFile(keep, []byte("kept\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(ws, ".podium", "sync.lock")
	lock := "version: 2\nartifacts:\n  - &e {id: x/old, materialized_path: old.md}\n  - *e\n"
	if err := os.WriteFile(lockPath, []byte(lock), 0o644); err != nil {
		t.Fatal(err)
	}

	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", ws, "--harness", "none")
	cliWantExit(t, res, 0, "sync over an anchored lock")
	cliContains(t, res.Stderr, "cannot read "+lockPath, "sync names the lock")
	cliContains(t, res.Stderr, "line 3: anchor &e: "+anchorRefusal, "sync names the line and the refusal")
	cliContains(t, res.Stderr, "as if no prior lock existed", "sync states how it proceeds")
	if got := readFile(t, keep); got != "kept\n" {
		t.Errorf("old.md = %q, want it left in place", got)
	}
	written := readFile(t, lockPath)
	if strings.ContainsAny(written, "&*") || !strings.Contains(written, "personal/greet") {
		t.Errorf("the lock sync wrote:\n%s", written)
	}
}

// Spec: §7.5.2 (YAML anchors and aliases), §7.5.5 — a podium sync override
// that re-materializes refuses a sync.yaml that does not load with
// config.attestation_policy_unavailable and exit 2 before it records a
// toggle, and an override that does not re-materialize records its toggle
// and takes no value from the file.
func TestCLI_OverrideRefusesAnUnloadableSyncYAML(t *testing.T) {
	t.Parallel()
	reg := cliReg(t)
	ws := t.TempDir()
	cliWantExit(t, runPodium(t, "", nil, "sync", "--registry", reg, "--target", ws, "--harness", "none"), 0, "the first sync")
	cfgPath := filepath.Join(ws, ".podium", "sync.yaml")
	if err := os.WriteFile(cfgPath, []byte("defaults:\n  harness: none\nx: &a 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(ws, ".podium", "sync.lock")
	lockBefore := readFile(t, lockPath)

	res := runPodium(t, ws, nil, "sync", "override", "--registry", reg, "--target", ".", "--remove", "personal/note")
	cliWantExit(t, res, 2, "a re-materializing override")
	cliContains(t, res.Stderr, "error: config.attestation_policy_unavailable: ", "the override names the code")
	cliContains(t, res.Stderr, cfgPath+": line 3: anchor &a: "+anchorRefusal, "the override names the file and the line")
	if got := readFile(t, lockPath); got != lockBefore {
		t.Errorf("the refused override changed the lock:\n%s", got)
	}

	res = runPodium(t, ws, nil, "sync", "override", "--target", ".", "--remove", "personal/note")
	cliWantExit(t, res, 0, "an override that does not re-materialize")
	if got := readFile(t, lockPath); !strings.Contains(got, "personal/note") {
		t.Errorf("the override recorded no toggle:\n%s", got)
	}
}

// Spec: §7.5.3 — podium sync override over a lock that holds an anchor
// names the lock and proceeds as if no prior lock existed, recording its
// toggle in a new lock that holds no anchor.
func TestCLI_OverrideAnchoredLock(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, ".podium"), 0o755); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(ws, ".podium", "sync.lock")
	if err := os.WriteFile(lockPath, []byte("version: 2\nartifacts:\n  - &e {id: x/old, materialized_path: old.md}\n  - *e\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := runPodium(t, ws, nil, "sync", "override", "--target", ".", "--add", "personal/greet")
	cliWantExit(t, res, 0, "an override over an anchored lock")
	cliContains(t, res.Stderr, "line 3: anchor &e: "+anchorRefusal, "the override names the line and the refusal")
	cliContains(t, res.Stderr, "as if no prior lock existed", "the override states how it proceeds")
	written := readFile(t, lockPath)
	if strings.ContainsAny(written, "&*") || !strings.Contains(written, "personal/greet") || strings.Contains(written, "x/old") {
		t.Errorf("the lock the override wrote:\n%s", written)
	}
}

// Spec: §7.5.2 (defaults.attestation) — a sync.yaml that exists and cannot
// be read, a directory at its path or a file the process may not read,
// refuses podium sync with config.attestation_policy_unavailable and exit 2
// in a one-shot run, under --check, and under --config.
func TestCLI_SyncRefusesAnUnreadableSyncYAML(t *testing.T) {
	t.Parallel()
	reg := cliReg(t)
	for _, form := range []string{"directory", "mode 0"} {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			if form == "mode 0" && (os.Geteuid() == 0 || runtime.GOOS == "windows") {
				t.Skip("root and Windows read a file of mode 0")
			}
			ws := t.TempDir()
			cfgPath := filepath.Join(ws, ".podium", "sync.yaml")
			if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if form == "directory" {
				if err := os.Mkdir(cfgPath, 0o755); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(cfgPath, []byte("defaults: {}\n"), 0o000); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{
				{"sync", "--registry", reg, "--target", ws, "--harness", "none"},
				{"sync", "--check"},
				{"sync", "--config", cfgPath},
			} {
				res := runPodium(t, ws, nil, args...)
				what := strings.Join(args[:2], " ")
				cliWantExit(t, res, 2, what)
				cliContains(t, res.Stderr, "error: config.attestation_policy_unavailable: ", what+" names the code")
				cliContains(t, res.Stderr, cfgPath+": cannot read the file: ", what+" names the file")
			}
			mustNotExist(t, filepath.Join(ws, ".podium", "sync.lock"))
		})
	}
}
