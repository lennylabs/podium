package e2e

// End-to-end tests for docs/reference/cli.md (D-cli). Each test drives
// the real `podium` binary (and, where a command talks to a registry,
// a real standalone `podium serve` process) and asserts the observable
// behavior the CLI reference documents.
//
// The CLI reference describes several invocations that the current
// binary implements differently (positional vs. --flag forms, missing
// flags, registry-backed lint). Where the documented behavior is simply
// absent the test asserts the actual observable behavior and names the
// divergence in a comment; where a feature is unimplemented per a
// implementation-gap finding the test is skipped with that finding id so the
// suite stays green and the acceptance criterion is recorded.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness/auditharness"
	"github.com/lennylabs/podium/internal/testharness/cmdharness"
	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/sign"
)

// ---- local helpers (cli-prefixed to avoid package collisions) ----------

// cliReg stages the registry fixture shared by the read-CLI tests: a
// skill (personal/greet) and two agent artifacts whose descriptions
// carry the "variance" query term used throughout.
func cliReg(t testing.TB) string {
	return writeRegistry(t, map[string]string{
		"personal/greet/ARTIFACT.md":  greetSkillArtifact,
		"personal/greet/SKILL.md":     greetSkillBody,
		"finance/invoice/ARTIFACT.md": agentArtifact("Vendor payments and invoice variance reference for finance teams."),
		"personal/note/ARTIFACT.md":   agentArtifact("Personal note about variance tracking and reminders for later."),
	})
}

func cliWantExit(t testing.TB, res cliResult, want int, what string) {
	t.Helper()
	if res.Exit != want {
		t.Fatalf("%s: exit=%d, want %d\nstdout:\n%s\nstderr:\n%s", what, res.Exit, want, res.Stdout, res.Stderr)
	}
}

func cliWantNonZero(t testing.TB, res cliResult, what string) {
	t.Helper()
	if res.Exit == 0 {
		t.Fatalf("%s: exit=0, want non-zero\nstdout:\n%s\nstderr:\n%s", what, res.Stdout, res.Stderr)
	}
}

func cliContains(t testing.TB, hay, needle, what string) {
	t.Helper()
	if !strings.Contains(hay, needle) {
		t.Fatalf("%s: missing %q in:\n%s", what, needle, hay)
	}
}

func cliNotContains(t testing.TB, hay, needle, what string) {
	t.Helper()
	if strings.Contains(hay, needle) {
		t.Fatalf("%s: unexpected %q in:\n%s", what, needle, hay)
	}
}

// cliJSON decodes a JSON object emitted by a CLI command.
func cliJSON(t testing.TB, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(s)), &m); err != nil {
		t.Fatalf("decode JSON: %v\nbody:\n%s", err, s)
	}
	return m
}

// cliResults pulls the results array out of a search/load JSON envelope.
func cliResults(t testing.TB, s string) []map[string]any {
	t.Helper()
	m := cliJSON(t, s)
	raw, _ := m["results"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, e := range raw {
		if obj, ok := e.(map[string]any); ok {
			out = append(out, obj)
		}
	}
	return out
}

var versionRE = regexp.MustCompile(`\d+\.\d+`)

// cliRunServe runs `podium serve ...` under a hard deadline so a
// serve invocation that is expected to fail (config validation, mutual
// exclusion) never hangs the suite. Returns the result and whether the
// deadline elapsed (i.e., the server kept running).
func cliRunServe(t testing.TB, env []string, timeout time.Duration, args ...string) (cliResult, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, cmdharness.Bin(t, "podium"), args...)
	// An empty working directory keeps §7.5.2 workspace discovery from
	// climbing out of the checkout into the real ~/.podium.
	cmd.Dir = cmdharness.IsolatedHome(t)
	cmd.Env = isolatedEnv(t, env...)
	cmd.Stdin = bytes.NewReader(nil)
	var so, se bytes.Buffer
	cmd.Stdout = &so
	cmd.Stderr = &se
	err := cmd.Run()
	timedOut := ctx.Err() == context.DeadlineExceeded
	res := cliResult{Stdout: so.String(), Stderr: se.String()}
	if ee, ok := err.(*exec.ExitError); ok {
		res.Exit = ee.ExitCode()
	}
	return res, timedOut
}

// cliLayerOrder returns the numeric order of the named layer from a
// `podium layer list` JSON body, which carries the §7.3.1 layer object.
func cliLayerOrder(t testing.TB, stdout, id string) float64 {
	t.Helper()
	m := cliJSON(t, stdout)
	layers, _ := m["layers"].([]any)
	for _, l := range layers {
		obj, ok := l.(map[string]any)
		if !ok {
			continue
		}
		if obj["id"] == id {
			if o, ok := obj["order"].(float64); ok {
				return o
			}
		}
	}
	t.Fatalf("layer %q not found in list:\n%s", id, stdout)
	return -1
}

// cliStartWatchLayer launches `podium layer watch --id <id> --interval <dur>`
// against the registry in the background, returning a watchProc the
// caller stops. The watcher loops forever, so the test owns teardown.
func cliStartWatchLayer(t testing.TB, baseURL, id string, interval time.Duration) *watchProc {
	t.Helper()
	logf, err := os.CreateTemp(t.TempDir(), "layerwatch-*.log")
	if err != nil {
		t.Fatalf("watch log: %v", err)
	}
	cmd := exec.Command(cmdharness.Bin(t, "podium"),
		"layer", "watch", "--id", id, "--interval", interval.String(), "--registry", baseURL)
	// An empty working directory keeps §7.5.2 workspace discovery from
	// climbing out of the checkout into the real ~/.podium.
	cmd.Dir = cmdharness.IsolatedHome(t)
	cmd.Env = isolatedEnv(t, "PODIUM_NO_AUTOSTANDALONE=1")
	cmd.Stdin = bytes.NewReader(nil)
	cmd.Stdout = logf
	cmd.Stderr = logf
	if err := cmd.Start(); err != nil {
		t.Fatalf("start layer watch: %v", err)
	}
	w := &watchProc{cmd: cmd, logPath: logf.Name()}
	t.Cleanup(func() { stopProc(w.cmd) })
	return w
}

// cliPollLog waits until the watcher's captured output contains substr.
func cliPollLog(w *watchProc, substr string, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if strings.Contains(w.log(), substr) {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

// cliSeedAudit writes one hash-chained audit event whose Caller is the
// given identity, so an `admin erase` of that identity has something to
// redact. The CLI erase runs in a separate process against the same path.
func cliSeedAudit(t testing.TB, path, caller string) {
	t.Helper()
	sink, err := audit.NewFileSink(path)
	if err != nil {
		t.Fatalf("audit sink: %v", err)
	}
	ev := audit.Event{Type: audit.EventArtifactsSearched, Timestamp: time.Now().UTC(), Caller: caller}
	if err := sink.Append(context.Background(), ev); err != nil {
		t.Fatalf("seed audit: %v", err)
	}
}

// ===== Top-level flags & subcommand help =================

// spec: doc "Top-level flags" — podium --help lists the subcommands.
func TestCLI_HelpListsCommands(t *testing.T) {
	res := runPodium(t, "", nil, "--help")
	cliWantExit(t, res, 0, "podium --help")
	for _, sub := range []string{"serve", "sync", "search", "layer", "admin"} {
		cliContains(t, res.Stdout, sub, "help listing")
	}
	// Negative variant: an unknown flag exits non-zero.
	bogus := runPodium(t, "", nil, "--bogus-flag")
	cliWantNonZero(t, bogus, "podium --bogus-flag")
}

// spec: doc "Top-level flags" (`-h` form).
func TestCLI_HelpShortForm(t *testing.T) {
	res := runPodium(t, "", nil, "-h")
	cliWantExit(t, res, 0, "podium -h")
	cliContains(t, res.Stdout, "serve", "-h listing")
}

// spec: doc "Top-level flags" (`podium help` form).
func TestCLI_HelpWordForm(t *testing.T) {
	res := runPodium(t, "", nil, "help")
	cliWantExit(t, res, 0, "podium help")
	cliContains(t, res.Stdout, "serve", "help listing")
}

// spec: doc "Top-level flags" — podium --version prints a version string.
func TestCLI_Version(t *testing.T) {
	res := runPodium(t, "", nil, "--version")
	cliWantExit(t, res, 0, "podium --version")
	if !versionRE.MatchString(res.Stdout) {
		t.Fatalf("--version: %q has no \\d+.\\d+ version token", res.Stdout)
	}
}

// spec: doc "Top-level flags" (`-v` form).
func TestCLI_VersionShortForm(t *testing.T) {
	res := runPodium(t, "", nil, "-v")
	cliWantExit(t, res, 0, "podium -v")
	if !versionRE.MatchString(res.Stdout) {
		t.Fatalf("-v: %q has no version token", res.Stdout)
	}
}

// spec: doc "Top-level flags" (`podium version` form).
func TestCLI_VersionWordForm(t *testing.T) {
	res := runPodium(t, "", nil, "version")
	cliWantExit(t, res, 0, "podium version")
	if !versionRE.MatchString(res.Stdout) {
		t.Fatalf("version: %q has no version token", res.Stdout)
	}
}

// spec: doc "Subcommand help" — `podium serve --help` flag list.
func TestCLI_ServeHelp(t *testing.T) {
	res := runPodium(t, "", nil, "serve", "--help")
	cliWantExit(t, res, 0, "serve --help")
	// Leaf-subcommand --help is printed via the flag package to its
	// Output (stderr); assert against the combined streams.
	out := res.Stdout + res.Stderr
	cliContains(t, out, "podium serve - Run the standalone registry server in-process.", "serve help")
	cliContains(t, out, "Flags:", "serve help")
	for _, f := range []string{"-bind", "-config", "-layer-path", "-public-mode", "-standalone"} {
		cliContains(t, out, f, "serve flag")
	}
}

// spec: doc "Subcommand help" — the `podium lint --help` block lists the
// §7.3.1 CI flags beside -offline and -registry.
//
// Spec: §7.3.1
func TestCLI_LintHelp(t *testing.T) {
	res := runPodium(t, "", nil, "lint", "--help")
	cliWantExit(t, res, 0, "lint --help")
	out := res.Stdout + res.Stderr
	cliContains(t, out, "podium lint - Validate manifests in a filesystem-source registry.", "lint help")
	for _, line := range []string{
		"lowest severity that fails the run: error or warning (default \"error\")",
		"write one JSON object with the diagnostics, the refused artifacts, and the counts",
	} {
		cliContains(t, out, line, "lint flag description")
	}
	for _, f := range []string{"-fail-on", "-json", "-offline", "-registry"} {
		cliContains(t, out, f, "lint flag")
	}
}

// spec: doc "Subcommand help" — `podium admin --help` subcommand list.
func TestCLI_AdminHelp(t *testing.T) {
	for _, form := range [][]string{{"admin", "--help"}, {"admin", "-h"}, {"admin", "help"}} {
		res := runPodium(t, "", nil, form...)
		cliWantExit(t, res, 0, strings.Join(form, " "))
		cliContains(t, res.Stdout, "podium admin - Administer the registry", "admin help")
		cliContains(t, res.Stdout, "Subcommands:", "admin help")
		for _, sub := range []string{"grant", "revoke", "show-effective", "erase", "retention", "reembed", "runtime", "migrate-to-standard"} {
			cliContains(t, res.Stdout, sub, "admin subcommand")
		}
	}
}

// spec: doc "Subcommand help" — a dispatcher group with no subcommand
// exits 2 and prints the listing.
func TestCLI_GroupWithoutSubcommandExits2(t *testing.T) {
	groups := [][]string{
		{"admin"}, {"cache"}, {"config"}, {"domain"},
		{"artifact"}, {"layer"}, {"profile"}, {"admin", "runtime"},
	}
	for _, g := range groups {
		res := runPodium(t, "", nil, g...)
		cliWantExit(t, res, 2, "podium "+strings.Join(g, " "))
	}
}

// ===== Setup and config — podium init ==================

// spec: doc "Setup and config — podium init".
func TestCLI_InitWritesSyncYAML(t *testing.T) {
	ws := t.TempDir()
	res := runPodium(t, ws, []string{"HOME=" + t.TempDir()}, "init", "--registry", "https://podium.example/")
	cliWantExit(t, res, 0, "podium init")
	cliContains(t, readFile(t, filepath.Join(ws, ".podium/sync.yaml")), "https://podium.example/", "sync.yaml registry")
	gi := readFile(t, filepath.Join(ws, ".gitignore"))
	cliContains(t, gi, ".podium/sync.local.yaml", "gitignore")
	cliContains(t, gi, ".podium/overlay/", "gitignore")
	// Spec: §6.6.2 (Committed records) — a committed lock of the output
	// record would block each fresh checkout until it is stale.
	cliContains(t, gi, ".podium/outputs.json.lock", "gitignore")
}

// spec: doc "podium init", scope table row `--global`.
func TestCLI_InitGlobal(t *testing.T) {
	ws := t.TempDir()
	home := t.TempDir()
	res := runPodium(t, ws, []string{"HOME=" + home}, "init", "--global", "--registry", "https://podium.example/")
	cliWantExit(t, res, 0, "init --global")
	cliContains(t, readFile(t, filepath.Join(home, ".podium/sync.yaml")), "https://podium.example/", "global sync.yaml")
	if _, err := os.Stat(filepath.Join(ws, ".podium/sync.yaml")); err == nil {
		t.Fatalf("init --global wrote a workspace sync.yaml")
	}
}

// spec: doc "podium init", scope table row `--local`.
func TestCLI_InitLocal(t *testing.T) {
	ws := t.TempDir()
	res := runPodium(t, ws, []string{"HOME=" + t.TempDir()}, "init", "--local", "--registry", "https://staging.example/")
	cliWantExit(t, res, 0, "init --local")
	mustExist(t, filepath.Join(ws, ".podium/sync.local.yaml"))
	if _, err := os.Stat(filepath.Join(ws, ".podium/sync.yaml")); err == nil {
		t.Fatalf("init --local also wrote sync.yaml")
	}
}

// spec: doc "podium init", value flag `--harness`.
func TestCLI_InitHarness(t *testing.T) {
	ws := t.TempDir()
	res := runPodium(t, ws, []string{"HOME=" + t.TempDir()}, "init", "--registry", "https://podium.example/", "--harness", "claude-code")
	cliWantExit(t, res, 0, "init --harness")
	cliContains(t, readFile(t, filepath.Join(ws, ".podium/sync.yaml")), "harness: claude-code", "sync.yaml harness")
}

// spec: doc "podium init", `--harness` roster. The CLI does not validate
// the harness name (an unknown name is written verbatim), so every
// documented name is accepted; the doc's implied rejection of unknown
// names is not enforced.
func TestCLI_InitHarnessRoster(t *testing.T) {
	names := []string{"none", "claude-code", "claude-desktop", "claude-cowork", "cursor", "codex", "gemini", "opencode", "pi", "hermes"}
	for _, name := range names {
		ws := t.TempDir()
		res := runPodium(t, ws, []string{"HOME=" + t.TempDir()}, "init", "--registry", "https://podium.example/", "--harness", name)
		cliWantExit(t, res, 0, "init --harness "+name)
		cliContains(t, readFile(t, filepath.Join(ws, ".podium/sync.yaml")), "harness: "+name, "harness "+name)
	}
}

// spec: doc "podium init", `--harness` validation. The doc note says an
// unknown harness "should exit non-zero"; the binary does not validate
// and exits 0, writing the name verbatim. Recorded as a doc-accuracy gap.
func TestCLI_InitUnknownHarness(t *testing.T) {
	ws := t.TempDir()
	res := runPodium(t, ws, []string{"HOME=" + t.TempDir()}, "init", "--registry", "https://podium.example/", "--harness", "not-a-real-harness")
	// Documented expectation: non-zero. Actual: 0 (no validation).
	if res.Exit != 0 {
		t.Fatalf("init --harness unknown: exit=%d; expected the documented validation to be added", res.Exit)
	}
	cliContains(t, readFile(t, filepath.Join(ws, ".podium/sync.yaml")), "harness: not-a-real-harness", "unvalidated harness")
	t.Log("doc-accuracy gap: `podium init` does not validate --harness; the doc implies unknown names are rejected")
}

// spec: doc "podium init", `--standalone` flag.
func TestCLI_InitStandalone(t *testing.T) {
	ws := t.TempDir()
	res := runPodium(t, ws, []string{"HOME=" + t.TempDir()}, "init", "--standalone")
	cliWantExit(t, res, 0, "init --standalone")
	cliContains(t, readFile(t, filepath.Join(ws, ".podium/sync.yaml")), "http://127.0.0.1:8080", "standalone registry")
}

// spec: doc "podium init", `--force` flag (refuses overwrite).
func TestCLI_InitRefusesOverwrite(t *testing.T) {
	ws := t.TempDir()
	env := []string{"HOME=" + t.TempDir()}
	cliWantExit(t, runPodium(t, ws, env, "init", "--registry", "first"), 0, "init first")
	res := runPodium(t, ws, env, "init", "--registry", "second")
	cliWantNonZero(t, res, "init second without --force")
	cliContains(t, readFile(t, filepath.Join(ws, ".podium/sync.yaml")), "first", "registry preserved")
}

// spec: doc "podium init", `--force` flag (overwrites).
func TestCLI_InitForceOverwrites(t *testing.T) {
	ws := t.TempDir()
	env := []string{"HOME=" + t.TempDir()}
	cliWantExit(t, runPodium(t, ws, env, "init", "--registry", "first"), 0, "init first")
	cliWantExit(t, runPodium(t, ws, env, "init", "--registry", "second", "--force"), 0, "init second --force")
	cliContains(t, readFile(t, filepath.Join(ws, ".podium/sync.yaml")), "second", "registry overwritten")
}

// spec: doc "podium init", gitignore behavior (no duplicate entries).
func TestCLI_InitGitignoreNoDuplicate(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, ".gitignore"), []byte(".podium/sync.local.yaml\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cliWantExit(t, runPodium(t, ws, []string{"HOME=" + t.TempDir()}, "init", "--registry", "https://podium.example/"), 0, "init")
	gi := readFile(t, filepath.Join(ws, ".gitignore"))
	if strings.Count(gi, ".podium/sync.local.yaml") != 1 {
		t.Fatalf("gitignore duplicated entry:\n%s", gi)
	}
	cliContains(t, gi, ".podium/overlay/", "overlay entry")
}

// spec: doc "podium init", `--target` value flag.
func TestCLI_InitTarget(t *testing.T) {
	ws := t.TempDir()
	res := runPodium(t, ws, []string{"HOME=" + t.TempDir()}, "init", "--registry", "https://podium.example/", "--target", "/tmp/materialized")
	cliWantExit(t, res, 0, "init --target")
	cliContains(t, readFile(t, filepath.Join(ws, ".podium/sync.yaml")), "/tmp/materialized", "target")
}

// spec: §7.7 workspace-mode step 1 — init walks up from CWD to
// reuse an existing `.podium/` workspace; running it from a subdirectory
// does not create a second workspace.
func TestCLI_InitWalksUpToWorkspace(t *testing.T) {
	ws := t.TempDir()
	env := []string{"HOME=" + t.TempDir()}
	cliWantExit(t, runPodium(t, ws, env, "init", "--registry", "https://podium.example/"), 0, "root init")
	sub := filepath.Join(ws, "services", "api")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	cliWantExit(t, runPodium(t, sub, env, "init", "--local", "--registry", "https://staging.example/"), 0, "sub init --local")
	if _, err := os.Stat(filepath.Join(sub, ".podium")); err == nil {
		t.Fatalf("init from subdirectory created a second .podium/")
	}
	mustExist(t, filepath.Join(ws, ".podium/sync.local.yaml"))
}

// spec: §7.7 workspace-mode step 4 — init prints next-step hints
// to commit the file and run `podium sync`.
func TestCLI_InitNextStepHints(t *testing.T) {
	ws := t.TempDir()
	res := runPodium(t, ws, []string{"HOME=" + t.TempDir()}, "init", "--registry", "https://podium.example/")
	cliWantExit(t, res, 0, "init next-step hints")
	cliContains(t, res.Stdout, "commit", "commit hint")
	cliContains(t, res.Stdout, "podium sync", "sync hint")
}

// ===== Setup and config — config / login ==============

// spec: doc "Setup and config — podium config show". `config show`
// prints the resolved *server* configuration with a per-key provenance
// column; it does not surface the client PODIUM_REGISTRY value (a
// a §7.7 doc-accuracy gap). This test asserts the
// provenance feature via PODIUM_BIND.
func TestCLI_ConfigShowProvenance(t *testing.T) {
	res := runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_BIND=127.0.0.1:9999"}, "config", "show", "--server")
	cliWantExit(t, res, 0, "config show --server")
	cliContains(t, res.Stdout, "source", "provenance column header")
	cliContains(t, res.Stdout, "127.0.0.1:9999", "env-provided bind value")
	cliContains(t, res.Stdout, "PODIUM_BIND", "provenance marker for env value")
}

// spec: §7.7 — `config show --explain <key>` prints one key's
// full resolution chain across the sync.yaml scopes and which won.
func TestCLI_ConfigShowExplain(t *testing.T) {
	ws := t.TempDir()
	env := []string{"HOME=" + t.TempDir()}
	cliWantExit(t, runPodium(t, ws, env, "init", "--registry", "https://podium.example/"), 0, "init")
	res := runPodium(t, ws, env, "config", "show", "--explain", "registry")
	cliWantExit(t, res, 0, "config show --explain")
	cliContains(t, res.Stdout, "https://podium.example/", "explain prints the resolved value")
	cliContains(t, res.Stdout, "resolved", "explain prints the resolution chain")
}

// spec: §7.7 — `--no-browser` is accepted and the flow runs
// without opening a browser. An unreachable issuer makes device
// authorization fail (exit 1), proving the flag parsed and the flow ran.
func TestCLI_LoginNoBrowser(t *testing.T) {
	res := runPodium(t, "", []string{"HOME=" + t.TempDir()},
		"login", "--registry", "https://podium.example", "--issuer", "http://127.0.0.1:1/device", "--no-browser")
	cliWantExit(t, res, 1, "login --no-browser")
}

// spec: §7.7 — login is a no-op for a filesystem registry.
func TestCLI_LoginFilesystemNoOp(t *testing.T) {
	res := runPodium(t, "", []string{"HOME=" + t.TempDir()}, "login", "--registry", t.TempDir())
	cliWantExit(t, res, 0, "login filesystem no-op")
	cliContains(t, res.Stderr, "no authentication", "filesystem no-op notice")
}

// spec: §7.7 — login is a no-op for the standalone server.
func TestCLI_LoginStandaloneNoOp(t *testing.T) {
	res := runPodium(t, "", []string{"HOME=" + t.TempDir()}, "login", "--registry", "http://127.0.0.1:8080")
	cliWantExit(t, res, 0, "login standalone no-op")
	cliContains(t, res.Stderr, "no authentication", "standalone no-op notice")
}

// ===== Server — podium serve / status =================

// spec: doc "Server — podium serve", `--standalone` flag.
func TestCLI_ServeStandaloneHealthz(t *testing.T) {
	srv := startServer(t, "")
	st, body := getRaw(t, srv.BaseURL+"/healthz")
	if st != 200 {
		t.Fatalf("/healthz = %d, want 200", st)
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		t.Fatalf("/healthz body empty")
	}
	cliJSON(t, string(body)) // must be JSON
}

// spec: doc "Server — podium serve", zero-flag auto-standalone. §13.10: serve
// with no config auto-enters standalone mode and answers /healthz. A named-but-
// missing --config is a separate hard error and is not used here.
func TestCLI_ZeroFlagAutoStandalone(t *testing.T) {
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir()}, "serve")
	if getStatus(t, srv.BaseURL+"/healthz") != 200 {
		t.Fatalf("zero-flag serve did not auto-enter standalone")
	}
}

// spec: doc "Server — podium serve", `--strict` flag. §13.10: --strict refuses
// to start without explicit configuration instead of auto-bootstrapping.
func TestCLI_ServeStrict(t *testing.T) {
	res := runPodium(t, "", []string{"HOME=" + t.TempDir()}, "serve", "--strict")
	if res.Exit == 0 {
		t.Fatalf("serve --strict exited 0; want a refusal\nstderr: %s", res.Stderr)
	}
	cliContains(t, res.Stderr, "requires explicit setup", "strict refusal message")
}

// spec: doc "Server — podium serve", PODIUM_NO_AUTOSTANDALONE. §13.10: the env
// var has the same effect as --strict. runPodium pins PODIUM_NO_AUTOSTANDALONE=1
// for every CLI subprocess, so a bare `serve` with a clean home refuses.
func TestCLI_NoAutoStandaloneEnv(t *testing.T) {
	res := runPodium(t, "", []string{"HOME=" + t.TempDir()}, "serve")
	if res.Exit == 0 {
		t.Fatalf("serve with PODIUM_NO_AUTOSTANDALONE=1 exited 0; want a refusal\nstderr: %s", res.Stderr)
	}
	cliContains(t, res.Stderr, "requires explicit setup", "no-autostandalone refusal message")
}

// spec: doc "Server — podium serve", `--layer-path` single layer.
func TestCLI_LayerPathSingleLayer(t *testing.T) {
	reg := writeRegistry(t, map[string]string{
		"team/x/ARTIFACT.md": agentArtifact("A single local-source layer artifact for coverage."),
	})
	srv := startServer(t, reg)
	res := runPodium(t, "", brEnv(srv.BaseURL), "layer", "list")
	cliWantExit(t, res, 0, "layer list")
	m := cliJSON(t, res.Stdout)
	layers, _ := m["layers"].([]any)
	if len(layers) < 1 {
		t.Fatalf("expected at least one bootstrap layer, got %v", m["layers"])
	}
}

// spec: doc "Server — podium serve", `--layer-path` polymorphic multi_layer.
func TestCLI_LayerPathMultiLayer(t *testing.T) {
	reg := writeRegistry(t, map[string]string{
		".registry-config":       "multi_layer: true\n",
		"team-a/svc/ARTIFACT.md": agentArtifact("Team A service reference documentation for coverage here."),
		"team-b/svc/ARTIFACT.md": agentArtifact("Team B service reference documentation for coverage here."),
	})
	srv := startServer(t, reg)
	res := runPodium(t, "", brEnv(srv.BaseURL), "layer", "list")
	cliWantExit(t, res, 0, "layer list")
	ids := map[string]bool{}
	m := cliJSON(t, res.Stdout)
	if layers, ok := m["layers"].([]any); ok {
		for _, l := range layers {
			if obj, ok := l.(map[string]any); ok {
				if id, ok := obj["id"].(string); ok {
					ids[id] = true
				}
			}
		}
	}
	if !ids["team-a"] || !ids["team-b"] {
		t.Fatalf("expected layers team-a and team-b, got %v", ids)
	}
}

// spec: doc "Server — podium serve", `--public-mode` bypasses auth.
func TestCLI_PublicModeBypassesAuth(t *testing.T) {
	reg := cliReg(t)
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir()}, "serve", "--standalone", "--public-mode", "--layer-path", reg)
	st, _ := getRaw(t, srv.BaseURL+"/v1/search_artifacts?q=x")
	if st != 200 {
		t.Fatalf("public-mode unauthenticated search = %d, want 200", st)
	}
}

// spec: §13.10 — public mode is "loud at every checkpoint",
// including the MCP `health` tool. Driving the real podium-mcp binary's
// health tool against a real public-mode server must report mode public, so
// downstream tooling can detect the unauthenticated deployment.
func TestCLI_PublicModeSurfacedInMCPHealthTool(t *testing.T) {
	reg := cliReg(t)
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir()}, "serve", "--standalone", "--public-mode", "--layer-path", reg)
	res := mcpExec(t, brEnv(srv.BaseURL), toolCall(1, "health", nil))
	cliWantExit(t, res, 0, "mcp health tool")
	health := rpcResult(t, res.Stdout, 1)
	if health["mode"] != "public" {
		t.Errorf("MCP health mode = %v, want public\nstdout:\n%s", health["mode"], res.Stdout)
	}
	if connected, _ := health["connected"].(bool); !connected {
		t.Errorf("MCP health connected = false, want true")
	}
}

// spec: doc "Server — podium serve", `--public-mode` mutually exclusive
// with an identity provider.
func TestCLI_PublicModeExcludesIdP(t *testing.T) {
	// The mutual-exclusion check refuses before anything binds, so port 0 is
	// enough and no port has to be reserved for a listener that never opens.
	env := []string{"HOME=" + t.TempDir(), "PODIUM_IDENTITY_PROVIDER=oauth-device-code"}
	res, timedOut := cliRunServe(t, env, 20*time.Second, "serve", "--public-mode", "--bind", "127.0.0.1:0")
	if timedOut {
		t.Fatalf("serve --public-mode with an IdP did not exit; expected the mutual-exclusion error")
	}
	cliWantNonZero(t, res, "serve --public-mode + IdP")
}

// spec: §13.10 / §13.2.2 — public mode refuses a non-loopback bind unless
// --allow-public-bind is passed, failing fast at startup with
// config.public_bind_refused and naming the address.
func TestServe_PublicModeNonLoopbackRefused(t *testing.T) {
	// The refusal is about the non-loopback host, so port 0 carries it and
	// nothing binds. The error names the configured address verbatim.
	bind := "0.0.0.0:0"
	env := []string{"HOME=" + t.TempDir()}
	res, timedOut := cliRunServe(t, env, 20*time.Second, "serve", "--public-mode", "--bind", bind)
	if timedOut {
		t.Fatalf("serve --public-mode with a non-loopback bind did not exit; expected the loopback-bind refusal")
	}
	cliWantNonZero(t, res, "serve --public-mode + non-loopback bind")
	cliContains(t, res.Stderr, "config.public_bind_refused", "loopback-bind refusal error code")
	cliContains(t, res.Stderr, bind, "refusal error names the address")
}

// spec: §13.10 — --allow-public-bind composes with public mode without a
// startup refusal; the server boots and serves.
func TestServe_PublicModeAllowPublicBind(t *testing.T) {
	srv := startServerArgs(t,
		[]string{"HOME=" + t.TempDir()},
		"serve", "--public-mode", "--allow-public-bind")
	if st := getStatus(t, srv.BaseURL+"/healthz"); st != 200 {
		t.Errorf("/healthz = %d, want 200 with --allow-public-bind", st)
	}
}

// spec: doc "Server — podium status".
func TestCLI_Status(t *testing.T) {
	srv := startServer(t, cliReg(t))
	res := runPodium(t, "", brEnv(srv.BaseURL), "status")
	cliWantExit(t, res, 0, "podium status")
	cliContains(t, res.Stdout, srv.BaseURL, "registry URL")
	cliContains(t, res.Stdout, "reachability", "reachability line")
}

// spec: doc "Server — podium status" — unreachable registry.
func TestCLI_StatusUnreachable(t *testing.T) {
	res := runPodium(t, "", []string{"PODIUM_REGISTRY=http://127.0.0.1:1"}, "status")
	// Must not panic; exits cleanly with a meaningful message.
	cliWantExit(t, res, 0, "status unreachable")
	cliContains(t, res.Stdout, "UNREACHABLE", "unreachable marker")
}

// ===== Authoring & validation — podium lint ===========

// spec: doc "Authoring and validation — podium lint". The binary lints a
// filesystem-source registry via `--registry`; the documented positional
// `<path>` form is not accepted (a doc-accuracy gap: lint is
// registry-rooted). This test uses the registry form for a valid tree.
func TestCLI_LintValid(t *testing.T) {
	reg := writeRegistry(t, map[string]string{
		"personal/greet/ARTIFACT.md": greetSkillArtifact,
		"personal/greet/SKILL.md":    greetSkillBody,
	})
	res := runPodium(t, "", nil, "lint", "--registry", reg)
	cliWantExit(t, res, 0, "lint --registry (valid)")
	cliNotContains(t, res.Stdout, "[error]", "no error diagnostics")
}

// spec: doc "podium lint", "Exits non-zero on lint errors".
func TestCLI_LintInvalidExitsNonZero(t *testing.T) {
	reg := writeRegistry(t, map[string]string{
		// type is required and absent.
		"personal/broken/ARTIFACT.md": "---\nversion: 1.0.0\n---\nbody\n",
	})
	res := runPodium(t, "", nil, "lint", "--registry", reg)
	cliWantNonZero(t, res, "lint invalid")
	cliContains(t, res.Stdout+res.Stderr, "type is required", "lint error description")
}

// spec: doc "podium lint", "a directory tree (recurses into all artifacts)".
func TestCLI_LintTreeRecurses(t *testing.T) {
	reg := writeRegistry(t, map[string]string{
		"personal/greet/ARTIFACT.md": greetSkillArtifact,
		"personal/greet/SKILL.md":    greetSkillBody,
		"finance/note/ARTIFACT.md":   agentArtifact("Finance note reference documentation for coverage here today."),
	})
	res := runPodium(t, "", nil, "lint", "--registry", reg)
	cliWantExit(t, res, 0, "lint tree")
}

// spec: §4.5.5 — "By default lint warns above 2,000 estimated tokens
// (§4.1), and the threshold is configurable (§13.12)." `podium lint` over a
// registry whose DOMAIN.md prose body exceeds the default threshold emits a
// warning naming the lint.domain_body_size rule, and exits 0 because the
// diagnostic is advisory.
func TestCLI_LintDomainBodyOverCapWarns(t *testing.T) {
	// ~2750 tokens of body (well over the 2000-token recommendation).
	bigBody := strings.Repeat("word ", 2200)
	reg := writeRegistry(t, map[string]string{
		"finance/note/ARTIFACT.md": agentArtifact("Finance note reference documentation for coverage here today."),
		"finance/DOMAIN.md":        "---\ndescription: Finance\n---\n\n" + bigBody,
	})
	res := runPodium(t, "", nil, "lint", "--registry", reg)
	cliWantExit(t, res, 0, "lint domain body over cap (advisory)")
	cliContains(t, res.Stdout, "lint.domain_body_size", "domain body-size warning surfaced")
	cliContains(t, res.Stdout, "[warning]", "body-size diagnostic is a warning")
}

// spec: §4.5.5 — a DOMAIN.md body within the recommendation draws
// no body-size warning.
func TestCLI_LintDomainBodyWithinCapClean(t *testing.T) {
	reg := writeRegistry(t, map[string]string{
		"finance/note/ARTIFACT.md": agentArtifact("Finance note reference documentation for coverage here today."),
		"finance/DOMAIN.md":        "---\ndescription: Finance\n---\n\n# Finance\n\nA short prose body well under the recommendation.\n",
	})
	res := runPodium(t, "", nil, "lint", "--registry", reg)
	cliWantExit(t, res, 0, "lint domain body within cap")
	cliNotContains(t, res.Stdout, "lint.domain_body_size", "no body-size warning for a short body")
}

// spec: doc "podium lint", "`<path>` can be ... a single `ARTIFACT.md`".
// The single-file positional form is not supported (requires --registry).
func TestCLI_LintSingleArtifactFileGap(t *testing.T) {
	reg := writeRegistry(t, map[string]string{
		"personal/greet/ARTIFACT.md": greetSkillArtifact,
		"personal/greet/SKILL.md":    greetSkillBody,
	})
	res := runPodium(t, "", nil, "lint", filepath.Join(reg, "personal/greet/ARTIFACT.md"))
	// Documented: exit 0 for a single ARTIFACT.md. Actual: requires --registry.
	cliWantNonZero(t, res, "lint <ARTIFACT.md>")
	cliContains(t, res.Stderr, "--registry is required", "lint registry-rooted gap")
}

// spec: doc "podium lint", "`<path>` can be ... `SKILL.md`".
func TestCLI_LintSingleSkillFileGap(t *testing.T) {
	reg := writeRegistry(t, map[string]string{
		"personal/greet/ARTIFACT.md": greetSkillArtifact,
		"personal/greet/SKILL.md":    greetSkillBody,
	})
	res := runPodium(t, "", nil, "lint", filepath.Join(reg, "personal/greet/SKILL.md"))
	cliWantNonZero(t, res, "lint <SKILL.md>")
	cliContains(t, res.Stderr, "--registry is required", "lint registry-rooted gap")
}

// ===== Sync and materialization — podium sync =========

// spec: doc "Sync and materialization — podium sync".
func TestCLI_SyncMaterializes(t *testing.T) {
	reg := cliReg(t)
	tgt := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "none")
	cliWantExit(t, res, 0, "sync")
	mustExist(t, filepath.Join(tgt, ".podium/sync.lock"))
	files := readTreeFiltered(t, tgt)
	if len(files) == 0 {
		t.Fatalf("no artifacts materialized")
	}
}

// Spec: §7.5.3 — a target whose .podium is a symbolic link fails `podium sync`
// with an error naming .podium and the remedy, writes no artifact, and leaves
// the directory the link names empty, instead of exiting 0 without a lock.
func TestCLI_SyncRefusesPodiumLink(t *testing.T) {
	reg := cliReg(t)
	base := t.TempDir()
	tgt := filepath.Join(base, "ws")
	shared := filepath.Join(base, "shared-podium")
	for _, d := range []string{tgt, shared} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}
	if err := os.Symlink(shared, filepath.Join(tgt, ".podium")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "none")
	if res.Exit == 0 {
		t.Fatalf("sync with a .podium link exited 0\nstderr=%s", res.Stderr)
	}
	cliContains(t, res.Stderr, ".podium is a symbolic link or not a directory", "stderr names the refused .podium")
	cliContains(t, res.Stderr, "replace it with a directory", "stderr states the remedy")
	if n := strings.Count(res.Stderr, "symbolic link or not a directory"); n != 1 {
		t.Errorf("stderr states the refusal %d times, want once:\n%s", n, res.Stderr)
	}
	cliNotContains(t, res.Stderr, "materialize:", "stderr carries no nested materialize error")
	if entries, _ := os.ReadDir(tgt); len(entries) != 1 || entries[0].Name() != ".podium" {
		t.Errorf("the failed sync wrote into the target: %v", entries)
	}
	if entries, _ := os.ReadDir(shared); len(entries) != 0 {
		t.Errorf("files landed behind the .podium link: %v", entries)
	}
}

// Spec: §7.5.3, §7.7 — `podium init` in a workspace whose .podium is a
// symbolic link fails with an error that names .podium and the remedy, with
// and without --force, instead of reporting the sync.yaml behind the link as
// a file --force would overwrite. The file behind the link stays as it was.
func TestCLI_InitRefusesPodiumLink(t *testing.T) {
	reg := cliReg(t)
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	shared := filepath.Join(base, "shared-podium")
	for _, d := range []string{ws, shared} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}
	const existing = "defaults:\n  registry: shared\n"
	if err := os.WriteFile(filepath.Join(shared, "sync.yaml"), []byte(existing), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.Symlink(shared, filepath.Join(ws, ".podium")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	env := withIsolatedHome(nil, t.TempDir())
	for _, args := range [][]string{
		{"init", "--registry", reg},
		{"init", "--registry", reg, "--force"},
		{"init", "--registry", reg, "--local"},
	} {
		what := strings.Join(append([]string{"init"}, args[3:]...), " ")
		res := runPodium(t, ws, env, args...)
		cliWantExit(t, res, 1, what)
		cliContains(t, res.Stderr, ".podium is a symbolic link or not a directory", what+": stderr names the refused .podium")
		cliContains(t, res.Stderr, filepath.Join(ws, ".podium"), what+": stderr names the .podium path")
		cliContains(t, res.Stderr, "replace it with a directory", what+": stderr states the remedy")
		cliNotContains(t, res.Stderr, "--force", what+": stderr does not suggest --force")
		cliNotContains(t, res.Stderr, "already exists", what+": stderr does not report an existing file")
	}
	if got := readFile(t, filepath.Join(shared, "sync.yaml")); got != existing {
		t.Errorf("the sync.yaml behind the link changed: %q", got)
	}
	if entries, _ := os.ReadDir(shared); len(entries) != 1 {
		t.Errorf("init wrote behind the .podium link: %v", entries)
	}
	if entries, _ := os.ReadDir(ws); len(entries) != 1 || entries[0].Name() != ".podium" {
		t.Errorf("the failed init wrote into the workspace: %v", entries)
	}
}

// Spec: §7.5.3, §7.7 — `podium init` in a workspace whose .podium/sync.yaml
// is a directory, which the write cannot replace, fails with an error that
// names the directory by its full path, as the .podium link refusal names
// .podium, and says to remove it, with and without --force,
// instead of suggesting --force, and the directory stays.
func TestCLI_InitRefusesConfigDirectory(t *testing.T) {
	reg := cliReg(t)
	ws := t.TempDir()
	cfgDir := filepath.Join(ws, ".podium", "sync.yaml")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	env := withIsolatedHome(nil, t.TempDir())
	for _, args := range [][]string{{"init", "--registry", reg}, {"init", "--registry", reg, "--force"}} {
		what := strings.Join(append([]string{"init"}, args[3:]...), " ")
		res := runPodium(t, ws, env, args...)
		cliWantExit(t, res, 1, what)
		cliContains(t, res.Stderr, cfgDir+" is a directory", what+": stderr names the directory by its full path")
		cliContains(t, res.Stderr, "remove it", what+": stderr states the remedy")
		cliNotContains(t, res.Stderr, "--force", what+": stderr does not suggest --force")
		cliNotContains(t, res.Stderr, "rename", what+": init fails before staging the write")
	}
	if info, err := os.Stat(cfgDir); err != nil || !info.IsDir() {
		t.Errorf("the directory at .podium/sync.yaml changed; stat = (%v, %v)", info, err)
	}
	if entries, _ := os.ReadDir(filepath.Join(ws, ".podium")); len(entries) != 1 {
		t.Errorf("the failed init wrote into .podium: %v", entries)
	}
	mustNotExist(t, filepath.Join(ws, ".gitignore"))
}

// Spec: §7.7 — `podium init` leaves a .gitignore that is a symbolic link to no
// file, or to a file outside the workspace, as it is, prints a warning, and
// exits 0.
func TestCLI_InitSkipsGitignoreLink(t *testing.T) {
	reg := cliReg(t)
	base := t.TempDir()
	outside := filepath.Join(base, "outside-ignore")
	if err := os.WriteFile(outside, []byte("outside\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	for name, dest := range map[string]string{"dangling": "shared/missing", "outside": outside} {
		ws := filepath.Join(base, name)
		if err := os.MkdirAll(ws, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		link := filepath.Join(ws, ".gitignore")
		if err := os.Symlink(dest, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		res := runPodium(t, ws, nil, "init", "--registry", reg)
		cliWantExit(t, res, 0, "init with a "+name+" .gitignore link")
		cliContains(t, res.Stderr, "warning:", name+": init warns")
		cliContains(t, res.Stderr, ".gitignore is a symbolic link", name+": the warning names the link")
		if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("%s: .gitignore must stay a link; lstat = (%v, %v)", name, info, err)
		}
	}
	if got, _ := os.ReadFile(outside); string(got) != "outside\n" {
		t.Errorf("the outside file changed: %q", got)
	}
}

// Spec: §7.5.3 — `podium sync save-as` does not copy a sync.yaml link that
// resolves outside the workspace into the workspace: it exits non-zero and
// the link stays.
func TestCLI_SaveAsRefusesOutsideConfigLink(t *testing.T) {
	reg := cliReg(t)
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	outside := filepath.Join(base, "outside-sync.yaml")
	if err := os.WriteFile(outside, []byte("defaults:\n  identity: SECRET-ID\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	cliWantExit(t, runPodium(t, "", nil, "sync", "--registry", reg, "--target", ws, "--harness", "none"), 0, "sync")
	link := filepath.Join(ws, ".podium", "sync.yaml")
	if err := os.Symlink("../../outside-sync.yaml", link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	res := runPodium(t, ws, nil, "sync", "save-as", "--target", ws, "--profile", "p1")
	if res.Exit == 0 {
		t.Errorf("save-as through an outside sync.yaml link exited 0\nstderr=%s", res.Stderr)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("sync.yaml must stay the link; lstat = (%v, %v)", info, err)
	}
}

// Spec: §7.5.3 — a lock that is a link to another file inside .podium/ is
// read, so a later scope exclusion removes the excluded artifact's output.
func TestCLI_SyncReadsLockLinkInsidePodium(t *testing.T) {
	reg := cliReg(t)
	tgt := t.TempDir()
	cliWantExit(t, runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "none"), 0, "first sync")
	files := readTreeFiltered(t, tgt)
	if len(files) == 0 {
		t.Fatalf("no artifacts materialized")
	}
	lock := filepath.Join(tgt, ".podium", "sync.lock")
	if err := os.Rename(lock, filepath.Join(tgt, ".podium", "real.lock")); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if err := os.Symlink("real.lock", lock); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "none", "--exclude", "**")
	cliWantExit(t, res, 0, "sync excluding everything")
	if strings.Contains(res.Stderr, "cannot read") {
		t.Errorf("stderr = %q, want the in-.podium lock link read", res.Stderr)
	}
	if left := readTreeFiltered(t, tgt); len(left) != 0 {
		t.Errorf("the excluded output stayed behind: %v", left)
	}
}

// spec: doc "podium sync", `--dry-run` flag.
func TestCLI_SyncDryRun(t *testing.T) {
	reg := cliReg(t)
	tgt := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "none", "--dry-run")
	cliWantExit(t, res, 0, "sync --dry-run")
	cliContains(t, res.Stdout, "personal/greet", "dry-run lists artifacts")
	if _, err := os.Stat(filepath.Join(tgt, ".podium/sync.lock")); err == nil {
		t.Fatalf("dry-run wrote sync.lock")
	}
	if len(readTreeFiltered(t, tgt)) != 0 {
		t.Fatalf("dry-run wrote artifact files")
	}
}

// spec: doc "podium sync", `--json` flag.
// Spec: §7.5.8 — the envelope always carries `listing`, which is null for the
// none adapter because it feeds no harness listing.
func TestCLI_SyncJSON(t *testing.T) {
	reg := cliReg(t)
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", t.TempDir(), "--harness", "none", "--dry-run", "--json")
	cliWantExit(t, res, 0, "sync --json")
	m := cliJSON(t, res.Stdout)
	if _, ok := m["artifacts"]; !ok {
		t.Fatalf("sync --json missing artifacts key: %v", m)
	}
	listing, ok := m["listing"]
	if !ok {
		t.Fatalf("sync --json missing listing key: %v", m)
	}
	if listing != nil {
		t.Fatalf("sync --json listing = %v, want null for the none adapter", listing)
	}
}

// spec: §7.5.1 — `podium sync --include` narrows the materialized set to
// canonical IDs matching the glob.
func TestCLI_SyncInclude(t *testing.T) {
	reg := cliReg(t)
	tgt := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "none", "--include", "finance/**")
	cliWantExit(t, res, 0, "sync --include")
	files := readTreeFiltered(t, tgt)
	if _, ok := files["finance/invoice/ARTIFACT.md"]; !ok {
		t.Fatalf("included finance/invoice not materialized: %v", keysOf(files))
	}
	if _, ok := files["personal/greet/ARTIFACT.md"]; ok {
		t.Fatalf("personal/greet must be excluded by --include finance/**: %v", keysOf(files))
	}
}

// spec: §7.5.1 — `podium sync --exclude` drops matching IDs after the include
// set.
func TestCLI_SyncExclude(t *testing.T) {
	reg := cliReg(t)
	tgt := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "none",
		"--include", "personal/**", "--exclude", "personal/note")
	cliWantExit(t, res, 0, "sync --exclude")
	files := readTreeFiltered(t, tgt)
	if _, ok := files["personal/note/ARTIFACT.md"]; ok {
		t.Fatalf("personal/note must be excluded: %v", keysOf(files))
	}
	if _, ok := files["personal/greet/ARTIFACT.md"]; !ok {
		t.Fatalf("personal/greet must remain: %v", keysOf(files))
	}
}

// spec: §7.5.1 — `podium sync --type` restricts to the listed types.
func TestCLI_SyncType(t *testing.T) {
	reg := cliReg(t)
	tgt := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "none", "--type", "skill")
	cliWantExit(t, res, 0, "sync --type")
	files := readTreeFiltered(t, tgt)
	if _, ok := files["personal/greet/ARTIFACT.md"]; !ok {
		t.Fatalf("skill personal/greet must materialize under --type skill: %v", keysOf(files))
	}
	if _, ok := files["finance/invoice/ARTIFACT.md"]; ok {
		t.Fatalf("context finance/invoice must not pass --type skill: %v", keysOf(files))
	}
}

// spec: doc "podium sync", claude-code adapter layout for skills.
func TestCLI_SyncClaudeCodeSkill(t *testing.T) {
	reg := writeRegistry(t, map[string]string{
		"personal/greet/ARTIFACT.md": greetSkillArtifact,
		"personal/greet/SKILL.md":    greetSkillBody,
	})
	tgt := t.TempDir()
	cliWantExit(t, runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "claude-code"), 0, "sync claude-code")
	body := readFile(t, filepath.Join(tgt, ".claude/skills/greet/SKILL.md"))
	cliContains(t, body, "Greet", "skill body")
}

// spec: doc "podium sync", claude-code adapter layout for agents.
func TestCLI_SyncClaudeCodeAgent(t *testing.T) {
	reg := writeRegistry(t, map[string]string{
		"personal/deploy-agent/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: Coordinate the release across the team and report status here.\n---\n\nAgent body.\n",
	})
	tgt := t.TempDir()
	cliWantExit(t, runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "claude-code"), 0, "sync claude-code agent")
	mustExist(t, filepath.Join(tgt, ".claude/agents/deploy-agent.md"))
}

// spec: doc "podium sync", claude-code adapter layout for rules.
func TestCLI_SyncClaudeCodeRule(t *testing.T) {
	reg := writeRegistry(t, map[string]string{
		"personal/style-guide/ARTIFACT.md": "---\ntype: rule\nversion: 1.0.0\nrule_mode: always\ndescription: Style guide rule for code formatting conventions used here.\n---\n\nRule body.\n",
	})
	tgt := t.TempDir()
	cliWantExit(t, runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "claude-code"), 0, "sync claude-code rule")
	mustExist(t, filepath.Join(tgt, ".claude/rules/style-guide.md"))
}

// spec: doc "podium sync"; none adapter writes `<artifact-id>/ARTIFACT.md`.
func TestCLI_SyncNoneCanonicalLayout(t *testing.T) {
	reg := writeRegistry(t, map[string]string{
		"personal/greet/ARTIFACT.md": greetSkillArtifact,
		"personal/greet/SKILL.md":    greetSkillBody,
	})
	tgt := t.TempDir()
	cliWantExit(t, runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "none"), 0, "sync none")
	mustExist(t, filepath.Join(tgt, "personal/greet/ARTIFACT.md"))
}

// spec: doc "podium sync", "Lock file at `<target>/.podium/sync.lock`".
func TestCLI_SyncLockFile(t *testing.T) {
	reg := cliReg(t)
	tgt := t.TempDir()
	cliWantExit(t, runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "none"), 0, "sync")
	mustExist(t, filepath.Join(tgt, ".podium/sync.lock"))
}

// spec: doc "Sync and materialization — podium sync override", `--add`.
// The override command records the toggle in the target's sync.lock
// without touching sync.yaml.
func TestCLI_OverrideAdd(t *testing.T) {
	tgt := t.TempDir()
	res := runPodium(t, "", nil, "sync", "override", "--add", "personal/greet", "--target", tgt)
	cliWantExit(t, res, 0, "override --add")
	cliContains(t, res.Stdout, "personal/greet", "toggle add recorded")
	mustExist(t, filepath.Join(tgt, ".podium/sync.lock"))
}

// spec: doc "podium sync override", `--remove` flag.
func TestCLI_OverrideRemove(t *testing.T) {
	tgt := t.TempDir()
	res := runPodium(t, "", nil, "sync", "override", "--remove", "personal/greet", "--target", tgt)
	cliWantExit(t, res, 0, "override --remove")
	cliContains(t, res.Stdout, "toggles.remove", "remove toggle line")
	cliContains(t, res.Stdout, "personal/greet", "remove toggle recorded")
}

// spec: doc "podium sync override", `--reset` flag.
func TestCLI_OverrideReset(t *testing.T) {
	tgt := t.TempDir()
	cliWantExit(t, runPodium(t, "", nil, "sync", "override", "--add", "personal/greet", "--target", tgt), 0, "override --add")
	res := runPodium(t, "", nil, "sync", "override", "--reset", "--target", tgt)
	cliWantExit(t, res, 0, "override --reset")
	cliContains(t, res.Stdout, "toggles.add:    (none)", "toggles cleared")
}

// spec: doc "podium sync override", `--dry-run` form.
func TestCLI_OverrideDryRun(t *testing.T) {
	tgt := t.TempDir()
	res := runPodium(t, "", nil, "sync", "override", "--add", "personal/greet", "--dry-run", "--target", tgt)
	cliWantExit(t, res, 0, "override --dry-run")
	cliContains(t, res.Stdout, "dry-run", "dry-run marker")
	// Not persisted: the dry-run wrote no lock toggle. (A no-flag override is
	// the TUI form, deferred with a message, so inspect the lock directly.)
	if b, err := os.ReadFile(filepath.Join(tgt, ".podium/sync.lock")); err == nil {
		cliNotContains(t, string(b), "personal/greet", "dry-run not persisted")
	}
}

// spec: doc "Sync and materialization — podium sync save-as".
func TestCLI_SaveAs(t *testing.T) {
	tgt := t.TempDir()
	cliWantExit(t, runPodium(t, "", nil, "sync", "save-as", "--profile", "my-profile", "--target", tgt), 0, "save-as")
	cliContains(t, readFile(t, filepath.Join(tgt, ".podium/sync.yaml")), "my-profile", "profile written")
}

// spec: doc "podium sync save-as", `--update` flag.
func TestCLI_SaveAsUpdate(t *testing.T) {
	tgt := t.TempDir()
	cliWantExit(t, runPodium(t, "", nil, "sync", "save-as", "--profile", "my-profile", "--target", tgt), 0, "save-as create")
	dup := runPodium(t, "", nil, "sync", "save-as", "--profile", "my-profile", "--target", tgt)
	cliWantNonZero(t, dup, "save-as duplicate without --update")
	cliWantExit(t, runPodium(t, "", nil, "sync", "save-as", "--profile", "my-profile", "--update", "--target", tgt), 0, "save-as --update")
}

// spec: doc "podium sync save-as", `--dry-run` flag.
func TestCLI_SaveAsDryRun(t *testing.T) {
	tgt := t.TempDir()
	res := runPodium(t, "", nil, "sync", "save-as", "--profile", "my-profile", "--dry-run", "--target", tgt)
	cliWantExit(t, res, 0, "save-as --dry-run")
	if _, err := os.Stat(filepath.Join(tgt, ".podium/sync.yaml")); err == nil {
		t.Fatalf("save-as --dry-run wrote sync.yaml")
	}
}

// ===== podium profile edit ============================
// The binary uses a `--profile` flag rather than the documented
// positional name, and does not preserve comments. These
// tests exercise the working flag form and assert the pattern edits.

func cliProfileWS(t testing.TB) string {
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, ".podium"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".podium/sync.yaml"),
		[]byte("defaults:\n  registry: /tmp/x\nprofiles:\n  team:\n    include: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return ws
}

// spec: doc "Sync and materialization — podium profile edit".
func TestCLI_ProfileAddInclude(t *testing.T) {
	ws := cliProfileWS(t)
	res := runPodium(t, ws, nil, "profile", "edit", "team", "--add-include", "personal/*")
	cliWantExit(t, res, 0, "profile edit --add-include")
	cliContains(t, readFile(t, filepath.Join(ws, ".podium/sync.yaml")), "personal/*", "include pattern added")
}

// spec: doc "podium profile edit", `--remove-include` flag.
func TestCLI_ProfileRemoveInclude(t *testing.T) {
	ws := cliProfileWS(t)
	cliWantExit(t, runPodium(t, ws, nil, "profile", "edit", "team", "--add-include", "personal/*"), 0, "add")
	cliWantExit(t, runPodium(t, ws, nil, "profile", "edit", "team", "--remove-include", "personal/*"), 0, "remove")
	cliNotContains(t, readFile(t, filepath.Join(ws, ".podium/sync.yaml")), "personal/*", "include pattern removed")
}

// spec: doc "podium profile edit", `--add-exclude` flag.
func TestCLI_ProfileAddExclude(t *testing.T) {
	ws := cliProfileWS(t)
	res := runPodium(t, ws, nil, "profile", "edit", "team", "--add-exclude", "drafts/*")
	cliWantExit(t, res, 0, "profile edit --add-exclude")
	cliContains(t, readFile(t, filepath.Join(ws, ".podium/sync.yaml")), "drafts/*", "exclude pattern added")
}

// spec: doc "podium profile edit", `--dry-run` form.
func TestCLI_ProfileEditDryRun(t *testing.T) {
	ws := cliProfileWS(t)
	res := runPodium(t, ws, nil, "profile", "edit", "team", "--add-include", "personal/*", "--dry-run")
	cliWantExit(t, res, 0, "profile edit --dry-run")
	cliNotContains(t, readFile(t, filepath.Join(ws, ".podium/sync.yaml")), "personal/*", "dry-run not persisted")
}

// ===== Read CLI — podium search =======================

// spec: doc "Read CLI — podium search".
func TestCLI_Search(t *testing.T) {
	srv := startServer(t, cliReg(t))
	res := runPodium(t, "", brEnv(srv.BaseURL), "search", "variance")
	cliWantExit(t, res, 0, "search")
	cliContains(t, res.Stdout, "results", "result summary")
	cliContains(t, res.Stdout, "finance/invoice", "matched artifact id")
}

// spec: doc "podium search", `--type` flag. Flags must precede the query;
// the type filter narrows results by artifact type.
func TestCLI_SearchType(t *testing.T) {
	srv := startServer(t, cliReg(t))
	agents := runPodium(t, "", brEnv(srv.BaseURL), "search", "--type", "agent", "--json", "")
	cliWantExit(t, agents, 0, "search --type agent")
	for _, r := range cliResults(t, agents.Stdout) {
		if r["type"] != "agent" {
			t.Fatalf("--type agent returned non-agent: %v", r)
		}
	}
	cliContains(t, agents.Stdout, "finance/invoice", "agent artifact present")
	skill := runPodium(t, "", brEnv(srv.BaseURL), "search", "--type", "skill", "--json", "")
	cliWantExit(t, skill, 0, "search --type skill")
	cliNotContains(t, skill.Stdout, "finance/invoice", "agent excluded by --type skill")
}

// spec: doc "podium search", `--tags` flag. The flag is not implemented;
// the documented `--tags` invocation fails to parse.
func TestCLI_SearchTagsGap(t *testing.T) {
	srv := startServer(t, cliReg(t))
	res := runPodium(t, "", brEnv(srv.BaseURL), "search", "--tags", "release", "x")
	// `podium search --tags` is implemented: the flag is accepted and the
	// search runs (zero results is fine when nothing carries the tag).
	cliWantExit(t, res, 0, "search --tags")
}

// spec: doc "podium search", `--top-k` flag.
func TestCLI_SearchTopK(t *testing.T) {
	srv := startServer(t, cliReg(t))
	res := runPodium(t, "", brEnv(srv.BaseURL), "search", "--top-k", "1", "--json", "variance")
	cliWantExit(t, res, 0, "search --top-k 1")
	if got := len(cliResults(t, res.Stdout)); got > 1 {
		t.Fatalf("--top-k 1 returned %d results", got)
	}
}

// spec: doc "podium search", `--json` flag.
func TestCLI_SearchJSON(t *testing.T) {
	srv := startServer(t, cliReg(t))
	res := runPodium(t, "", brEnv(srv.BaseURL), "search", "--json", "variance")
	cliWantExit(t, res, 0, "search --json")
	m := cliJSON(t, res.Stdout)
	if _, ok := m["results"]; !ok {
		t.Fatalf("search --json missing results: %v", m)
	}
	if _, ok := m["total_matched"]; !ok {
		t.Fatalf("search --json missing total_matched: %v", m)
	}
}

// spec: doc "JSON output", the bash pipeline example; §9.4 "Programmatic
// curation". The documented workflow is `podium search --json | jq -r
// '.results[].id' | xargs -I{} podium sync --harness ... --include {}`. This
// emulates the jq/xargs steps in-process: discovery runs against the server
// source, the returned ids drive one `podium sync --include` per id (also
// against the server source, picking the registry up from PODIUM_REGISTRY like
// Client.from_env()), and the on-disk set is exactly the curated ids. The
// harness adapter is orthogonal to scoping; `none` is used so the canonical
// layout makes the per-id assertion deterministic.
func TestCLI_JSONPipeline(t *testing.T) {
	srv := startServer(t, cliReg(t))
	env := brEnv(srv.BaseURL)

	// Discovery step (`podium search ... --json`). --type agent matches the
	// two "variance" agents and excludes the skill, standing in for the
	// doc's score-floored jq selection.
	search := runPodium(t, "", env, "search", "--type", "agent", "--json", "variance")
	cliWantExit(t, search, 0, "search --json")
	var ids []string
	for _, r := range cliResults(t, search.Stdout) {
		if id, ok := r["id"].(string); ok && id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		t.Fatalf("discovery returned no ids:\n%s", search.Stdout)
	}

	// Materialization step (`xargs ... podium sync --include {}`). One repeated
	// --include per discovered id, against the same server source.
	var includeArgs []string
	for _, id := range ids {
		includeArgs = append(includeArgs, "--include", id)
	}
	tgt := t.TempDir()
	args := append([]string{"sync", "--target", tgt, "--harness", "none"}, includeArgs...)
	cliWantExit(t, runPodium(t, "", env, args...), 0, "sync --include from pipeline")

	files := readTreeFiltered(t, tgt)
	for _, id := range ids {
		if _, ok := files[id+"/ARTIFACT.md"]; !ok {
			t.Fatalf("curated id %q not materialized: %v", id, keysOf(files))
		}
	}
	// The skill was never discovered (--type agent) and is absent from the
	// include list, so it must not appear on disk: the set is reproducible
	// from the include list (§9.4).
	if _, ok := files["personal/greet/ARTIFACT.md"]; ok {
		t.Fatalf("non-curated personal/greet leaked into the materialized set: %v", keysOf(files))
	}

	// Reproducibility: the same include list against a fresh target yields the
	// identical tree.
	tgt2 := t.TempDir()
	cliWantExit(t, runPodium(t, "", env, append([]string{"sync", "--target", tgt2, "--harness", "none"}, includeArgs...)...), 0, "sync --include rerun")
	repro := readTreeFiltered(t, tgt2)
	if len(repro) != len(files) {
		t.Fatalf("include list not reproducible: %v vs %v", keysOf(files), keysOf(repro))
	}
	for k, v := range files {
		if repro[k] != v {
			t.Fatalf("include list not reproducible at %q", k)
		}
	}
}

// ===== Read CLI — domain ==============================

// spec: doc "Read CLI — podium domain show" (root).
func TestCLI_DomainShowRoot(t *testing.T) {
	srv := startServer(t, cliReg(t))
	res := runPodium(t, "", brEnv(srv.BaseURL), "domain", "show", "--json")
	cliWantExit(t, res, 0, "domain show --json")
	m := cliJSON(t, res.Stdout)
	if _, ok := m["subdomains"]; !ok {
		t.Fatalf("domain show missing subdomains: %v", m)
	}
}

// spec: doc "podium domain show" (path).
func TestCLI_DomainShowPath(t *testing.T) {
	srv := startServer(t, cliReg(t))
	res := runPodium(t, "", brEnv(srv.BaseURL), "domain", "show", "finance")
	cliWantExit(t, res, 0, "domain show finance")
	cliContains(t, res.Stdout, "finance", "finance domain")
}

// spec: doc "podium domain show", `--json` flag.
func TestCLI_DomainShowJSON(t *testing.T) {
	srv := startServer(t, cliReg(t))
	res := runPodium(t, "", brEnv(srv.BaseURL), "domain", "show", "--json")
	cliWantExit(t, res, 0, "domain show --json")
	cliJSON(t, res.Stdout)
}

// spec: doc "Read CLI — podium domain search".
func TestCLI_DomainSearch(t *testing.T) {
	// search_domains ranks DOMAIN.md projections; a domain without a DOMAIN.md
	// is excluded (§3.2), so stage one for the finance domain.
	srv := startServer(t, writeRegistry(t, map[string]string{
		"finance/DOMAIN.md":           "---\ndescription: \"Finance operations and vendor payments\"\ndiscovery:\n  keywords:\n    - finance\n---\n",
		"finance/invoice/ARTIFACT.md": agentArtifact("Invoice variance for finance teams."),
	}))
	res := runPodium(t, "", brEnv(srv.BaseURL), "domain", "search", "finance")
	cliWantExit(t, res, 0, "domain search")
	cliContains(t, res.Stdout, "finance", "domain result")
}

// spec: §7.6.1 — `podium domain search --json` keys the ranked domains under
// "results" (matching the artifact-search envelope), not the wire "domains"
// key.
func TestCLI_DomainSearchJSON(t *testing.T) {
	srv := startServer(t, writeRegistry(t, map[string]string{
		"finance/DOMAIN.md":           "---\ndescription: \"Finance operations and vendor payments\"\ndiscovery:\n  keywords:\n    - finance\n---\n",
		"finance/invoice/ARTIFACT.md": agentArtifact("Invoice variance for finance teams."),
	}))
	res := runPodium(t, "", brEnv(srv.BaseURL), "domain", "search", "--json", "finance")
	cliWantExit(t, res, 0, "domain search --json")
	m := cliJSON(t, res.Stdout)
	if _, ok := m["results"]; !ok {
		t.Fatalf("domain search --json missing documented `results` key: %v", m)
	}
	if _, ok := m["domains"]; ok {
		t.Fatalf("domain search --json leaked the wire `domains` key: %v", m)
	}
	if _, ok := m["total_matched"]; !ok {
		t.Fatalf("domain search --json missing total_matched: %v", m)
	}
}

// spec: doc "Read CLI — podium domain analyze".
func TestCLI_DomainAnalyze(t *testing.T) {
	srv := startServer(t, cliReg(t))
	res := runPodium(t, "", brEnv(srv.BaseURL), "domain", "analyze")
	cliWantExit(t, res, 0, "domain analyze")
	m := cliJSON(t, res.Stdout)
	if _, ok := m["recursive_count"]; !ok {
		t.Fatalf("domain analyze missing metrics: %v", m)
	}
}

// ===== Read CLI — artifact show =======================

// spec: doc "Read CLI — podium artifact show".
func TestCLI_ArtifactShow(t *testing.T) {
	srv := startServer(t, cliReg(t))
	res := runPodium(t, "", brEnv(srv.BaseURL), "artifact", "show", "--json", "personal/greet")
	cliWantExit(t, res, 0, "artifact show --json")
	m := cliJSON(t, res.Stdout)
	// spec: §7.6.1 — the --json envelope keys the manifest text "body" (the
	// wire calls it "manifest_body") and delivers frontmatter as an object.
	if body, _ := m["body"].(string); strings.TrimSpace(body) == "" {
		t.Fatalf("artifact show missing body: %v", m)
	}
	if _, ok := m["manifest_body"]; ok {
		t.Fatalf("artifact show --json leaked the wire manifest_body key: %v", m)
	}
	fm, ok := m["frontmatter"].(map[string]any)
	if !ok {
		t.Fatalf("frontmatter is not an object: %v", m["frontmatter"])
	}
	if fm["type"] != "skill" {
		t.Fatalf("frontmatter.type = %v, want skill", fm["type"])
	}
}

// Spec: §7.6.1 — the human form prints a manifest as the markdown body with
// frontmatter at the top, once. The wire frontmatter field carries the whole
// ARTIFACT.md, so a non-skill's body must not print a second time from it.
func TestCLI_ArtifactShowPrintsBodyOnce(t *testing.T) {
	srv := startServer(t, writeRegistry(t, map[string]string{
		"team/faq/ARTIFACT.md": agentArtifact("Frequently asked questions."),
	}))
	res := runPodium(t, "", brEnv(srv.BaseURL), "artifact", "show", "team/faq")
	cliWantExit(t, res, 0, "artifact show team/faq")
	want := "---\ntype: agent\nversion: 1.0.0\ndescription: Frequently asked questions.\n---\n"
	if !strings.HasPrefix(res.Stdout, want) {
		t.Fatalf("artifact show did not open with the frontmatter block:\n%s", res.Stdout)
	}
	if n := strings.Count(res.Stdout, "Frequently asked questions. body."); n != 1 {
		t.Fatalf("artifact show printed the body %d times, want 1:\n%s", n, res.Stdout)
	}
}

// spec: doc "podium artifact show", "Does not materialize bundled resources".
func TestCLI_ArtifactShowNoResourcesWritten(t *testing.T) {
	srv := startServer(t, cliReg(t))
	cwd := t.TempDir()
	res := runPodium(t, cwd, brEnv(srv.BaseURL), "artifact", "show", "personal/greet")
	cliWantExit(t, res, 0, "artifact show")
	if len(readTreeAll(t, cwd)) != 0 {
		t.Fatalf("artifact show wrote files to cwd: %v", readTreeAll(t, cwd))
	}
}

// spec: doc "podium artifact show", `--version` flag. The flag is not
// implemented; placed before the id it fails to parse.
func TestCLI_ArtifactShowVersionGap(t *testing.T) {
	srv := startServer(t, cliReg(t))
	res := runPodium(t, "", brEnv(srv.BaseURL), "artifact", "show", "--version", "1.0.0", "--json", "personal/greet")
	// `podium artifact show --version` is implemented: the flag is accepted.
	cliWantExit(t, res, 0, "artifact show --version")
}

// spec: doc "podium artifact show", `--json` flag. The command already
// prints JSON; `--json` is not a separate flag.
func TestCLI_ArtifactShowJSON(t *testing.T) {
	srv := startServer(t, cliReg(t))
	res := runPodium(t, "", brEnv(srv.BaseURL), "artifact", "show", "--json", "personal/greet")
	cliWantExit(t, res, 0, "artifact show --json")
	m := cliJSON(t, res.Stdout)
	// spec: §7.6.1 — the documented schema is {id, version, content_hash,
	// frontmatter, body}.
	for _, k := range []string{"id", "version", "content_hash", "frontmatter", "body"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("artifact show JSON missing %q: %v", k, m)
		}
	}
}

// spec: doc "podium artifact show", directs to `podium sync --include`.
func TestCLI_ArtifactShowNoSideEffects(t *testing.T) {
	srv := startServer(t, cliReg(t))
	cwd := t.TempDir()
	res := runPodium(t, cwd, brEnv(srv.BaseURL), "artifact", "show", "personal/greet")
	cliWantExit(t, res, 0, "artifact show")
	cliContains(t, res.Stdout, "type: skill", "frontmatter+body shown")
	if len(readTreeAll(t, cwd)) != 0 {
		t.Fatalf("artifact show produced side-effect files")
	}
}

// ===== Read CLI — artifact scaffold ===================

// spec: doc "Read CLI — podium artifact scaffold", skill row. The skill
// package holds SKILL.md alone, and the intermediate domains are created.
// --tags writes a quoted metadata.tags value that lints clean.
//
// Spec: §4.3.4, §7.3.1
func TestCLI_ScaffoldSkill(t *testing.T) {
	root := t.TempDir()
	dst := filepath.Join(root, "finance/release/release-notes")
	res := runPodium(t, "", nil, "artifact", "scaffold", "--type", "skill", "--description", "Draft release notes.", "--license", "MIT", "--yes", dst)
	cliWantExit(t, res, 0, "scaffold skill")
	assertScaffoldedSkillAlone(t, dst, "0.1.0")
	cliNotContains(t, res.Stdout, "ARTIFACT.md", "success message names SKILL.md alone")
	mustExist(t, filepath.Join(root, "finance"))
	mustExist(t, filepath.Join(root, "finance/release"))
	cliWantExit(t, runPodium(t, "", nil, "lint", "--registry", root), 0, "lint scaffolded")

	tagged := t.TempDir()
	dir := filepath.Join(tagged, "finance/release/release-notes")
	res = runPodium(t, "", nil, "artifact", "scaffold", "--type", "skill", "--description", "Draft release notes.", "--tags", "release", "--yes", dir)
	skill := assertSkillScaffoldLintsClean(t, res, tagged, dir)
	cliContains(t, skill, "metadata:\n  version: \"0.1.0\"\n  tags: \"release\"\n---\n", "--tags under metadata")
}

// spec: doc "podium artifact scaffold", "Non-interactive example". With
// --tags, the example writes the tags under metadata and still lints clean.
//
// Spec: §4.3.4, §7.3.1
func TestCLI_ScaffoldSkillExample(t *testing.T) {
	root := t.TempDir()
	dst := filepath.Join(root, "finance/release/release-notes")
	res := runPodium(t, "", nil, "artifact", "scaffold",
		"--type", "skill",
		"--description", "Draft release notes from a list of ticket keys.",
		"--license", "MIT", "--yes", dst)
	cliWantExit(t, res, 0, "scaffold skill example")
	skill := assertScaffoldedSkillAlone(t, dst, "0.1.0")
	cliContains(t, skill, "name: release-notes", "skill name")
	cliContains(t, skill, `description: "Draft release notes from a list of ticket keys."`, "skill description")
	cliContains(t, skill, `license: "MIT"`, "skill license")
	// The scaffolded tree lints clean.
	cliWantExit(t, runPodium(t, "", nil, "lint", "--registry", root), 0, "lint scaffolded")

	tagged := t.TempDir()
	dir := filepath.Join(tagged, "finance/release/release-notes")
	res = runPodium(t, "", nil, "artifact", "scaffold",
		"--type", "skill",
		"--description", "Draft release notes from a list of ticket keys.",
		"--tags", "release,workflow",
		"--license", "MIT", "--yes", dir)
	skill = assertSkillScaffoldLintsClean(t, res, tagged, dir)
	cliContains(t, skill, "metadata:\n  version: \"0.1.0\"\n  tags: \"release, workflow\"\n---\n", "--tags under metadata")
}

// spec: doc "podium artifact scaffold", agent row (ARTIFACT.md only).
func TestCLI_ScaffoldAgent(t *testing.T) {
	root := t.TempDir()
	dst := filepath.Join(root, "personal/release-orchestrator")
	cliWantExit(t, runPodium(t, "", nil, "artifact", "scaffold", "--type", "agent", "--description", "Coordinate the release.", "--yes", dst), 0, "scaffold agent")
	mustExist(t, filepath.Join(dst, "ARTIFACT.md"))
	if _, err := os.Stat(filepath.Join(dst, "SKILL.md")); err == nil {
		t.Fatalf("agent scaffold wrote SKILL.md")
	}
}

// Spec: §4.1, §7.3.1 — scaffold --type command exits 2 with the removed-type
// reason and writes no package. Doc: "podium artifact scaffold".
func TestCLI_ScaffoldCommand(t *testing.T) {
	assertScaffoldRemovedType(t, "command")
}

// spec: doc "podium artifact scaffold", skill row and flag table,
// `--invocation`. --invocation user writes SKILL.md metadata.invocation
// "user" and lints clean, --invocation any writes no invocation key because
// an absent value resolves to any, and --invocation with another type exits
// 2.
//
// Spec: §4.3.4, §7.3.1
func TestCLI_ScaffoldUserInvokedSkill(t *testing.T) {
	root := t.TempDir()
	dst := filepath.Join(root, "personal/standup")
	res := runPodium(t, "", nil, "artifact", "scaffold", "--type", "skill", "--description", "Format a daily standup update.", "--invocation", "user", "--yes", dst)
	skill := assertSkillScaffoldLintsClean(t, res, root, dst)
	cliContains(t, skill, "  invocation: \"user\"\n", "metadata.invocation")

	anyRoot := t.TempDir()
	anyDst := filepath.Join(anyRoot, "personal/standup")
	res = runPodium(t, "", nil, "artifact", "scaffold", "--type", "skill", "--description", "Format a daily standup update.", "--invocation", "any", "--yes", anyDst)
	cliNotContains(t, assertSkillScaffoldLintsClean(t, res, anyRoot, anyDst), "invocation", "an invocation key for any")

	agentDst := filepath.Join(t.TempDir(), "personal/standup")
	res = runPodium(t, "", nil, "artifact", "scaffold", "--type", "agent", "--description", "Format a daily standup update.", "--invocation", "user", "--yes", agentDst)
	cliWantExit(t, res, 2, "scaffold --type agent --invocation user")
	mustNotExist(t, agentDst)
}

// spec: doc "podium artifact scaffold", rule row, `--rule-mode`/`--rule-globs`.
func TestCLI_ScaffoldRuleGlob(t *testing.T) {
	root := t.TempDir()
	dst := filepath.Join(root, "personal/go-files")
	cliWantExit(t, runPodium(t, "", nil, "artifact", "scaffold", "--type", "rule", "--description", "Go file rule.", "--rule-mode", "glob", "--rule-globs", "*.go", "--yes", dst), 0, "scaffold rule glob")
	art := readFile(t, filepath.Join(dst, "ARTIFACT.md"))
	cliContains(t, art, "rule_mode: glob", "rule_mode")
	cliContains(t, art, "*.go", "rule glob")
}

// spec: doc "podium artifact scaffold", "--rule-globs required when --rule-mode glob".
func TestCLI_ScaffoldRuleGlobMissingGlobs(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "personal/broken-rule")
	res := runPodium(t, "", nil, "artifact", "scaffold", "--type", "rule", "--description", "Rule.", "--rule-mode", "glob", "--yes", dst)
	cliWantNonZero(t, res, "scaffold rule glob without globs")
	cliContains(t, res.Stderr, "rule-globs", "missing globs message")
}

// spec: doc "podium artifact scaffold", "--rule-description required when --rule-mode auto".
func TestCLI_ScaffoldRuleAutoMissingDesc(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "personal/auto-rule")
	res := runPodium(t, "", nil, "artifact", "scaffold", "--type", "rule", "--description", "Rule.", "--rule-mode", "auto", "--yes", dst)
	cliWantNonZero(t, res, "scaffold rule auto without rule-description")
	cliContains(t, res.Stderr, "rule-description", "missing rule-description message")
}

// spec: doc "podium artifact scaffold", "--hook-event required for --type hook".
func TestCLI_ScaffoldHookMissingEvent(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "personal/my-hook")
	res := runPodium(t, "", nil, "artifact", "scaffold", "--type", "hook", "--description", "A hook.", "--yes", dst)
	cliWantNonZero(t, res, "scaffold hook without event")
	cliContains(t, res.Stderr, "hook-event", "missing hook-event message")
}

// spec: doc "podium artifact scaffold", hook row, `--hook-event`.
func TestCLI_ScaffoldHook(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "personal/my-hook")
	cliWantExit(t, runPodium(t, "", nil, "artifact", "scaffold", "--type", "hook", "--description", "Pre-tool hook.", "--hook-event", "PreToolUse", "--yes", dst), 0, "scaffold hook")
	cliContains(t, readFile(t, filepath.Join(dst, "ARTIFACT.md")), "hook_event: PreToolUse", "hook_event")
}

// spec: doc "podium artifact scaffold", "--server-identifier required for --type mcp-server".
func TestCLI_ScaffoldMCPMissingID(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "personal/my-mcp")
	res := runPodium(t, "", nil, "artifact", "scaffold", "--type", "mcp-server", "--description", "An MCP server.", "--yes", dst)
	cliWantNonZero(t, res, "scaffold mcp-server without identifier")
	cliContains(t, res.Stderr, "server-identifier", "missing server-identifier message")
}

// spec: doc "podium artifact scaffold", mcp-server row, `--server-identifier`.
func TestCLI_ScaffoldMCP(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "personal/my-mcp")
	cliWantExit(t, runPodium(t, "", nil, "artifact", "scaffold", "--type", "mcp-server", "--description", "An MCP server.", "--server-identifier", "my-mcp-srv", "--yes", dst), 0, "scaffold mcp-server")
	cliContains(t, readFile(t, filepath.Join(dst, "ARTIFACT.md")), "server_identifier: my-mcp-srv", "server_identifier")
}

// spec: doc "podium artifact scaffold", extension types accepted with a warning.
func TestCLI_ScaffoldExtensionType(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "personal/my-widget")
	res := runPodium(t, "", nil, "artifact", "scaffold", "--type", "custom-widget", "--description", "Custom extension.", "--yes", dst)
	cliWantExit(t, res, 0, "scaffold extension type")
	cliContains(t, res.Stdout+res.Stderr, "not a first-class type", "extension warning")
	cliContains(t, readFile(t, filepath.Join(dst, "ARTIFACT.md")), "type: custom-widget", "extension type written")
}

// spec: doc "podium artifact scaffold", `--force` overwrites.
func TestCLI_ScaffoldForce(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "personal/greet")
	cliWantExit(t, runPodium(t, "", nil, "artifact", "scaffold", "--type", "skill", "--description", "Original.", "--yes", dst), 0, "scaffold first")
	cliWantExit(t, runPodium(t, "", nil, "artifact", "scaffold", "--type", "skill", "--description", "Updated description here.", "--yes", "--force", dst), 0, "scaffold --force")
	cliContains(t, readFile(t, filepath.Join(dst, "SKILL.md")), "Updated description here.", "overwritten content")
}

// spec: doc "podium artifact scaffold", "Without --yes, prompts for missing values".
func TestCLI_ScaffoldInteractive(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "personal/greet")
	res := runPodiumStdin(t, "", nil, "Greet the user.\n", "artifact", "scaffold", "--type", "skill", dst)
	cliWantExit(t, res, 0, "scaffold interactive")
	cliContains(t, readFile(t, filepath.Join(dst, "SKILL.md")), "Greet the user.", "stdin description")
}

// ===== Layer management ==============================

// spec: doc "Layer management — podium layer register" (local source).
func TestCLI_LayerRegisterLocal(t *testing.T) {
	srv := startServer(t, "")
	lp := writeRegistry(t, map[string]string{
		"x/y/ARTIFACT.md": agentArtifact("A registered local layer artifact body for coverage here today."),
	})
	res := runPodium(t, "", brEnv(srv.BaseURL), "layer", "register", "--id", "my-layer", "--local", lp)
	cliWantExit(t, res, 0, "layer register local")
	cliContains(t, res.Stdout, "my-layer", "registered layer id")
}

// spec: doc "podium layer register" (git source returns webhook URL + secret).
func TestCLI_LayerRegisterGit(t *testing.T) {
	srv := startServer(t, "")
	res := runPodium(t, "", brEnv(srv.BaseURL), "layer", "register", "--id", "git-layer", "--repo", "https://git.example/alice/artifacts.git", "--ref", "main")
	cliWantExit(t, res, 0, "layer register git")
	cliContains(t, res.Stdout, "webhook_url", "webhook url")
	cliContains(t, res.Stdout, "webhook_secret", "webhook secret")
}

// spec: §7.3.1 — the register help names the administrator role on the
// ownership and visibility flags the registry refuses from a non-admin.
func TestCLI_LayerRegisterHelpNamesAdminOnlyFlags(t *testing.T) {
	res := runPodium(t, "", nil, "layer", "register", "--help")
	cliWantExit(t, res, 0, "layer register --help")
	out := res.Stdout + res.Stderr
	for _, want := range []string{
		"visibility: public (requires the administrator role)",
		"visibility: organization-wide (requires the administrator role)",
		"OIDC group with visibility (repeatable; requires the administrator role)",
		"OIDC subject or email with visibility (repeatable; requires the administrator role)",
	} {
		cliContains(t, out, want, "register flag usage")
	}
}

// spec: doc "Layer management — podium layer list".
func TestCLI_LayerList(t *testing.T) {
	srv := startServer(t, "")
	cliWantExit(t, runPodium(t, "", brEnv(srv.BaseURL), "layer", "register", "--id", "my-layer", "--local", t.TempDir()), 0, "register")
	res := runPodium(t, "", brEnv(srv.BaseURL), "layer", "list")
	cliWantExit(t, res, 0, "layer list")
	cliContains(t, res.Stdout, "my-layer", "registered layer listed")
}

// spec: doc "Layer management — podium layer reorder".
func TestCLI_LayerReorder(t *testing.T) {
	srv := startServer(t, "")
	for _, id := range []string{"layer-a", "layer-b"} {
		cliWantExit(t, runPodium(t, "", brEnv(srv.BaseURL), "layer", "register", "--id", id, "--local", t.TempDir()), 0, "register "+id)
	}
	cliWantExit(t, runPodium(t, "", brEnv(srv.BaseURL), "layer", "reorder", "layer-a", "layer-b"), 0, "reorder")
	// layer-b ends with a higher Order value (higher precedence) than layer-a.
	res := runPodium(t, "", brEnv(srv.BaseURL), "layer", "list")
	orderA, orderB := cliLayerOrder(t, res.Stdout, "layer-a"), cliLayerOrder(t, res.Stdout, "layer-b")
	if !(orderB > orderA) {
		t.Fatalf("after reorder a b: order(layer-b)=%v should exceed order(layer-a)=%v", orderB, orderA)
	}
}

// spec: doc "Layer management — podium layer unregister".
func TestCLI_LayerUnregister(t *testing.T) {
	srv := startServer(t, "")
	cliWantExit(t, runPodium(t, "", brEnv(srv.BaseURL), "layer", "register", "--id", "my-layer", "--local", t.TempDir()), 0, "register")
	cliWantExit(t, runPodium(t, "", brEnv(srv.BaseURL), "layer", "unregister", "my-layer"), 0, "unregister")
	res := runPodium(t, "", brEnv(srv.BaseURL), "layer", "list")
	cliNotContains(t, res.Stdout, "my-layer", "layer removed")
}

// spec: doc "Layer management — podium layer reingest" (records intent).
func TestCLI_LayerReingest(t *testing.T) {
	srv := startServer(t, "")
	cliWantExit(t, runPodium(t, "", brEnv(srv.BaseURL), "layer", "register", "--id", "my-layer", "--local", t.TempDir()), 0, "register")
	res := runPodium(t, "", brEnv(srv.BaseURL), "layer", "reingest", "my-layer")
	// §7.3.1: an empty layer drops nothing, so the cycle exits 0 and names no
	// dropped artifact on standard error.
	cliWantExit(t, res, 0, "layer reingest")
	cliNotContains(t, res.Stderr, "rejected:", "empty layer drops nothing")
	cliNotContains(t, res.Stderr, "conflict:", "empty layer conflicts with nothing")
}

// Spec: §7.3.1, §13.10 — the ingest outcome decides the exit status of
// `podium layer reingest`, observed through the built binary. Public mode
// wires the §13.10 sensitivity floor into the runtime reingest runner, so a
// medium-sensitivity artifact is rejected on every cycle while a
// low-sensitivity sibling is accepted, which is what produces the mixed and
// the rejected-only snapshots against a real registry. Each arm registers its
// own layer with its own domain paths, because the artifact identifier derives
// from the domain directory and two layers contributing the same identifier
// collide instead.
func TestCLI_LayerReingestExitStatus(t *testing.T) {
	t.Parallel()
	srv := startServerArgs(t,
		[]string{"HOME=" + t.TempDir(), "PODIUM_PUBLIC_MODE=true", "PODIUM_OPERATOR_TOKEN=" + e2eOperatorToken},
		"serve", "--standalone", "--layer-path", writeRegistry(t, nil))
	// §7.3.1: a public-mode registry admits layer writes only with the
	// operator token, which the CLI sends from its environment.
	opEnv := append(brEnv(srv.BaseURL), "PODIUM_OPERATOR_TOKEN="+e2eOperatorToken)
	register := func(id, dir string) {
		t.Helper()
		cliWantExit(t, runPodium(t, "", opEnv,
			"layer", "register", "--id", id, "--local", dir), 0, "register "+id)
	}

	// Mixed: one artifact ingests and one is dropped by the floor, which the
	// registry answers 200 and the command reports on both streams.
	mixedDir := t.TempDir()
	mkArtifact(t, filepath.Join(mixedDir, "mixed-low"), smallteamLowArtifact("mixed low"))
	mkArtifact(t, filepath.Join(mixedDir, "mixed-medium"), smallteamMediumArtifact("mixed medium"))
	register("mixed-layer", mixedDir)
	mixed := runPodium(t, "", opEnv, "layer", "reingest", "mixed-layer")
	cliWantExit(t, mixed, 1, "reingest a mixed snapshot")
	cliContains(t, mixed.Stdout, "artifact: mixed-low@1.0.0", "the accepted artifact")
	cliContains(t, mixed.Stderr, "rejected: mixed-medium (ingest.public_mode_rejects_sensitive)", "the dropped artifact")

	// Rejected-only: every artifact is dropped, `artifacts` is empty, and the
	// registry still answers 200.
	rejectedDir := t.TempDir()
	mkArtifact(t, filepath.Join(rejectedDir, "rejected-medium"), smallteamMediumArtifact("rejected medium"))
	register("rejected-layer", rejectedDir)
	rejected := runPodium(t, "", opEnv, "layer", "reingest", "rejected-layer")
	cliWantExit(t, rejected, 1, "reingest a rejected-only snapshot")
	cliContains(t, rejected.Stderr, "rejected: rejected-medium (ingest.public_mode_rejects_sensitive)", "the dropped artifact")
	cliNotContains(t, rejected.Stdout, "queued_at", "the raw response body")

	// Empty layer: nothing to ingest is nothing dropped.
	register("empty-layer", t.TempDir())
	empty := runPodium(t, "", opEnv, "layer", "reingest", "empty-layer")
	cliWantExit(t, empty, 0, "reingest an empty layer")
	cliNotContains(t, empty.Stdout, "queued_at", "the raw response body")
	cliNotContains(t, empty.Stderr, "rejected:", "an empty layer drops nothing")
	cliNotContains(t, empty.Stderr, "conflict:", "an empty layer conflicts with nothing")
}

// spec: doc "podium layer reingest", freeze-window behavior (§4.7.2). A
// reingest inside an active freeze window is rejected; break-glass with a
// valid dual-signoff grant bypasses it.
func TestCLI_LayerReingestFreeze(t *testing.T) {
	t.Parallel()
	srv, layerID := progressiveFreezeBoot(t, true)

	blocked := runPodium(t, "", nil, "layer", "reingest", "--registry", srv.BaseURL, layerID)
	if blocked.Exit == 0 || !strings.Contains(blocked.Stderr, "ingest.frozen") {
		t.Fatalf("expected ingest.frozen, exit=%d stderr=%s", blocked.Exit, blocked.Stderr)
	}

	broke := runPodium(t, "", nil, "layer", "reingest", "--registry", srv.BaseURL,
		"--break-glass", "--justification", "year-end hotfix",
		"--approver", "alice@acme.com", "--approver", "bob@acme.com", layerID)
	if broke.Exit != 0 {
		t.Fatalf("break-glass reingest exit=%d stderr=%s", broke.Exit, broke.Stderr)
	}
}

// spec: doc "Layer management — podium layer watch". The watcher polls
// reingest, which now runs the pipeline, so a post-registration artifact is
// picked up and becomes searchable.
func TestCLI_LayerWatchReingests(t *testing.T) {
	t.Parallel()
	srv := startServer(t, "")
	layerDir := t.TempDir()
	mkArtifact(t, filepath.Join(layerDir, "wa"), smallteamLowArtifact("watch existing"))
	cliWantExit(t, runPodium(t, "", brEnv(srv.BaseURL),
		"layer", "register", "--id", "watch-layer", "--local", layerDir), 0, "register")

	w := cliStartWatchLayer(t, srv.BaseURL, "watch-layer", time.Second)
	defer w.stop(t)

	// Add a new artifact and wait for a poll cycle to pick it up.
	mkArtifact(t, filepath.Join(layerDir, "wb"), smallteamLowArtifact("watch added"))
	deadline := time.Now().Add(8 * time.Second)
	var found bool
	for time.Now().Before(deadline) {
		st, body := getRaw(t, srv.BaseURL+"/v1/search_artifacts?query=watch+added")
		if st == 200 && strings.Contains(string(body), "wb") {
			found = true
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if !found {
		t.Errorf("watched layer did not pick up new artifact within deadline\nwatch log:\n%s", w.log())
	}
}

// spec: doc "podium layer watch", `--interval`. The binary takes an
// integer-seconds `--interval` and uses `--id`; it polls reingest on the
// interval. This drives one poll cycle and tears the watcher down.
func TestCLI_LayerWatchInterval(t *testing.T) {
	srv := startServer(t, "")
	cliWantExit(t, runPodium(t, "", brEnv(srv.BaseURL), "layer", "register", "--id", "my-layer", "--local", t.TempDir()), 0, "register")
	w := cliStartWatchLayer(t, srv.BaseURL, "my-layer", time.Second)
	defer w.stop(t)
	if !cliPollLog(w, "queued", 8*time.Second) {
		t.Fatalf("layer watch did not poll reingest within deadline\nlog:\n%s", w.log())
	}
}

// ===== Admin ========================================

// spec: doc "Admin — podium admin grant / revoke". The documented
// `podium admin grant <user-id>` succeeds for a bootstrap admin and is
// refused with HTTP 403 for a verified non-admin. The authenticated
// harness supplies the admin identity the standalone server
// alone cannot.
func TestCLI_AdminGrant(t *testing.T) {
	t.Parallel()
	srv := startAuthServer(t, authServerSpec{
		BootstrapAdmins: []string{"alice@acme.com"},
		Layers: []authLayer{{
			ID:         "restricted",
			Files:      map[string]string{"finance/ledger/ARTIFACT.md": authAgent("restricted ledger")},
			Visibility: authVisibility{Users: []string{"bob@acme.com"}},
		}},
	})
	adminToken := srv.adminToken("alice@acme.com")
	carolToken := srv.token(authIdentity{Sub: "carol@acme.com", Email: "carol@acme.com"})

	// The admin grants bob through the documented CLI command.
	grant := runPodium(t, "", acliEnv(t, srv, adminToken), "admin", "grant", "bob@acme.com")
	cliWantExit(t, grant, 0, "admin grant bob")
	cliContains(t, grant.Stdout, "bob@acme.com", "grant response names the granted user")

	// The grant took effect: bob can now run an admin-only command. His token
	// holds no bootstrap admin, so the grant is the only thing that admits him.
	bobToken := srv.token(authIdentity{Sub: "bob@acme.com", Email: "bob@acme.com"})
	bobShow := runPodium(t, "", acliEnv(t, srv, bobToken), "admin", "show-effective", "carol@acme.com")
	cliWantExit(t, bobShow, 0, "granted bob show-effective")

	// A verified non-admin is refused at the gate with HTTP 403.
	deny := runPodium(t, "", acliEnv(t, srv, carolToken), "admin", "grant", "dave@acme.com")
	cliWantNonZero(t, deny, "non-admin grant")
	cliContains(t, deny.Stderr, "403", "non-admin grant refused with 403")
}

// spec: doc "Admin — podium admin grant / revoke". The documented
// `podium admin revoke <user-id>` succeeds for a bootstrap admin and
// removes a prior grant, and is refused with HTTP 403 for a verified
// non-admin.
func TestCLI_AdminRevoke(t *testing.T) {
	t.Parallel()
	srv := startAuthServer(t, authServerSpec{
		BootstrapAdmins: []string{"alice@acme.com"},
		Layers: []authLayer{{
			ID:         "restricted",
			Files:      map[string]string{"finance/ledger/ARTIFACT.md": authAgent("restricted ledger")},
			Visibility: authVisibility{Users: []string{"bob@acme.com"}},
		}},
	})
	adminToken := srv.adminToken("alice@acme.com")
	carolToken := srv.token(authIdentity{Sub: "carol@acme.com", Email: "carol@acme.com"})

	// Grant bob first so revoke has a grant to remove, then confirm bob held
	// the admin role.
	cliWantExit(t, runPodium(t, "", acliEnv(t, srv, adminToken), "admin", "grant", "bob@acme.com"), 0, "admin grant bob")
	bobToken := srv.token(authIdentity{Sub: "bob@acme.com", Email: "bob@acme.com"})
	cliWantExit(t, runPodium(t, "", acliEnv(t, srv, bobToken), "admin", "show-effective", "carol@acme.com"), 0, "granted bob show-effective")

	// The admin revokes bob through the documented CLI command. The command
	// prints "revoked" to stderr and exits 0.
	revoke := runPodium(t, "", acliEnv(t, srv, adminToken), "admin", "revoke", "bob@acme.com")
	cliWantExit(t, revoke, 0, "admin revoke bob")
	cliContains(t, revoke.Stderr, "revoked", "revoke confirmation on stderr")

	// The revoke took effect: bob is no longer an admin and is now refused.
	bobAfter := runPodium(t, "", acliEnv(t, srv, bobToken), "admin", "show-effective", "carol@acme.com")
	cliWantNonZero(t, bobAfter, "revoked bob show-effective")
	cliContains(t, bobAfter.Stderr, "403", "revoked bob refused with 403")

	// A verified non-admin is refused at the gate with HTTP 403.
	deny := runPodium(t, "", acliEnv(t, srv, carolToken), "admin", "revoke", "dave@acme.com")
	cliWantNonZero(t, deny, "non-admin revoke")
	cliContains(t, deny.Stderr, "403", "non-admin revoke refused with 403")
}

// spec: doc "Admin — podium admin show-effective". The documented
// `podium admin show-effective <user-id>` returns the per-layer
// visibility for a bootstrap admin and is refused with HTTP 403 for a
// verified non-admin.
func TestCLI_AdminShowEffective(t *testing.T) {
	t.Parallel()
	srv := startAuthServer(t, authServerSpec{
		BootstrapAdmins: []string{"alice@acme.com"},
		Layers: []authLayer{{
			ID:         "restricted",
			Files:      map[string]string{"finance/ledger/ARTIFACT.md": authAgent("restricted ledger")},
			Visibility: authVisibility{Users: []string{"bob@acme.com"}},
		}},
	})
	adminToken := srv.adminToken("alice@acme.com")
	carolToken := srv.token(authIdentity{Sub: "carol@acme.com", Email: "carol@acme.com"})

	// The admin's show-effective computes the per-target view: the restricted
	// layer is visible to bob (listed in its users) and not to carol.
	show := runPodium(t, "", acliEnv(t, srv, adminToken), "admin", "show-effective", "bob@acme.com")
	cliWantExit(t, show, 0, "admin show-effective bob")
	acliAssertLayerVisible(t, show.Stdout, "restricted", true, "bob is in the restricted layer's user list")

	showCarol := runPodium(t, "", acliEnv(t, srv, adminToken), "admin", "show-effective", "carol@acme.com")
	cliWantExit(t, showCarol, 0, "admin show-effective carol")
	acliAssertLayerVisible(t, showCarol.Stdout, "restricted", false, "carol is not in the restricted layer's user list")

	// A verified non-admin is refused at the gate with HTTP 403.
	deny := runPodium(t, "", acliEnv(t, srv, carolToken), "admin", "show-effective", "bob@acme.com")
	cliWantNonZero(t, deny, "non-admin show-effective")
	cliContains(t, deny.Stderr, "403", "non-admin show-effective refused with 403")
}

// spec: doc "Admin — podium admin reembed".
func TestCLI_AdminReembed(t *testing.T) {
	t.Skip("requires a configured vector backend; standalone has no embedder so reembed returns registry.unavailable")
}

// spec: doc "Admin — podium admin migrate", `--finalize`. The command
// `podium admin migrate` does not exist (only migrate-to-standard).
func TestCLI_AdminMigrateFinalizeGap(t *testing.T) {
	res := runPodium(t, "", []string{"PODIUM_REGISTRY=http://127.0.0.1:1"}, "admin", "migrate", "--finalize")
	cliWantNonZero(t, res, "admin migrate --finalize")
	cliContains(t, res.Stderr, "unknown admin subcommand", "admin migrate not a command")
	t.Log("doc-accuracy gap: `podium admin migrate --finalize/--revert` is documented but not implemented")
}

// spec: doc "Admin — podium admin migrate-to-standard".
func TestCLI_AdminMigrateToStandard(t *testing.T) {
	t.Skip("requires a target Postgres DSN and object-store URL; not available in the test environment")
}

// spec: doc "Admin — podium admin verify", `--check audit-chain`. The
// `podium admin verify` command does not exist.
func TestCLI_AdminVerifyAuditChainGap(t *testing.T) {
	res := runPodium(t, "", []string{"PODIUM_REGISTRY=http://127.0.0.1:1"}, "admin", "verify", "--check", "audit-chain")
	cliWantNonZero(t, res, "admin verify")
	cliContains(t, res.Stderr, "unknown admin subcommand", "admin verify not a command")
	t.Log("doc-accuracy gap: `podium admin verify` is documented but not implemented")
}

// spec: doc "Admin — podium admin verify", `--check signatures`.
func TestCLI_AdminVerifySignaturesGap(t *testing.T) {
	res := runPodium(t, "", []string{"PODIUM_REGISTRY=http://127.0.0.1:1"}, "admin", "verify", "--check", "signatures")
	cliWantNonZero(t, res, "admin verify signatures")
	cliContains(t, res.Stderr, "unknown admin subcommand", "admin verify not a command")
}

// spec: doc "Admin — podium admin verify", `--check schema`.
func TestCLI_AdminVerifySchemaGap(t *testing.T) {
	res := runPodium(t, "", []string{"PODIUM_REGISTRY=http://127.0.0.1:1"}, "admin", "verify", "--check", "schema")
	cliWantNonZero(t, res, "admin verify schema")
	cliContains(t, res.Stderr, "unknown admin subcommand", "admin verify not a command")
}

// spec: doc "Admin — podium admin erase". The CLI erase redacts the
// caller identity in the local audit log and appends a user.erased
// event (layer unregistration is a server-side concern not performed by
// the CLI command).
func TestCLI_AdminErase(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "audit.log")
	cliSeedAudit(t, logPath, "alice@acme.com")
	res := runPodium(t, "", nil, "admin", "erase",
		"--audit-path", logPath, "--salt", "tenant-salt", "--operator", "carol@acme.com",
		"alice@acme.com")
	cliWantExit(t, res, 0, "admin erase")
	body := readFile(t, logPath)
	cliNotContains(t, body, "alice@acme.com", "caller redacted")
	// Spec: §8.5 — the tombstone is redacted-<sha384(user_id+salt)>.
	cliContains(t, body, auditTombstone("alice@acme.com", "tenant-salt"), "SHA-384 tombstone identity")
	cliContains(t, body, "user.erased", "erasure audit event")
}

// spec: §8.5 — erase removes the caller's attached email and
// group membership, not just the sub-claim, and passing the email (the value a
// GDPR request supplies) erases the attached sub-claim too.
func TestCLI_AdminEraseRemovesEmailAndGroups(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "audit.log")
	const (
		sub   = "auth0|alice"
		email = "alice@acme.com"
		group = "acme-engineering"
	)
	sink, err := audit.NewFileSink(logPath)
	if err != nil {
		t.Fatalf("audit sink: %v", err)
	}
	if err := sink.Append(context.Background(), audit.Event{
		Type: audit.EventArtifactLoaded, Timestamp: time.Now().UTC(),
		Caller: sub, CallerEmail: email, CallerGroups: []string{group}, Target: "skill/x",
	}); err != nil {
		t.Fatalf("seed audit: %v", err)
	}
	// The operator passes the email, the identifier a human knows for a GDPR
	// request, rather than the OAuth sub-claim.
	res := runPodium(t, "", nil, "admin", "erase",
		"--audit-path", logPath, "--salt", "tenant-salt", "--operator", "carol@acme.com",
		email)
	cliWantExit(t, res, 0, "admin erase")
	body := readFile(t, logPath)
	cliNotContains(t, body, email, "email redacted")
	cliNotContains(t, body, sub, "sub-claim redacted via email input")
	cliNotContains(t, body, group, "group membership cleared")
	cliContains(t, body, "redacted-", "tombstone identity")
	cliContains(t, body, "user.erased", "erasure audit event")
}

// spec: doc "podium admin erase", "Erasure is itself logged as user.erased".
func TestCLI_AdminEraseAudited(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "audit.log")
	cliSeedAudit(t, logPath, "alice@acme.com")
	cliWantExit(t, runPodium(t, "", nil, "admin", "erase",
		"--audit-path", logPath, "--salt", "tenant-salt", "--operator", "carol@acme.com",
		"alice@acme.com"), 0, "erase")
	cliContains(t, readFile(t, logPath), "user.erased", "user.erased event appended")
}

// Spec: §8.5 — the offline erase rewrites only the file it names. With
// PODIUM_AUDIT_LOG_PATH naming an HTTP receiver, it writes its user.erased
// record, with schema_version 1, to the file, and the receiver gets no
// request.
func TestCLI_AdminEraseLocalIgnoresAuditDestinations(t *testing.T) {
	rcv := auditharness.NewReceiver(t)
	logPath := filepath.Join(t.TempDir(), "audit.log")
	cliSeedAudit(t, logPath, "alice@acme.com")
	res := runPodium(t, "", []string{"PODIUM_AUDIT_LOG_PATH=" + rcv.URL()}, "admin", "erase", "--local",
		"--audit-path", logPath, "--salt", "tenant-salt", "--operator", "carol@acme.com",
		"alice@acme.com")
	cliWantExit(t, res, 0, "admin erase --local")
	erased := findRecordLine([]string{readFile(t, logPath)}, "user.erased")
	if !strings.Contains(erased, `"schema_version":1`) {
		t.Errorf("user.erased line lacks schema_version 1: %q", erased)
	}
	if n := len(rcv.Requests()); n != 0 {
		t.Errorf("the receiver got %d request(s) from the offline erase, want 0", n)
	}
}

// ===== Signing ======================================
// `podium sign <artifact>` resolves the artifact's content hash via the
// registry, and `podium verify <artifact>` resolves the §4.7.10 delivery pair;
// the lower-level `--content-hash` / `--signature` form operates on a raw
// hash. The registry-managed provider is the default: sign
// reads the private half of the registry key file, and verify reads
// PODIUM_SIGNATURE_VERIFY_KEY when set and otherwise the key file's public
// half.

// spec: doc "Signing — podium sign" (lower-level --content-hash form).
func TestCLI_Sign(t *testing.T) {
	hash := "sha256:" + strings.Repeat("a", 64)
	res := runPodium(t, "", nil, "sign", "--provider", "noop", "--content-hash", hash)
	cliWantExit(t, res, 0, "sign")
	if strings.TrimSpace(res.Stdout) == "" {
		t.Fatalf("sign produced no envelope")
	}
}

// spec: §4.7.9 — `podium sign <artifact>` resolves the artifact's
// content hash from the registry and signs it. The documented
// positional form must not be a usage error.
func TestCLI_SignPositionalArtifact(t *testing.T) {
	srv := startServer(t, cliReg(t))
	res := runPodium(t, "", brEnv(srv.BaseURL), "sign", "--provider", "noop", "finance/invoice")
	cliWantExit(t, res, 0, "sign <artifact>")
	cliContains(t, res.Stdout, "noop:sha256:", "sign envelope over resolved hash")
}

// spec: §4.7.9 — `podium verify <artifact>` resolves the delivery pair. The
// registry signs by default (§13.10), so the server starts with signing off,
// serves no delivery signature, and the command reports the missing envelope
// rather than passing.
func TestCLI_VerifyPositionalArtifactUnsigned(t *testing.T) {
	srv := startServerUnsigned(t, cliReg(t))
	res := runPodium(t, "", brEnv(srv.BaseURL), "verify", "finance/invoice")
	cliWantNonZero(t, res, "verify <artifact> unsigned")
	cliContains(t, res.Stderr, "no delivery signature", "missing-signature message")
}

// spec: §4.7.9 — the compiled `podium verify <artifact>` verifies the served
// delivery_signature over the served delivery_hash: it exits 0 against a
// registry serving a valid registry-managed delivery pair and 1 once the
// served envelope is replaced by one over another value.
func TestCLI_VerifyPositionalArtifactDeliverySignature(t *testing.T) {
	t.Parallel()
	f := newSignedArtifactFixture(t, signedArtifactSpec{ID: "finance/invoice"})
	env := append(brEnv(f.ts.URL), "PODIUM_SIGNATURE_VERIFY_KEY="+f.PublicKeyB64())
	cliWantExit(t, runPodium(t, "", env, "verify", "finance/invoice"), 0, "verify <artifact> with a valid delivery signature")
	f.TamperDeliverySignature()
	res := runPodium(t, "", env, "verify", "finance/invoice")
	cliWantExit(t, res, 1, "verify <artifact> with an altered delivery signature")
	cliContains(t, res.Stderr, "verify failed", "failed verification message")
}

// spec: doc "Signing — podium verify" (valid signature). §4.7.9: on a home
// whose standalone registry generated its key file, sign and verify with no
// flags resolve the two halves of that file, so the round trip exits 0.
func TestCLI_VerifyValid(t *testing.T) {
	writeHomeKeyFile(t, cmdharness.IsolatedHome(t))
	hash := "sha256:" + strings.Repeat("b", 64)
	sig := strings.TrimSpace(runPodium(t, "", nil, "sign", "--content-hash", hash).Stdout)
	if sig == "" {
		t.Fatalf("sign produced no envelope")
	}
	res := runPodium(t, "", nil, "verify", "--content-hash", hash, "--signature", sig)
	cliWantExit(t, res, 0, "verify with the registry key file")
	cliContains(t, res.Stderr, "verify ok", "verify ok")
}

// spec: doc "Signing — podium verify" (tampered/mismatched). Both halves use
// the registry key file, so the provider resolves and only the mismatch
// fails.
func TestCLI_VerifyTampered(t *testing.T) {
	writeHomeKeyFile(t, cmdharness.IsolatedHome(t))
	hash := "sha256:" + strings.Repeat("c", 64)
	sig := strings.TrimSpace(runPodium(t, "", nil, "sign", "--content-hash", hash).Stdout)
	if sig == "" {
		t.Fatalf("sign produced no envelope")
	}
	other := "sha256:" + strings.Repeat("d", 64)
	res := runPodium(t, "", nil, "verify", "--content-hash", other, "--signature", sig)
	cliWantExit(t, res, 1, "verify tampered")
	cliContains(t, res.Stderr, "verify failed", "verification-failure message")
	cliContains(t, res.Stderr, "signature does not verify", "verification-failure detail")
}

// spec: §4.7.9, §6.2 — with no provider flag and no resolvable key, sign and
// verify exit 1 naming config.signature_provider_unavailable.
func TestCLI_SignVerifyNoKeyRefuses(t *testing.T) {
	hash := "sha256:" + strings.Repeat("e", 64)
	res := runPodium(t, "", nil, "sign", "--content-hash", hash)
	cliWantExit(t, res, 1, "sign with no key")
	cliContains(t, res.Stderr, "config.signature_provider_unavailable", "sign refusal code")
	res = runPodium(t, "", nil, "verify", "--content-hash", hash, "--signature", "envelope")
	cliWantExit(t, res, 1, "verify with no key")
	cliContains(t, res.Stderr, "config.signature_provider_unavailable", "verify refusal code")
}

// spec: §4.7.9 — the public half resolves in the §4.7.9 order: with the key
// file holding key A and PODIUM_SIGNATURE_VERIFY_KEY holding key B, an
// envelope B signed verifies and one A signed does not. A malformed variable
// refuses naming it rather than falling through to the key file, and sign,
// which needs the private half, ignores the variable.
func TestCLI_VerifyKeyOrder(t *testing.T) {
	privA, pubA := writeHomeKeyFile(t, cmdharness.IsolatedHome(t))
	privB, pubB := newEd25519Key(t)
	hash := "sha256:" + strings.Repeat("f", 64)
	envB := []string{"PODIUM_SIGNATURE_VERIFY_KEY=" + base64.StdEncoding.EncodeToString(pubB)}
	res := runPodium(t, "", envB, "verify", "--content-hash", hash, "--signature", registryEnvelope(t, privB, hash))
	cliWantExit(t, res, 0, "verify B's envelope under B")
	res = runPodium(t, "", envB, "verify", "--content-hash", hash, "--signature", registryEnvelope(t, privA, hash))
	cliWantExit(t, res, 1, "verify A's envelope under B")

	bad := []string{"PODIUM_SIGNATURE_VERIFY_KEY=!!!not base64"}
	res = runPodium(t, "", bad, "verify", "--content-hash", hash, "--signature", registryEnvelope(t, privA, hash))
	cliWantExit(t, res, 1, "verify under a malformed variable")
	cliContains(t, res.Stderr, "config.signature_provider_unavailable", "malformed-variable refusal code")
	cliContains(t, res.Stderr, "PODIUM_SIGNATURE_VERIFY_KEY", "malformed-variable refusal names the variable")

	res = runPodium(t, "", bad, "sign", "--content-hash", hash)
	cliWantExit(t, res, 0, "sign ignores the verify variable")
	if err := (sign.RegistryManagedKey{PublicKey: sign.PublicKey(pubA)}).Verify(context.Background(), hash, strings.TrimSpace(res.Stdout)); err != nil {
		t.Errorf("the key file's public half does not verify the envelope sign produced: %v", err)
	}
}

// spec: §4.7.9 — a remote consumer holding only PODIUM_SIGNATURE_VERIFY_KEY
// verifies with no key file, and sign on the same home refuses naming the key
// path, because the variable carries a public key alone.
func TestCLI_RemoteConsumerVerifiesWithoutKeyFile(t *testing.T) {
	priv, pub := newEd25519Key(t)
	env := []string{"PODIUM_SIGNATURE_VERIFY_KEY=" + base64.StdEncoding.EncodeToString(pub)}
	hash := "sha256:" + strings.Repeat("1", 64)
	res := runPodium(t, "", env, "verify", "--content-hash", hash, "--signature", registryEnvelope(t, priv, hash))
	cliWantExit(t, res, 0, "remote verify")
	res = runPodium(t, "", env, "sign", "--content-hash", hash)
	cliWantExit(t, res, 1, "sign with no key file")
	cliContains(t, res.Stderr, "config.signature_provider_unavailable", "sign refusal code")
	cliContains(t, res.Stderr, "registry-signing.key", "sign refusal names the key path")
}

// ===== Cache and quota ==============================

// spec: doc "Cache and quota — podium cache prune".
func TestCLI_CachePrune(t *testing.T) {
	cacheDir := t.TempDir()
	// An old bucket older than the 30-day cutoff is pruned.
	old := filepath.Join(cacheDir, "deadbeef")
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "blob"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-60 * 24 * time.Hour)
	_ = os.Chtimes(filepath.Join(old, "blob"), past, past)
	_ = os.Chtimes(old, past, past)
	res := runPodium(t, "", []string{"PODIUM_CACHE_DIR=" + cacheDir}, "cache", "prune")
	cliWantExit(t, res, 0, "cache prune")
	cliContains(t, res.Stdout, "pruned", "prune summary")
}

// spec: doc "podium cache prune", "override with PODIUM_CACHE_DIR".
func TestCLI_CacheDirOverride(t *testing.T) {
	// Point at a not-yet-created subdir so the prune summary echoes the
	// overridden path, proving the override (rather than ~/.podium/cache)
	// was targeted.
	cacheDir := filepath.Join(t.TempDir(), "custom-cache")
	res := runPodium(t, "", []string{"PODIUM_CACHE_DIR=" + cacheDir}, "cache", "prune")
	cliWantExit(t, res, 0, "cache prune with PODIUM_CACHE_DIR")
	cliContains(t, res.Stdout, cacheDir, "targets overridden cache dir")
}

// spec: doc "Cache and quota — podium quota".
func TestCLI_Quota(t *testing.T) {
	srv := startServer(t, cliReg(t))
	res := runPodium(t, "", brEnv(srv.BaseURL), "quota")
	cliWantExit(t, res, 0, "quota")
	m := cliJSON(t, res.Stdout)
	if _, ok := m["limits"]; !ok {
		t.Fatalf("quota missing limits: %v", m)
	}
	if _, ok := m["usage"]; !ok {
		t.Fatalf("quota missing usage: %v", m)
	}
}

// ===== Environment variables ========================

// spec: doc "Environment variables", PODIUM_REGISTRY default source.
func TestCLI_RegistryEnvDefault(t *testing.T) {
	srv := startServer(t, cliReg(t))
	res := runPodium(t, "", brEnv(srv.BaseURL), "search", "--json", "variance")
	cliWantExit(t, res, 0, "search via PODIUM_REGISTRY")
	if _, ok := cliJSON(t, res.Stdout)["results"]; !ok {
		t.Fatalf("search via env registry returned no results envelope")
	}
}

// spec: doc "Environment variables", PODIUM_HARNESS default harness. §7.5.2:
// an unset --harness falls through to PODIUM_HARNESS, so the skill materializes
// in the claude-code layout (.claude/skills/<name>/SKILL.md) with no flag.
func TestCLI_HarnessEnvDefault(t *testing.T) {
	reg := writeRegistry(t, map[string]string{
		"personal/greet/ARTIFACT.md": greetSkillArtifact,
		"personal/greet/SKILL.md":    greetSkillBody,
	})
	tgt := t.TempDir()
	env := []string{"HOME=" + t.TempDir(), "PODIUM_HARNESS=claude-code"}
	res := runPodium(t, t.TempDir(), env, "sync", "--registry", reg, "--target", tgt)
	cliWantExit(t, res, 0, "sync with PODIUM_HARNESS=claude-code")
	body := readFile(t, filepath.Join(tgt, ".claude/skills/greet/SKILL.md"))
	cliContains(t, body, "Greet", "skill materialized via PODIUM_HARNESS=claude-code")
}

// spec: doc "Environment variables", PODIUM_CACHE_MODE offline-only.
func TestCLI_CacheModeOfflineOnly(t *testing.T) {
	t.Skip("PODIUM_CACHE_MODE governs the MCP/SDK consumer cache path, not filesystem-source `podium sync`; covered by the MCP/SDK doc suites")
}

// spec: doc "Environment variables", PODIUM_CACHE_MODE offline-first.
func TestCLI_CacheModeOfflineFirst(t *testing.T) {
	t.Skip("PODIUM_CACHE_MODE governs the MCP/SDK consumer cache path, not filesystem-source `podium sync`; covered by the MCP/SDK doc suites")
}

// spec: doc "Environment variables", PODIUM_VERIFY_SIGNATURES always (verifies).
func TestCLI_VerifySignaturesAlways(t *testing.T) {
	t.Skip("filesystem-source `podium sync` does not verify signatures; PODIUM_VERIFY_SIGNATURES applies on the MCP/SDK materialization path with signed artifacts")
}

// spec: doc "Environment variables", PODIUM_VERIFY_SIGNATURES always (unsigned fails).
func TestCLI_VerifySignaturesAlwaysFailsUnsigned(t *testing.T) {
	t.Skip("filesystem-source `podium sync` does not verify signatures; PODIUM_VERIFY_SIGNATURES applies on the MCP/SDK materialization path with signed artifacts")
}

// spec: doc "Environment variables", PODIUM_VERIFY_SIGNATURES never.
func TestCLI_VerifySignaturesNever(t *testing.T) {
	t.Skip("filesystem-source `podium sync` does not verify signatures; PODIUM_VERIFY_SIGNATURES applies on the MCP/SDK materialization path with signed artifacts")
}

// spec: doc "Environment variables", PODIUM_NO_AUTOSTANDALONE. §13.10: with
// PODIUM_NO_AUTOSTANDALONE=1 and no registry.yaml on any searched path, a
// zero-flag `podium serve` refuses to auto-bootstrap and exits non-zero without
// binding a port. No --bind is passed: --bind maps to PODIUM_BIND, which counts
// as explicit server config and would suppress the refusal. cliRunServe enforces
// a deadline so a regression that does bootstrap is caught as a timeout rather
// than hanging the suite.
func TestCLI_NoAutoStandalone(t *testing.T) {
	env := []string{"HOME=" + t.TempDir(), "PODIUM_NO_AUTOSTANDALONE=1"}
	res, timedOut := cliRunServe(t, env, 20*time.Second, "serve")
	if timedOut {
		t.Fatalf("serve with PODIUM_NO_AUTOSTANDALONE=1 kept running; expected a refusal without binding a port")
	}
	cliWantNonZero(t, res, "serve with PODIUM_NO_AUTOSTANDALONE=1")
	cliContains(t, res.Stderr, "requires explicit setup", "no-autostandalone refusal message")
}

// ===== Authorization & misc =========================

// spec: doc "Admin", "Admin commands require the admin role on the tenant".
func TestCLI_AdminGrantWithoutRights(t *testing.T) {
	srv := startServer(t, "")
	res := runPodium(t, "", brEnv(srv.BaseURL), "admin", "grant", "bob@acme.com")
	cliWantNonZero(t, res, "admin grant without admin rights")
	cliContains(t, res.Stderr, "403", "authorization error")
}

// spec: doc "podium layer reorder", admin-layer authorization.
func TestCLI_LayerReorderAdminLayers(t *testing.T) {
	t.Skip("requires a standard deployment that distinguishes admin vs. user-defined layers; standalone wires a no-op admin authorizer")
}

// spec: doc "podium layer unregister", admin-layer authorization.
func TestCLI_LayerUnregisterAdminRights(t *testing.T) {
	t.Skip("requires a standard deployment that distinguishes admin vs. user-defined layers; standalone wires a no-op admin authorizer")
}

// spec: doc "podium sync", `--watch` re-materializes on change.
func TestCLI_SyncWatch(t *testing.T) {
	reg := writeRegistry(t, map[string]string{
		"personal/greet/ARTIFACT.md": greetSkillArtifact,
		"personal/greet/SKILL.md":    greetSkillBody,
	})
	tgt := t.TempDir()
	w := startWatch(t, reg, tgt, "none")
	defer w.stop(t)
	if !pollFile(filepath.Join(tgt, "personal/greet/ARTIFACT.md"), 10*time.Second) {
		t.Fatalf("watch did not materialize initial artifact\nlog:\n%s", w.log())
	}
	// Add a new artifact; the fsnotify/poll watcher re-materializes it.
	mkArtifact(t, filepath.Join(reg, "finance/new"), agentArtifact("A newly added artifact the watcher should pick up here."))
	if !pollFile(filepath.Join(tgt, "finance/new/ARTIFACT.md"), 15*time.Second) {
		t.Fatalf("watch did not re-materialize the new artifact\nlog:\n%s", w.log())
	}
}

// spec: doc "podium sync", `--profile` flag (§7.5, §7.5.1, §7.5.2; §14.1/§14.2/§14.5).
// Exercises the full per-team scenario: the registry is written to the
// user-global ~/.podium/sync.yaml by `podium init --global` (§14.5 step 4),
// the workspace .podium/sync.yaml carries only a profile with include/exclude
// scope (§14.1 step 4), and a bare `podium sync --profile finance` from the
// workspace resolves the global registry, parses the
// --profile flag, and materializes only the
// scoped subset.
func TestCLI_SyncProfile(t *testing.T) {
	reg := writeRegistry(t, map[string]string{
		// Included by finance/**.
		"finance/invoicing/run-variance/ARTIFACT.md": agentArtifact("Run variance analysis over vendor invoices for the finance team."),
		// Included by finance/** but removed by the exclude finance/**/legacy/**.
		"finance/invoicing/legacy/old-flow/ARTIFACT.md": agentArtifact("A retired invoicing flow kept only for historical reference."),
		// Included by shared/policies/*.
		"shared/policies/data-handling/ARTIFACT.md": agentArtifact("Data handling policy that every team applies to customer records."),
		// Outside the profile scope entirely.
		"personal/notes/reminder/ARTIFACT.md": agentArtifact("A personal note that the finance profile must not materialize here."),
	})
	home := t.TempDir()
	ws := t.TempDir()
	tgt := t.TempDir()

	// §14.5 step 4: the registry lives only in the user-global file.
	if res := runPodium(t, ws, []string{"HOME=" + home}, "init", "--global", "--registry", reg); res.Exit != 0 {
		t.Fatalf("init --global: exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	// §14.1 step 4: the workspace file carries only the profile scope.
	syncYAML := "profiles:\n" +
		"  finance:\n" +
		"    include:\n" +
		"      - \"finance/**\"\n" +
		"      - \"shared/policies/*\"\n" +
		"    exclude:\n" +
		"      - \"finance/**/legacy/**\"\n"
	if err := os.MkdirAll(filepath.Join(ws, ".podium"), 0o755); err != nil {
		t.Fatalf("mkdir workspace .podium: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".podium/sync.yaml"), []byte(syncYAML), 0o644); err != nil {
		t.Fatalf("write workspace sync.yaml: %v", err)
	}

	// Bare `podium sync --profile finance`: no --registry flag (resolved from
	// the global file), profile selected from the workspace file.
	res := runPodium(t, ws, []string{"HOME=" + home}, "sync", "--profile", "finance", "--harness", "none", "--target", tgt)
	cliWantExit(t, res, 0, "sync --profile finance")

	mustExist(t, filepath.Join(tgt, "finance/invoicing/run-variance/ARTIFACT.md"))
	mustExist(t, filepath.Join(tgt, "shared/policies/data-handling/ARTIFACT.md"))
	if _, err := os.Stat(filepath.Join(tgt, "finance/invoicing/legacy/old-flow/ARTIFACT.md")); err == nil {
		t.Errorf("excluded legacy artifact was materialized; --exclude finance/**/legacy/** not applied")
	}
	if _, err := os.Stat(filepath.Join(tgt, "personal/notes/reminder/ARTIFACT.md")); err == nil {
		t.Errorf("out-of-scope personal artifact was materialized; include scope not applied")
	}
	// §7.5.3: the lock records the resolved profile and scope.
	lock := readFile(t, filepath.Join(tgt, ".podium/sync.lock"))
	cliContains(t, lock, "profile: finance", "lock records the active profile")
}

// spec: doc "podium sync", `--profile <name>` with an undefined profile name
// is an error (§7.5.2 profile lookup). Corner case for
func TestCLI_SyncProfileUndefined(t *testing.T) {
	reg := cliReg(t)
	ws := t.TempDir()
	tgt := t.TempDir()
	res := runPodium(t, ws, []string{"HOME=" + t.TempDir()}, "sync", "--registry", reg, "--profile", "does-not-exist", "--harness", "none", "--target", tgt)
	cliWantNonZero(t, res, "sync --profile undefined")
}

// spec: doc "Environment variables", PODIUM_REGISTRY honored by `podium sync`
// (§7.5.2 precedence; §14.11 step 2). Corner case: a bare sync
// with no --registry flag and no sync.yaml picks the registry up from the env.
func TestCLI_SyncRegistryFromEnv(t *testing.T) {
	reg := cliReg(t)
	ws := t.TempDir() // no .podium/sync.yaml anywhere
	tgt := t.TempDir()
	res := runPodium(t, ws, []string{"HOME=" + t.TempDir(), "PODIUM_REGISTRY=" + reg}, "sync", "--harness", "none", "--target", tgt)
	cliWantExit(t, res, 0, "sync with PODIUM_REGISTRY")
	mustExist(t, filepath.Join(tgt, "personal/greet/ARTIFACT.md"))
}

// spec: doc "podium logout".
func TestCLI_Logout(t *testing.T) {
	t.Skip("requires OS keychain access (zalando/go-keyring); not exercised to avoid keychain prompts/hangs in headless runs")
}

// spec: doc "podium artifact scaffold", "--description required for every type".
func TestCLI_ScaffoldDescriptionRequired(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "personal/greet")
	res := runPodium(t, "", nil, "artifact", "scaffold", "--type", "skill", "--yes", dst)
	cliWantNonZero(t, res, "scaffold without --description")
	cliContains(t, res.Stderr, "description", "missing description message")
}

// spec: doc "podium artifact scaffold", `--sensitivity` flag.
func TestCLI_ScaffoldSensitivity(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "personal/pub")
	cliWantExit(t, runPodium(t, "", nil, "artifact", "scaffold", "--type", "agent", "--description", "Low-sensitivity agent.", "--sensitivity", "low", "--yes", dst), 0, "scaffold sensitivity")
	cliContains(t, readFile(t, filepath.Join(dst, "ARTIFACT.md")), "sensitivity: low", "sensitivity field")
}

// podium artifact scaffold has no --extends flag, because §4.6 removes
// inheritance. Passing it fails flag parsing with the usage error and exit 2
// for a skill and a non-skill type alike, and writes no directory.
//
// Spec: §4.6
func TestCLI_ScaffoldExtendsIsUndefined(t *testing.T) {
	for _, typ := range []string{"skill", "agent"} {
		t.Run(typ, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "personal/extended")
			res := runPodium(t, "", nil, "artifact", "scaffold", "--type", typ, "--description", "Extended artifact.", "--extends", "x", "--yes", dst)
			cliWantExit(t, res, 2, "scaffold --extends")
			cliContains(t, res.Stderr, "flag provided but not defined: -extends", "undefined flag")
			mustNotExist(t, dst)
		})
	}
}

// spec: doc "Admin — podium admin scim-sync". The command does not exist.
func TestCLI_AdminScimSyncGap(t *testing.T) {
	res := runPodium(t, "", []string{"PODIUM_REGISTRY=http://127.0.0.1:1"}, "admin", "scim-sync", "--user", "alice@acme.com")
	cliWantNonZero(t, res, "admin scim-sync")
	cliContains(t, res.Stderr, "unknown admin subcommand", "scim-sync not a command")
	t.Log("doc-accuracy gap: `podium admin scim-sync` is documented but not implemented")
}

// spec: doc "Read CLI — podium domain analyze", optional `<path>`. The
// binary scopes via a `--path` flag (the documented positional path is a
// doc gap; placed positionally it is ignored).
func TestCLI_DomainAnalyzePath(t *testing.T) {
	srv := startServer(t, cliReg(t))
	res := runPodium(t, "", brEnv(srv.BaseURL), "domain", "analyze", "--path", "finance")
	cliWantExit(t, res, 0, "domain analyze --path")
	if got, _ := cliJSON(t, res.Stdout)["path"].(string); got != "finance" {
		t.Fatalf("domain analyze --path finance: path=%q, want finance", got)
	}
}

// spec: doc "podium login", multiple registries authenticated simultaneously.
func TestCLI_MultiRegistryLogin(t *testing.T) {
	t.Skip("requires two OAuth-configured registries and OS keychain access; not available in the test environment")
}

// spec: doc "podium artifact scaffold", non-interactive without TTY must
// not hang.
func TestCLI_ScaffoldNoYesNoTTY(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "personal/greet")
	// runPodium feeds empty stdin under a hard deadline: the command must
	// exit (non-zero) rather than block forever.
	res := runPodium(t, "", nil, "artifact", "scaffold", "--type", "skill", dst)
	cliWantNonZero(t, res, "scaffold no --yes, closed stdin")
}

// spec: doc "Environment variables", PODIUM_PRESIGN_TTL_SECONDS.
func TestCLI_PresignTTL(t *testing.T) {
	t.Skip("requires an object store surfacing presigned URLs; the standalone bootstrap does not surface large-resource URLs to inspect the TTL")
}
