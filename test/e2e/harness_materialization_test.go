package e2e

// End-to-end tests for docs/consuming/configure-your-harness.md
// (D-configure-harness). The page documents per-harness setup via
// `podium sync` (filesystem materialization) and the `podium-mcp` server
// (runtime discovery). Tests drive the real CLI and the podium-mcp stdio
// bridge against filesystem-source registries.
//
// The §6.7.1 capability-matrix lint and the §4.3.5 target_harnesses opt-out are
// implemented (pkg/lint/harness_capability.go), so the lint-warning and
// lint-error cases run here rather than being skipped. The exact per-harness
// on-disk layout these tests check is pinned byte-for-byte by the golden suite
// in test/materialization, which materializes a canonical artifact set through
// every adapter; this file asserts the documented behaviors over the real CLI
// and MCP bridge.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/internal/testharness/cmdharness"
	"github.com/lennylabs/podium/pkg/version"
)

// ---- fixtures + helpers -----------------------------------------------------

func chRule(mode, extra string) string {
	s := "---\ntype: rule\nversion: 1.0.0\nrule_mode: " + mode + "\n"
	if extra != "" {
		s += extra + "\n"
	}
	return s + "---\n\nRule body for " + mode + ".\n"
}

// chMCPEnv starts a standalone server over the filesystem registry and returns
// the env a podium-mcp subprocess needs to talk to it. The MCP server speaks
// HTTP and rejects a filesystem-source PODIUM_REGISTRY (config.filesystem_registry_unsupported,
// §6.1 / §7.5.2), so the bridge is pointed at the server's URL. `extra` carries
// bridge-side settings (PODIUM_HARNESS, PODIUM_OVERLAY_PATH, PODIUM_MATERIALIZE_ROOT, …).
func chMCPEnv(t *testing.T, reg string, extra ...string) []string {
	srv := startServer(t, reg)
	return append(mcpServerEnv(t, srv.BaseURL), extra...)
}

// chInitParams is the documented JSON-RPC initialize params.
var chInitParams = map[string]any{
	"protocolVersion": "2024-11-05",
	"capabilities":    map[string]any{},
	"clientInfo":      map[string]any{"name": "test", "version": "1"},
}

// chAssertInitOK spawns podium-mcp with env, sends initialize, and asserts a
// valid JSON-RPC 2.0 response with the documented protocol version and a
// capabilities object carrying `tools`.
func chAssertInitOK(t *testing.T, env []string) {
	t.Helper()
	res := mcpExec(t, env, rpcReq{ID: 1, Method: "initialize", Params: chInitParams})
	result := rpcResult(t, res.Stdout, 1)
	if result["protocolVersion"] != "2024-11-05" {
		t.Errorf("protocolVersion=%v, want 2024-11-05 (stderr=%s)", result["protocolVersion"], res.Stderr)
	}
	caps, ok := result["capabilities"].(map[string]any)
	if !ok {
		t.Fatalf("missing capabilities object: %v", result)
	}
	if _, ok := caps["tools"]; !ok {
		t.Errorf("capabilities missing tools key: %v", caps)
	}
}

// chWriteSyncYAML writes <ws>/.podium/sync.yaml with the given defaults body.
func chWriteSyncYAML(t *testing.T, ws, defaultsBody string) {
	t.Helper()
	dir := filepath.Join(ws, ".podium")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir .podium: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sync.yaml"), []byte(defaultsBody), 0o644); err != nil {
		t.Fatalf("write sync.yaml: %v", err)
	}
}

// chSync runs one-shot sync and fails on a non-zero exit.
func chSync(t *testing.T, reg, target, harness string) cliResult {
	t.Helper()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", harness)
	if res.Exit != 0 {
		t.Fatalf("sync(%s) exit=%d stderr=%s", harness, res.Exit, res.Stderr)
	}
	return res
}

// ---- Common pieces: init + sync config --------------------------------------

// podium init writes sync.yaml with registry and harness.
func TestHarness_InitWritesSyncYAML(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	reg := writeRegistry(t, map[string]string{"glossary/ARTIFACT.md": agentArtifact("glossary")})
	res := runPodium(t, ws, nil, "init", "--registry", reg, "--harness", "claude-code")
	if res.Exit != 0 {
		t.Fatalf("init exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	yaml := readFile(t, filepath.Join(ws, ".podium", "sync.yaml"))
	if !strings.Contains(yaml, "registry: "+reg) {
		t.Errorf("sync.yaml missing registry %q:\n%s", reg, yaml)
	}
	if !strings.Contains(yaml, "harness: claude-code") {
		t.Errorf("sync.yaml missing harness: claude-code:\n%s", yaml)
	}
	if !strings.Contains(res.Stdout, "Wrote") || !strings.Contains(res.Stdout, "sync.yaml") {
		t.Errorf("init stdout missing Wrote ...sync.yaml: %q", res.Stdout)
	}
}

// podium sync reads registry from sync.yaml when --registry omitted.
func TestHarness_SyncReadsRegistryFromConfig(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"glossary/ARTIFACT.md": agentArtifact("glossary")})
	ws := t.TempDir()
	chWriteSyncYAML(t, ws, "defaults:\n  registry: "+reg+"\n")
	res := runPodium(t, ws, []string{"PODIUM_REGISTRY="}, "sync")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	mustExist(t, filepath.Join(ws, "glossary", "ARTIFACT.md"))
}

// podium sync honors the sync.yaml harness field.
// With defaults.harness: claude-code and no --harness flag, sync
// materializes the Claude Code layout.
func TestHarness_SyncHonorsConfigHarness(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"greet/ARTIFACT.md": greetSkillArtifact,
		"greet/SKILL.md":    skillBody("greet"),
	})
	ws := t.TempDir()
	chWriteSyncYAML(t, ws, "defaults:\n  registry: "+reg+"\n  harness: claude-code\n")
	res := runPodium(t, ws, []string{"PODIUM_REGISTRY=", "PODIUM_HARNESS="}, "sync")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	// spec §7.5.2: the configured harness wins, so the Claude Code layout
	// appears and the none-layout ARTIFACT.md does not.
	mustExist(t, filepath.Join(ws, ".claude", "skills", "greet", "SKILL.md"))
	if _, err := os.Stat(filepath.Join(ws, "greet", "ARTIFACT.md")); err == nil {
		t.Errorf("sync.yaml harness ignored; none-layout greet/ARTIFACT.md appeared")
	}
}

// podium sync honors PODIUM_HARNESS.
func TestHarness_SyncHonorsEnvHarness(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"greet/ARTIFACT.md": greetSkillArtifact,
		"greet/SKILL.md":    skillBody("greet"),
	})
	target := t.TempDir()
	res := runPodium(t, "", []string{"PODIUM_HARNESS=claude-code"},
		"sync", "--registry", reg, "--target", target)
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	mustExist(t, filepath.Join(target, ".claude", "skills", "greet", "SKILL.md"))
	if _, err := os.Stat(filepath.Join(target, "greet", "ARTIFACT.md")); err == nil {
		t.Errorf("PODIUM_HARNESS ignored; none-layout greet/ARTIFACT.md appeared")
	}
}

// sync with no registry and no sync.yaml exits 2.
func TestHarness_SyncNoRegistryFails(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	res := runPodium(t, ws, []string{"PODIUM_REGISTRY="}, "sync")
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s)", res.Exit, res.Stderr)
	}
	// spec: §6.10 — an unconfigured registry surfaces the config.no_registry
	// error code and points the user at `podium init` / --registry.
	if !strings.Contains(res.Stderr, "config.no_registry") {
		t.Errorf("stderr missing 'config.no_registry':\n%s", res.Stderr)
	}
}

// sync one-shot completes without --watch.
func TestHarness_SyncOneShot(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"glossary/ARTIFACT.md": agentArtifact("glossary")})
	target := t.TempDir()
	res := chSync(t, reg, target, "none")
	mustExist(t, filepath.Join(target, "glossary", "ARTIFACT.md"))
	if strings.TrimSpace(res.Stdout) == "" {
		t.Errorf("expected a materialization summary on stdout")
	}
}

// sync --watch exits cleanly on SIGINT.
func TestHarness_WatchSIGINT(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"glossary/ARTIFACT.md": agentArtifact("glossary")})
	target := t.TempDir()
	w := startWatch(t, reg, target, "none")
	if !pollFile(filepath.Join(target, "glossary", "ARTIFACT.md"), 10*time.Second) {
		t.Fatalf("initial sync did not materialize\nlog:\n%s", w.log())
	}
	if code := w.stop(t); code != 0 {
		t.Errorf("watch exit=%d on SIGINT, want 0\nlog:\n%s", code, w.log())
	}
}

// sync --watch picks up a new artifact.
func TestHarness_WatchPicksUpNewArtifact(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"seed/ARTIFACT.md": agentArtifact("seed")})
	target := t.TempDir()
	w := startWatch(t, reg, target, "none")
	if !pollFile(filepath.Join(target, "seed", "ARTIFACT.md"), 10*time.Second) {
		t.Fatalf("initial sync did not materialize\nlog:\n%s", w.log())
	}
	mkArtifact(t, filepath.Join(reg, "my-rule"), "---\ntype: rule\nversion: 1.0.0\n---\n\nRules body.\n")
	if !pollFile(filepath.Join(target, "my-rule", "ARTIFACT.md"), 10*time.Second) {
		t.Errorf("watcher did not materialize the new artifact\nlog:\n%s", w.log())
	}
	w.stop(t)
}

// podium-mcp exits 2 when PODIUM_REGISTRY is unset.
func TestHarness_MCPRequiresRegistry(t *testing.T) {
	t.Parallel()
	res := mcpExec(t, []string{"PODIUM_REGISTRY="}, rpcReq{ID: 1, Method: "initialize", Params: chInitParams})
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s)", res.Exit, res.Stderr)
	}
	// spec: §6.10 / §7.5.2 — unset across all scopes surfaces config.no_registry
	// and points the user at `podium init`.
	if !strings.Contains(res.Stderr, "config.no_registry") {
		t.Errorf("stderr missing 'config.no_registry':\n%s", res.Stderr)
	}
}

// podium-mcp accepts PODIUM_HARNESS=claude-code and
// responds to initialize.
func TestHarness_MCPClaudeCodeInitialize(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")})
	chAssertInitOK(t, chMCPEnv(t, reg, "PODIUM_HARNESS=claude-code"))
}

// podium-mcp accepts PODIUM_OVERLAY_PATH.
func TestHarness_MCPOverlayPathAccepted(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")})
	overlay := t.TempDir()
	chAssertInitOK(t, chMCPEnv(t, reg, "PODIUM_HARNESS=claude-code", "PODIUM_OVERLAY_PATH="+overlay))
}

// podium-mcp exposes the four meta-tools.
func TestHarness_MCPFourTools(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")})
	res := mcpExec(t, chMCPEnv(t, reg), rpcReq{ID: 2, Method: "tools/list", Params: map[string]any{}})
	for _, tool := range []string{"load_domain", "search_domains", "search_artifacts", "load_artifact"} {
		if !strings.Contains(res.Stdout, tool) {
			t.Errorf("tools/list missing %q:\n%s", tool, res.Stdout)
		}
	}
}

// ---- Claude Code adapter ----------------------------------------------------

// claude-code skill writes .claude/skills/<name>/SKILL.md.
func TestHarness_ClaudeCodeSkill(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"greetings/hello/ARTIFACT.md": greetSkillArtifact,
		"greetings/hello/SKILL.md":    "---\nname: hello-world\ndescription: Say hello.\n---\n\nBody.\n",
	})
	target := t.TempDir()
	chSync(t, reg, target, "claude-code")
	got := readFile(t, filepath.Join(target, ".claude", "skills", "hello", "SKILL.md"))
	if !strings.Contains(got, "Say hello.") {
		t.Errorf("skill SKILL.md missing description:\n%s", got)
	}
}

// claude-code agent writes .claude/agents/<name>.md.
func TestHarness_ClaudeCodeAgent(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"assistants/qa-agent/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: QA.\n---\n\nQA agent body\n",
	})
	target := t.TempDir()
	chSync(t, reg, target, "claude-code")
	got := readFile(t, filepath.Join(target, ".claude", "agents", "qa-agent.md"))
	if !strings.Contains(got, "QA agent body") {
		t.Errorf("agent file missing body:\n%s", got)
	}
}

// claude-code rule writes .claude/rules/<name>.md.
func TestHarness_ClaudeCodeRule(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"rules/code-style/ARTIFACT.md": chRule("always", "")})
	target := t.TempDir()
	chSync(t, reg, target, "claude-code")
	got := readFile(t, filepath.Join(target, ".claude", "rules", "code-style.md"))
	if !strings.Contains(got, "Rule body") {
		t.Errorf("rule file missing content:\n%s", got)
	}
}

// Spec: §5.2, §6.7 — claude-code writes a user-invoked skill, the
// replacement for a command (§4.1), at .claude/skills/<name>/SKILL.md with
// its $ARGUMENTS body unchanged. The adapter adds the user-only control
// `disable-model-invocation: true` as an unquoted boolean, so a harness reads
// a boolean rather than a string, and leaves every authored byte in place.
func TestHarness_ClaudeCodeCommandDefaultCase(t *testing.T) {
	t.Parallel()
	authored := userInvokedSkill("deploy", "Deploy the current branch.", "$ARGUMENTS\n")
	reg := writeRegistry(t, map[string]string{"tools/deploy/SKILL.md": authored})
	target := t.TempDir()
	chSync(t, reg, target, "claude-code")
	got := readFile(t, filepath.Join(target, ".claude", "skills", "deploy", "SKILL.md"))
	if want := "---\ndisable-model-invocation: true\n" + strings.TrimPrefix(authored, "---\n"); got != want {
		t.Errorf("SKILL.md = %q, want the authored file with the unquoted control %q", got, want)
	}
	mustNotExist(t, filepath.Join(target, ".claude", "commands"))
}

// claude-code hook merges into .claude/settings.json.
func TestHarness_ClaudeCodeHookDefaultCase(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"hooks/pre-commit/ARTIFACT.md": "---\ntype: hook\nversion: 1.0.0\ndescription: A hook.\nhook_event: stop\nhook_action: echo done\n---\n\nbody\n",
	})
	target := t.TempDir()
	chSync(t, reg, target, "claude-code")
	got := readFile(t, filepath.Join(target, ".claude", "settings.json"))
	if !strings.Contains(got, "Stop") || !strings.Contains(got, "echo done") {
		t.Errorf("settings.json missing the merged hook (Stop / echo done):\n%s", got)
	}
}

// claude-code skill bundled resources co-locate under
// .claude/skills/<name>/.
func TestHarness_ClaudeCodeSkillResources(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"tools/analyzer/ARTIFACT.md":    greetSkillArtifact,
		"tools/analyzer/SKILL.md":       skillBody("analyzer"),
		"tools/analyzer/scripts/run.py": "print('hi')\n",
	})
	target := t.TempDir()
	chSync(t, reg, target, "claude-code")
	mustExist(t, filepath.Join(target, ".claude", "skills", "analyzer", "SKILL.md"))
	mustExist(t, filepath.Join(target, ".claude", "skills", "analyzer", "scripts", "run.py"))
}

// Spec: §5.2, §6.7 — a user-invoked skill's bundled resources co-locate
// with its SKILL.md under .claude/skills/<name>/ on claude-code, as every
// skill's resources do.
func TestHarness_ClaudeCodeNonSkillResources(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"tools/deploy/SKILL.md":          userInvokedSkill("deploy", "Deploy the current branch.", "$ARGUMENTS\n"),
		"tools/deploy/scripts/deploy.sh": "#!/bin/sh\necho deploy\n",
	})
	target := t.TempDir()
	chSync(t, reg, target, "claude-code")
	mustExist(t, filepath.Join(target, ".claude", "skills", "deploy", "SKILL.md"))
	if got := readFile(t, filepath.Join(target, ".claude", "skills", "deploy", "scripts", "deploy.sh")); got != "#!/bin/sh\necho deploy\n" {
		t.Errorf("bundled script = %q, want the authored bytes", got)
	}
}

// claude-code/glob is native: the rule file carries
// Claude Code's `paths:` list, which scopes the rule per file, so targeting
// claude-code for a glob rule lints clean. §6.7.1: claude-code/glob = ✓.
func TestHarness_ClaudeCodeGlobNativeClean(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"rules/ts/ARTIFACT.md": rmRuleArtifact("ts", "glob",
			[]string{`rule_globs: "src/**/*.ts"`, "target_harnesses: [claude-code]"}, "TS rules.\n"),
	})
	res := runPodium(t, "", nil, "lint", "--registry", reg)
	if res.Exit != 0 {
		t.Fatalf("lint exit=%d, want 0\nstdout=%s", res.Exit, res.Stdout)
	}
	if strings.Contains(res.Stdout, "lint.harness_capability") {
		t.Errorf("claude-code/glob is native; expected no capability diagnostic:\n%s", res.Stdout)
	}
}

// claude-code has no description-attach for rules, so
// an auto-mode rule falls back to a load-always .claude/rules/ file: the prose
// body is preserved with no scoping frontmatter (no undocumented description:
// rules key). §6.7.1: claude-code/auto = ⚠.
func TestHarness_ClaudeCodeAutoFallback(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"rules/py-style/ARTIFACT.md": chRule("auto", `rule_description: "Use when working with Python files"`),
	})
	target := t.TempDir()
	chSync(t, reg, target, "claude-code")
	got := readFile(t, filepath.Join(target, ".claude", "rules", "py-style.md"))
	if !strings.Contains(got, "Rule body for auto.") {
		t.Errorf("rule file missing the prose body:\n%s", got)
	}
	if strings.Contains(got, "rule_mode") || strings.Contains(got, "rule_description") || strings.Contains(got, "description:") {
		t.Errorf("auto rule leaked frontmatter into the Claude rule file:\n%s", got)
	}
}

// claude-code always and explicit are fully supported.
func TestHarness_ClaudeCodeAlwaysExplicit(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"rules/always-rule/ARTIFACT.md":   chRule("always", ""),
		"rules/explicit-rule/ARTIFACT.md": chRule("explicit", ""),
	})
	target := t.TempDir()
	chSync(t, reg, target, "claude-code")
	mustExist(t, filepath.Join(target, ".claude", "rules", "always-rule.md"))
	mustExist(t, filepath.Join(target, ".claude", "rules", "explicit-rule.md"))
	if lint := runPodium(t, "", nil, "lint", "--registry", reg); lint.Exit != 0 {
		t.Errorf("lint exit=%d, want 0 (stderr=%s, stdout=%s)", lint.Exit, lint.Stderr, lint.Stdout)
	}
}

// claude-code init+sync two-step. init writes
// harness: claude-code into sync.yaml; the subsequent sync honors it without
// an explicit --harness flag.
func TestHarness_ClaudeCodeInitSync(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"greetings/hello/ARTIFACT.md": greetSkillArtifact,
		"greetings/hello/SKILL.md":    "---\nname: hello\ndescription: Say hi.\n---\n\nBody.\n",
	})
	ws := t.TempDir()
	if r := runPodium(t, ws, nil, "init", "--registry", reg, "--harness", "claude-code"); r.Exit != 0 {
		t.Fatalf("init exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	if r := runPodium(t, ws, []string{"PODIUM_HARNESS="}, "sync"); r.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	yaml := readFile(t, filepath.Join(ws, ".podium", "sync.yaml"))
	if !strings.Contains(yaml, "harness: claude-code") || !strings.Contains(yaml, "registry: "+reg) {
		t.Errorf("sync.yaml missing registry/harness:\n%s", yaml)
	}
	mustExist(t, filepath.Join(ws, ".claude", "skills", "hello", "SKILL.md"))
}

// ---- Claude Desktop ---------------------------------------------------------

// claude-desktop has no project-level surface, so a skill is a §6.7.1 ✗ cell.
// The §6.9 untranslatable guard fails the sync with materialize.untranslatable
// rather than writing nothing silently, matching load_artifact (§2.2).
func TestHarness_ClaudeDesktopExtensionLayout(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"greet/ARTIFACT.md": greetSkillArtifact,
		"greet/SKILL.md":    skillBody("greet"),
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "claude-desktop")
	if res.Exit == 0 {
		t.Fatalf("sync(claude-desktop) exit=0, want non-zero for a skill ✗ cell\nstdout=%s", res.Stdout)
	}
	if !strings.Contains(res.Stderr+res.Stdout, "materialize.untranslatable") {
		t.Errorf("sync(claude-desktop) missing materialize.untranslatable:\nstderr=%s\nstdout=%s", res.Stderr, res.Stdout)
	}
	mustNotExist(t, filepath.Join(target, ".claude-desktop"))
	mustNotExist(t, filepath.Join(target, ".claude", "skills", "greet", "SKILL.md"))
}

// claude-desktop MCP startup.
func TestHarness_MCPClaudeDesktop(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")})
	chAssertInitOK(t, chMCPEnv(t, reg, "PODIUM_HARNESS=claude-desktop"))
}

// ---- Claude Cowork ----------------------------------------------------------

// claude-cowork MCP startup is not refused.
func TestHarness_MCPClaudeCowork(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")})
	chAssertInitOK(t, chMCPEnv(t, reg, "PODIUM_HARNESS=claude-cowork"))
}

// claude-cowork's Adapt returns nothing for every type, so the skill cell is a
// §6.7.1 ✗ cell: the plugin and marketplace layout ships through marketplace
// publishing (§6.7, §7.8) rather than the project-files path. Both
// canonical-Adapt consumers (§2.2) run the one cowork Adapt, so both must fail
// a skill identically. This test drives a skill with an authored ARTIFACT.md
// and a reference skill, the replacement for a context artifact (§4.1),
// through `podium sync` and through the MCP server `load_artifact` against
// the same registry and asserts each fails with materialize.untranslatable
// (§6.9), locking the two consumers at parity through the compiled binaries.
//
// Spec: §6.7, §6.9
func TestHarness_ClaudeCoworkPluginLayoutTypeUntranslatableParity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		files map[string]string
	}{
		{"skill", map[string]string{
			"greet/ARTIFACT.md": greetSkillArtifact,
			"greet/SKILL.md":    skillBody("greet"),
		}},
		{"reference skill", map[string]string{
			"greet/SKILL.md": referenceSkill("greet", "the greeting conventions"),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertCoworkUntranslatableParity(t, writeRegistry(t, tc.files))
		})
	}
}

// assertCoworkUntranslatableParity asserts that podium sync and the MCP
// server load_artifact both fail the skill greet in reg on claude-cowork with
// materialize.untranslatable and write nothing.
func assertCoworkUntranslatableParity(t *testing.T, reg string) {
	t.Helper()
	// Consumer 1: podium sync calls the cowork Adapt directly (§7.5), guarded by
	// the §6.9 untranslatable check.
	target := t.TempDir()
	sync := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "claude-cowork")
	if sync.Exit == 0 {
		t.Fatalf("sync(claude-cowork) exit=0, want non-zero for a skill ✗ cell\nstdout=%s", sync.Stdout)
	}
	if !strings.Contains(sync.Stderr+sync.Stdout, "materialize.untranslatable") {
		t.Errorf("sync(claude-cowork) missing materialize.untranslatable:\nstderr=%s\nstdout=%s", sync.Stderr, sync.Stdout)
	}
	mustNotExist(t, filepath.Join(target, ".claude", "skills", "greet", "SKILL.md"))
	if _, err := os.Stat(filepath.Join(target, "plugins")); !os.IsNotExist(err) {
		t.Errorf("claude-cowork sync emitted a plugins/ tree; stat err=%v", err)
	}

	// Consumer 2: the MCP server load_artifact runs the same cowork Adapt when a
	// materialization root is configured, and the same §6.9 guard fires before
	// adapting (cmd/podium-mcp/main.go), so the tool call returns the identical
	// materialize.untranslatable error envelope.
	mat := t.TempDir()
	env := append(chMCPEnv(t, reg, "PODIUM_HARNESS=claude-cowork"), "PODIUM_MATERIALIZE_ROOT="+mat)
	res := mcpExec(t, env, toolCall(1, "load_artifact", map[string]any{"id": "greet"}))
	result := rpcResult(t, res.Stdout, 1)
	gotCode, _ := result["error"].(string)
	if !strings.Contains(gotCode, "materialize.untranslatable") {
		t.Errorf("load_artifact(claude-cowork) error=%q, want materialize.untranslatable (stderr=%s)", gotCode, res.Stderr)
	}
	if code, _ := result["code"].(string); code != "materialize.untranslatable" {
		t.Errorf("load_artifact(claude-cowork) code=%q, want materialize.untranslatable", code)
	}
	mustNotExist(t, filepath.Join(mat, ".claude", "skills", "greet", "SKILL.md"))
}

// ---- Cursor -----------------------------------------------------------------

// cursor rule writes .cursor/rules/<name>.mdc.
func TestHarness_CursorRule(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"style/naming/ARTIFACT.md": chRule("always", "")})
	target := t.TempDir()
	chSync(t, reg, target, "cursor")
	got := readFile(t, filepath.Join(target, ".cursor", "rules", "naming.mdc"))
	if !strings.HasPrefix(got, "---") {
		t.Errorf(".mdc does not begin with frontmatter:\n%s", got)
	}
	if !strings.Contains(got, "Rule body") {
		t.Errorf(".mdc missing the original rule content:\n%s", got)
	}
}

// cursor skill lands at .cursor/skills/<name>/SKILL.md.
func TestHarness_CursorNonRuleDefaultCase(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"tools/greet/ARTIFACT.md": greetSkillArtifact,
		"tools/greet/SKILL.md":    skillBody("greet"),
	})
	target := t.TempDir()
	chSync(t, reg, target, "cursor")
	mustExist(t, filepath.Join(target, ".cursor", "skills", "greet", "SKILL.md"))
}

// cursor: all four rule_mode values produce .mdc with no lint errors.
func TestHarness_CursorAllRuleModes(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"r/always/ARTIFACT.md":   chRule("always", ""),
		"r/glob/ARTIFACT.md":     chRule("glob", `rule_globs: "src/**/*.ts"`),
		"r/auto/ARTIFACT.md":     chRule("auto", "rule_description: Use for TS"),
		"r/explicit/ARTIFACT.md": chRule("explicit", ""),
	})
	target := t.TempDir()
	chSync(t, reg, target, "cursor")
	if lint := runPodium(t, "", nil, "lint", "--registry", reg); lint.Exit != 0 {
		t.Errorf("lint exit=%d, want 0 (stdout=%s)", lint.Exit, lint.Stdout)
	}
	for _, n := range []string{"always", "glob", "auto", "explicit"} {
		mustExist(t, filepath.Join(target, ".cursor", "rules", n+".mdc"))
	}
}

// cursor init+sync two-step.
func TestHarness_CursorInitSync(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"style/naming/ARTIFACT.md": chRule("always", "")})
	ws := t.TempDir()
	if r := runPodium(t, ws, nil, "init", "--registry", reg, "--harness", "cursor"); r.Exit != 0 {
		t.Fatalf("init exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	if r := runPodium(t, ws, nil, "sync", "--harness", "cursor"); r.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	if yaml := readFile(t, filepath.Join(ws, ".podium", "sync.yaml")); !strings.Contains(yaml, "harness: cursor") {
		t.Errorf("sync.yaml missing harness: cursor:\n%s", yaml)
	}
	mustExist(t, filepath.Join(ws, ".cursor", "rules", "naming.mdc"))
}

// cursor MCP startup.
func TestHarness_MCPCursor(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")})
	chAssertInitOK(t, chMCPEnv(t, reg, "PODIUM_HARNESS=cursor"))
}

// ---- OpenCode ---------------------------------------------------------------

// opencode rule injects into AGENTS.md.
func TestHarness_OpenCodeRule(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"style/naming/ARTIFACT.md": chRule("explicit", "")})
	target := t.TempDir()
	chSync(t, reg, target, "opencode")
	got := readFile(t, filepath.Join(target, "AGENTS.md"))
	if !strings.Contains(got, "Rule body") || !strings.Contains(got, "podium:begin:style/naming") {
		t.Errorf("AGENTS.md missing the injected rule:\n%s", got)
	}
}

// opencode skill lands at .opencode/skills/<name>/SKILL.md.
func TestHarness_OpenCodeNonRuleDefaultCase(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"tools/greet/ARTIFACT.md": greetSkillArtifact,
		"tools/greet/SKILL.md":    skillBody("greet"),
	})
	target := t.TempDir()
	chSync(t, reg, target, "opencode")
	mustExist(t, filepath.Join(target, ".opencode", "skills", "greet", "SKILL.md"))
}

// opencode/auto falls back (the AGENTS.md inject
// loses the auto-attach trigger), so targeting opencode warns. §6.7.1: opencode/auto = ⚠.
func TestHarness_OpenCodeAutoFallbackWarning(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"rules/db/ARTIFACT.md": rmRuleArtifact("db", "auto",
			[]string{`rule_description: "When migrating"`, "target_harnesses: [opencode]"}, "DB checks.\n"),
	})
	rmExpectWarn(t, reg, "opencode")
}

// an auto rule targeting only cursor (native for
// auto) lints clean: opencode is not in target_harnesses, so its ⚠ cell is not
// checked. spec: §4.3.5 target_harnesses scopes the capability lint.
func TestHarness_OpenCodeAutoTargetHarnessesExclude(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"rules/db/ARTIFACT.md": rmRuleArtifact("db", "auto",
			[]string{`rule_description: "When migrating"`, "target_harnesses: [cursor]"}, "DB checks.\n"),
	})
	res := runPodium(t, "", nil, "lint", "--registry", reg)
	if res.Exit != 0 {
		t.Fatalf("lint exit=%d, want 0\nstdout=%s", res.Exit, res.Stdout)
	}
	if strings.Contains(res.Stdout, "lint.harness_capability") {
		t.Errorf("opencode excluded from target_harnesses; expected no capability diagnostic:\n%s", res.Stdout)
	}
}

// opencode init+sync two-step.
func TestHarness_OpenCodeInitSync(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"style/naming/ARTIFACT.md": chRule("always", "")})
	ws := t.TempDir()
	if r := runPodium(t, ws, nil, "init", "--registry", reg, "--harness", "opencode"); r.Exit != 0 {
		t.Fatalf("init exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	if r := runPodium(t, ws, nil, "sync", "--harness", "opencode", "--registry", reg); r.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	if yaml := readFile(t, filepath.Join(ws, ".podium", "sync.yaml")); !strings.Contains(yaml, "harness: opencode") {
		t.Errorf("sync.yaml missing harness: opencode:\n%s", yaml)
	}
	mustExist(t, filepath.Join(ws, "AGENTS.md"))
}

// opencode MCP startup.
func TestHarness_MCPOpenCode(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")})
	chAssertInitOK(t, chMCPEnv(t, reg, "PODIUM_HARNESS=opencode"))
}

// ---- Codex ------------------------------------------------------------------

// codex rule injects into AGENTS.md.
func TestHarness_CodexRule(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"style/naming/ARTIFACT.md": chRule("always", "")})
	target := t.TempDir()
	chSync(t, reg, target, "codex")
	got := readFile(t, filepath.Join(target, "AGENTS.md"))
	if !strings.Contains(got, "Rule body") || !strings.Contains(got, "podium:begin:style/naming") {
		t.Errorf("AGENTS.md missing the injected rule:\n%s", got)
	}
}

// codex/auto falls back (the AGENTS.md inject loses
// the auto-attach trigger), so targeting codex warns. §6.7.1: codex/auto = ⚠.
func TestHarness_CodexAutoFallbackWarning(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"rules/db/ARTIFACT.md": rmRuleArtifact("db", "auto",
			[]string{`rule_description: "When migrating"`, "target_harnesses: [codex]"}, "DB checks.\n"),
	})
	rmExpectWarn(t, reg, "codex")
}

// Codex has a native hook surface (the config.toml
// `hooks` table), so a hook targeting codex lints clean rather than failing
// ingest. §6.7.1: codex hook_event = ✓.
func TestHarness_CodexHookNativeClean(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"audit/log/ARTIFACT.md": "---\ntype: hook\nname: log\nversion: 1.0.0\ndescription: Log stop.\nhook_event: stop\nhook_action: |\n  echo hi\ntarget_harnesses: [codex]\n---\n\nbody\n",
	})
	res := runPodium(t, "", nil, "lint", "--registry", reg)
	if res.Exit != 0 {
		t.Fatalf("lint exit=%d, want 0 (codex supports hooks natively)\nstdout=%s", res.Exit, res.Stdout)
	}
	if strings.Contains(res.Stdout, "lint.harness_capability") {
		t.Errorf("codex natively supports hooks; expected no capability diagnostic:\n%s", res.Stdout)
	}
}

// a codex hook materializes into the config.toml
// `hooks` table (the `[[hooks.<Event>]]` array-of-tables), not a standalone
// .codex/hooks.json (which codex never reads). The block-scalar action's newline
// is escaped so the config.toml stays valid TOML. §6.7: codex hook = config.toml
// (cfg).
func TestHarness_CodexHookMaterializesToConfigToml(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"audit/log/ARTIFACT.md": "---\ntype: hook\nname: log\nversion: 1.0.0\ndescription: Log stop.\nhook_event: stop\nhook_action: |\n  echo hi\n  echo bye\ntarget_harnesses: [codex]\n---\n\nbody\n",
	})
	target := t.TempDir()
	chSync(t, reg, target, "codex")

	// The hook merges into config.toml under [[hooks.Stop]], inside a marker block.
	cfg := readFile(t, filepath.Join(target, ".codex", "config.toml"))
	for _, want := range []string{"podium:begin:audit/log", "[[hooks.Stop]]", "[[hooks.Stop.hooks]]", `type = "command"`, `command = "echo hi\necho bye`} {
		if !strings.Contains(cfg, want) {
			t.Errorf(".codex/config.toml missing %q:\n%s", want, cfg)
		}
	}
	// The embedded newline must be escaped, never a literal newline inside the
	// basic string (that would be invalid TOML).
	if strings.Contains(cfg, "command = \"echo hi\n") {
		t.Errorf(".codex/config.toml has an unescaped newline in the hook command (invalid TOML):\n%s", cfg)
	}
	// The dead standalone hooks.json must not be written.
	mustNotExist(t, filepath.Join(target, ".codex", "hooks.json"))
}

// codex init+sync two-step.
func TestHarness_CodexInitSync(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"glossary/ARTIFACT.md": agentArtifact("glossary")})
	ws := t.TempDir()
	if r := runPodium(t, ws, nil, "init", "--registry", reg, "--harness", "codex"); r.Exit != 0 {
		t.Fatalf("init exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	if r := runPodium(t, ws, nil, "sync", "--harness", "codex", "--registry", reg); r.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	if yaml := readFile(t, filepath.Join(ws, ".podium", "sync.yaml")); !strings.Contains(yaml, "harness: codex") {
		t.Errorf("sync.yaml missing harness: codex:\n%s", yaml)
	}
	mustExist(t, filepath.Join(ws, ".codex", "agents", "glossary.toml"))
}

// ---- Gemini -----------------------------------------------------------------

// a gemini agent lands in .gemini/agents/<name>.md.
func TestHarness_GeminiExtensionLayout(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"glossary/ARTIFACT.md": agentArtifact("glossary")})
	target := t.TempDir()
	chSync(t, reg, target, "gemini")
	mustExist(t, filepath.Join(target, ".gemini", "agents", "glossary.md"))
}

// gemini/always maps natively to GEMINI.md, so an
// always-mode rule targeting gemini lints clean. §6.7.1: gemini/always = ✓.
func TestHarness_GeminiAlwaysNativeClean(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"rules/house/ARTIFACT.md": rmRuleArtifact("house", "always",
			[]string{"target_harnesses: [gemini]"}, "House style.\n"),
	})
	res := runPodium(t, "", nil, "lint", "--registry", reg)
	if res.Exit != 0 {
		t.Fatalf("lint exit=%d, want 0\nstdout=%s", res.Exit, res.Stdout)
	}
	if strings.Contains(res.Stdout, "lint.harness_capability") {
		t.Errorf("gemini/always is native; expected no capability diagnostic:\n%s", res.Stdout)
	}
}

// Spec: §5.2, §6.7 — gemini writes a user-invoked skill as its native command
// file .gemini/commands/<name>.toml, which carries the $ARGUMENTS body, and
// places the bundled resources in .podium/resources/<id>/ because a
// single-file command has no directory of its own. No skill directory is
// written.
func TestHarness_GeminiUserInvokedSkillCommandFile(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"tools/deploy/SKILL.md":          userInvokedSkill("deploy", "Deploy the current branch.", "Deploy to $ARGUMENTS.\n"),
		"tools/deploy/scripts/deploy.sh": "#!/bin/sh\necho deploy\n",
	})
	target := t.TempDir()
	chSync(t, reg, target, "gemini")
	toml := readFile(t, filepath.Join(target, ".gemini", "commands", "deploy.toml"))
	for _, want := range []string{`description = "Deploy the current branch."`, "Deploy to $ARGUMENTS."} {
		if !strings.Contains(toml, want) {
			t.Errorf("deploy.toml missing %q:\n%s", want, toml)
		}
	}
	if got := readFile(t, filepath.Join(target, ".podium", "resources", "tools", "deploy", "scripts", "deploy.sh")); got != "#!/bin/sh\necho deploy\n" {
		t.Errorf("bundled script = %q, want the authored bytes", got)
	}
	mustNotExist(t, filepath.Join(target, ".gemini", "skills", "deploy"))
}

// gemini init+sync two-step.
func TestHarness_GeminiInitSync(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"glossary/ARTIFACT.md": agentArtifact("glossary")})
	ws := t.TempDir()
	if r := runPodium(t, ws, nil, "init", "--registry", reg, "--harness", "gemini"); r.Exit != 0 {
		t.Fatalf("init exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	if r := runPodium(t, ws, nil, "sync", "--harness", "gemini", "--registry", reg); r.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	if yaml := readFile(t, filepath.Join(ws, ".podium", "sync.yaml")); !strings.Contains(yaml, "harness: gemini") {
		t.Errorf("sync.yaml missing harness: gemini:\n%s", yaml)
	}
}

// ---- Pi ---------------------------------------------------------------------

// pi rule injects into AGENTS.md.
func TestHarness_PiRule(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"style/naming/ARTIFACT.md": chRule("explicit", "")})
	target := t.TempDir()
	chSync(t, reg, target, "pi")
	got := readFile(t, filepath.Join(target, "AGENTS.md"))
	if !strings.Contains(got, "Rule body") {
		t.Errorf("AGENTS.md missing the injected rule:\n%s", got)
	}
}

// pi skill lands at .pi/skills/<name>/SKILL.md.
func TestHarness_PiNonRuleDefaultCase(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"tools/greet/ARTIFACT.md": greetSkillArtifact,
		"tools/greet/SKILL.md":    skillBody("greet"),
	})
	target := t.TempDir()
	chSync(t, reg, target, "pi")
	mustExist(t, filepath.Join(target, ".pi", "skills", "greet", "SKILL.md"))
}

// pi/auto falls back (the AGENTS.md inject loses the
// auto-attach trigger), so targeting pi warns. §6.7.1: pi/auto = ⚠.
func TestHarness_PiAutoFallbackWarning(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"rules/db/ARTIFACT.md": rmRuleArtifact("db", "auto",
			[]string{`rule_description: "When migrating"`, "target_harnesses: [pi]"}, "DB checks.\n"),
	})
	rmExpectWarn(t, reg, "pi")
}

// pi init+sync two-step.
func TestHarness_PiInitSync(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"style/naming/ARTIFACT.md": chRule("explicit", "")})
	ws := t.TempDir()
	if r := runPodium(t, ws, nil, "init", "--registry", reg, "--harness", "pi"); r.Exit != 0 {
		t.Fatalf("init exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	if r := runPodium(t, ws, nil, "sync", "--harness", "pi", "--registry", reg); r.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	if yaml := readFile(t, filepath.Join(ws, ".podium", "sync.yaml")); !strings.Contains(yaml, "harness: pi") {
		t.Errorf("sync.yaml missing harness: pi:\n%s", yaml)
	}
	mustExist(t, filepath.Join(ws, "AGENTS.md"))
}

// pi MCP startup.
func TestHarness_MCPPi(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")})
	chAssertInitOK(t, chMCPEnv(t, reg, "PODIUM_HARNESS=pi"))
}

// ---- Hermes -----------------------------------------------------------------

// hermes rule writes .cursor/rules/<name>.mdc.
func TestHarness_HermesRule(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"style/naming/ARTIFACT.md": chRule("always", "")})
	target := t.TempDir()
	chSync(t, reg, target, "hermes")
	got := readFile(t, filepath.Join(target, ".cursor", "rules", "naming.mdc"))
	if !strings.Contains(got, "Rule body") {
		t.Errorf("rule file missing content:\n%s", got)
	}
}

// hermes does not materialize skills at project scope (its skill surface is
// user-scope ~/.hermes/), so a skill is a §6.7.1 ✗ cell. The §6.9 guard fails
// the sync with materialize.untranslatable rather than writing nothing
// silently, matching load_artifact (§2.2).
func TestHarness_HermesNonRuleDefaultCase(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"tools/greet/ARTIFACT.md": greetSkillArtifact,
		"tools/greet/SKILL.md":    skillBody("greet"),
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "hermes")
	if res.Exit == 0 {
		t.Fatalf("sync(hermes) exit=0, want non-zero for a skill ✗ cell\nstdout=%s", res.Stdout)
	}
	if !strings.Contains(res.Stderr+res.Stdout, "materialize.untranslatable") {
		t.Errorf("sync(hermes) missing materialize.untranslatable:\nstderr=%s\nstdout=%s", res.Stderr, res.Stdout)
	}
	mustNotExist(t, filepath.Join(target, ".hermes"))
	mustNotExist(t, filepath.Join(target, ".cursor", "skills", "greet", "SKILL.md"))
}

// hermes: all four rule_mode values materialize.
func TestHarness_HermesAllRuleModes(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"r/always/ARTIFACT.md":   chRule("always", ""),
		"r/glob/ARTIFACT.md":     chRule("glob", `rule_globs: "src/**/*.ts"`),
		"r/auto/ARTIFACT.md":     chRule("auto", "rule_description: Use for TS"),
		"r/explicit/ARTIFACT.md": chRule("explicit", ""),
	})
	target := t.TempDir()
	chSync(t, reg, target, "hermes")
	for _, n := range []string{"always", "glob", "auto", "explicit"} {
		mustExist(t, filepath.Join(target, ".cursor", "rules", n+".mdc"))
	}
}

// hermes init+sync two-step.
func TestHarness_HermesInitSync(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"style/naming/ARTIFACT.md": chRule("always", "")})
	ws := t.TempDir()
	if r := runPodium(t, ws, nil, "init", "--registry", reg, "--harness", "hermes"); r.Exit != 0 {
		t.Fatalf("init exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	if r := runPodium(t, ws, nil, "sync", "--harness", "hermes", "--registry", reg); r.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	if yaml := readFile(t, filepath.Join(ws, ".podium", "sync.yaml")); !strings.Contains(yaml, "harness: hermes") {
		t.Errorf("sync.yaml missing harness: hermes:\n%s", yaml)
	}
	mustExist(t, filepath.Join(ws, ".cursor", "rules", "naming.mdc"))
}

// hermes MCP startup.
func TestHarness_MCPHermes(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")})
	chAssertInitOK(t, chMCPEnv(t, reg, "PODIUM_HARNESS=hermes"))
}

// ---- Generic / none ---------------------------------------------------------

// none writes the canonical <id>/ layout.
func TestHarness_NoneCanonicalLayout(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"glossary/ARTIFACT.md": agentArtifact("glossary"),
		"greet/ARTIFACT.md":    greetSkillArtifact,
		"greet/SKILL.md":       skillBody("greet"),
	})
	target := t.TempDir()
	chSync(t, reg, target, "none")
	mustExist(t, filepath.Join(target, "glossary", "ARTIFACT.md"))
	mustExist(t, filepath.Join(target, "greet", "ARTIFACT.md"))
	mustExist(t, filepath.Join(target, "greet", "SKILL.md"))
	for _, dir := range []string{".claude", ".cursor", ".opencode", ".codex", ".gemini", ".pi", ".hermes"} {
		if _, err := os.Stat(filepath.Join(target, dir)); err == nil {
			t.Errorf("none adapter created a harness-specific dir: %s", dir)
		}
	}
}

// none MCP startup.
func TestHarness_MCPNone(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")})
	chAssertInitOK(t, chMCPEnv(t, reg, "PODIUM_HARNESS=none"))
}

// none init+sync (default adapter when omitted).
func TestHarness_NoneInitSync(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"greet/ARTIFACT.md": greetSkillArtifact,
		"greet/SKILL.md":    skillBody("greet"),
	})
	ws := t.TempDir()
	if r := runPodium(t, ws, nil, "init", "--registry", reg, "--harness", "none"); r.Exit != 0 {
		t.Fatalf("init exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	if r := runPodium(t, ws, nil, "sync", "--registry", reg); r.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	mustExist(t, filepath.Join(ws, "greet", "ARTIFACT.md"))
}

// unknown harness rejected with config.unknown_harness.
func TestHarness_UnknownHarness(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")})
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", t.TempDir(), "--harness", "totally-unknown-harness")
	if res.Exit == 0 {
		t.Errorf("expected non-zero exit for unknown harness")
	}
	if !strings.Contains(res.Stderr, "config.unknown_harness") {
		t.Errorf("stderr missing config.unknown_harness:\n%s", res.Stderr)
	}
}

// sync auto-resolves <CWD>/.podium/overlay/ with no
// --overlay flag and no env var (§6.4 rule 3). The overlay artifact
// sits at the highest precedence and overrides the registry at the same ID.
func TestHarness_SyncAutoResolvesWorkspaceOverlay(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"finance/intro/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: from registry\nsensitivity: low\n---\n\nfrom registry\n",
	})
	ws := t.TempDir()
	overlayArt := "---\ntype: agent\nversion: 1.0.0\ndescription: from overlay\nsensitivity: low\n---\n\nfrom overlay\n"
	if err := os.MkdirAll(filepath.Join(ws, ".podium", "overlay", "finance", "intro"), 0o755); err != nil {
		t.Fatalf("mkdir overlay: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".podium", "overlay", "finance", "intro", "ARTIFACT.md"), []byte(overlayArt), 0o644); err != nil {
		t.Fatalf("write overlay: %v", err)
	}
	target := t.TempDir()
	// No --overlay flag and no PODIUM_OVERLAY_PATH: the CWD fallback applies.
	res := runPodium(t, ws, nil, "sync", "--registry", reg, "--target", target)
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	got := readFile(t, filepath.Join(target, "finance", "intro", "ARTIFACT.md"))
	if !strings.Contains(got, "from overlay") {
		t.Errorf("overlay did not auto-resolve; materialized:\n%s", got)
	}
}

// The workspace overlay is never ingested, so the §4.1 removed-type refusal
// does not apply to it (§6.4). A type: context artifact there is an
// extension type: claude-code writes it to the .claude/podium/<id>/ bucket
// and writes no .podium/context/ path, because no adapter keeps a context
// arm.
//
// Spec: §4.1, §6.4
func TestHarness_SyncOverlayRemovedTypeAsExtension(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"finance/intro/ARTIFACT.md": smallteamLowArtifact("from registry"),
	})
	ws := t.TempDir()
	solofsWriteFile(t, filepath.Join(ws, ".podium", "overlay", "finance", "glossary", "ARTIFACT.md"),
		removedTypeArtifact("context", "overlay glossary"))
	target := t.TempDir()
	res := runPodium(t, ws, nil, "sync", "--registry", reg, "--target", target, "--harness", "claude-code")
	cliWantExit(t, res, 0, "sync over an overlay context artifact")
	cliNotContains(t, res.Stderr, "rejected:", "a refusal of the overlay artifact")
	got := readFile(t, filepath.Join(target, ".claude", "podium", "finance", "glossary", "ARTIFACT.md"))
	if !strings.Contains(got, "overlay glossary body.") {
		t.Errorf("extension bucket missing the overlay body:\n%s", got)
	}
	mustNotExist(t, filepath.Join(target, ".podium", "context"))
}

// sync --dry-run resolves a server source from
// PODIUM_REGISTRY alone and writes nothing (§7.5.2 / §14.15.3).
func TestHarness_SyncDryRunServerFromEnv(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/sync/manifest":
			_, _ = w.Write([]byte(`{"artifacts":[{"id":"greet","type":"agent","version":"1.2.0","layer":"org"}]}`))
		case "/v1/load_artifact":
			_ = json.NewEncoder(w).Encode(testharness.SealDelivery(map[string]any{
				"id": "greet", "type": "agent", "layer": "org", "delivery_record": 3,
				"frontmatter": "---\ntype: agent\nversion: 1.2.0\ndescription: served\nsensitivity: low\n---\n\nbody\n",
			}))
		default:
			http.Error(w, `{"code":"not_found","message":"x"}`, 404)
		}
	}))
	defer srv.Close()

	ws := t.TempDir()
	target := t.TempDir()
	env := []string{"PODIUM_REGISTRY=" + srv.URL, "PODIUM_VERIFY_SIGNATURES=never"}
	res := runPodium(t, ws, env, "sync", "--harness", "claude-code", "--target", target, "--dry-run")
	if res.Exit != 0 {
		t.Fatalf("dry-run server sync from env exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	entries, _ := os.ReadDir(target)
	if len(entries) != 0 {
		t.Errorf("--dry-run wrote %d entries to target, want 0", len(entries))
	}
}

// ---- Standalone -------------------------------------------------------------

// init --standalone writes the localhost registry.
func TestHarness_InitStandalone(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	res := runPodium(t, ws, nil, "init", "--standalone")
	if res.Exit != 0 {
		t.Fatalf("init --standalone exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	if yaml := readFile(t, filepath.Join(ws, ".podium", "sync.yaml")); !strings.Contains(yaml, "registry: http://127.0.0.1:8080") {
		t.Errorf("sync.yaml missing standalone registry:\n%s", yaml)
	}
}

// standalone sync against a server URL from sync.yaml.
// spec: §7.5.2, §14.11 — a URL routes podium sync to the Podium server over
// HTTP. The test stands up a stub registry serving the §7.5 server-source
// endpoints, points sync.yaml at its URL, and asserts the CLI materializes the
// served artifact and forwards the §6.3.2 injected session token as a bearer
// credential.
func TestHarness_StandaloneSyncFromServer(t *testing.T) {
	t.Parallel()
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a := r.Header.Get("Authorization"); a != "" {
			gotAuth = a
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/sync/manifest":
			_, _ = w.Write([]byte(`{"artifacts":[{"id":"greet","type":"agent","version":"1.0.0","layer":"org"}]}`))
		case "/v1/load_artifact":
			_ = json.NewEncoder(w).Encode(testharness.SealDelivery(map[string]any{
				"id": "greet", "type": "agent", "layer": "org", "delivery_record": 3,
				"frontmatter": "---\ntype: agent\nversion: 1.0.0\ndescription: served\nsensitivity: low\n---\n\nhello from server\n",
			}))
		default:
			http.Error(w, `{"code":"not_found","message":"x"}`, 404)
		}
	}))
	defer srv.Close()

	ws := t.TempDir()
	chWriteSyncYAML(t, ws, "defaults:\n  registry: "+srv.URL+"\n")
	target := t.TempDir()
	env := []string{"PODIUM_SESSION_TOKEN=tok-abc123", "PODIUM_VERIFY_SIGNATURES=never"}
	res := runPodium(t, ws, env, "sync", "--harness", "claude-code", "--target", target)
	if res.Exit != 0 {
		t.Fatalf("server-source sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	if gotAuth != "Bearer tok-abc123" {
		t.Errorf("registry did not receive forwarded session token; Authorization=%q", gotAuth)
	}
	// claude-code materializes an agent artifact under .claude/.
	found := false
	_ = filepath.Walk(target, func(p string, info os.FileInfo, _ error) error {
		if info != nil && !info.IsDir() && strings.Contains(readFile(t, p), "hello from server") {
			found = true
		}
		return nil
	})
	if !found {
		t.Errorf("server-source artifact body not materialized under %s", target)
	}
}

// standalone recipe (§6.11): the MCP server resolves
// the registry from the bootstrapped ~/.podium/sync.yaml and PODIUM_REGISTRY can
// be omitted. With defaults.registry set there, initialize succeeds
// rather than failing with config.no_registry.
func TestHarness_StandaloneMCPResolvesRegistryFromSyncYAML(t *testing.T) {
	t.Parallel()
	// The MCP server reads ~/.podium/sync.yaml under the account home
	// (§4.7.11 User home), which the test seam sets to the isolated home.
	home := cmdharness.IsolatedHome(t)
	// The §6.11 standalone bootstrap writes the loopback server URL; initialize
	// is a local handshake and does not contact the registry, so no live server
	// is required to exercise the resolution.
	chWriteSyncYAML(t, home, "defaults:\n  registry: http://127.0.0.1:8080\n")
	// The home holds no registry key file, so the policy is stated as never:
	// the subject is the registry resolution, not verification.
	chAssertInitOK(t, []string{"PODIUM_REGISTRY=", "PODIUM_CACHE_DIR=" + t.TempDir(), "HOME=" + home, "PODIUM_VERIFY_SIGNATURES=never"})
}

// standalone recipe negative: with no PODIUM_REGISTRY
// and no sync.yaml in any scope, the MCP server exits 2 with config.no_registry
// (§6.10) rather than a bare "required" message.
func TestHarness_StandaloneMCPNoRegistryAnywhere(t *testing.T) {
	t.Parallel()
	home := t.TempDir() // empty: no ~/.podium/sync.yaml
	res := mcpExec(t, []string{"PODIUM_REGISTRY=", "PODIUM_CACHE_DIR=" + t.TempDir(), "HOME=" + home},
		rpcReq{ID: 1, Method: "initialize", Params: chInitParams})
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "config.no_registry") {
		t.Errorf("stderr missing 'config.no_registry':\n%s", res.Stderr)
	}
}

// init --standalone conflicts with --registry.
func TestHarness_StandaloneRegistryConflict(t *testing.T) {
	t.Parallel()
	res := runPodium(t, t.TempDir(), nil, "init", "--standalone", "--registry", "https://other.example.com")
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "--standalone conflicts with --registry") {
		t.Errorf("stderr missing conflict message:\n%s", res.Stderr)
	}
}

// init --global and --local are mutually exclusive.
func TestHarness_GlobalLocalExclusive(t *testing.T) {
	t.Parallel()
	res := runPodium(t, t.TempDir(), nil, "init", "--global", "--local", "--registry", "http://127.0.0.1:8080")
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "--global and --local are mutually exclusive") {
		t.Errorf("stderr missing exclusivity message:\n%s", res.Stderr)
	}
}

// init refuses to overwrite sync.yaml without --force.
func TestHarness_InitOverwriteGuard(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	if r := runPodium(t, ws, nil, "init", "--registry", "https://first.example.com"); r.Exit != 0 {
		t.Fatalf("first init exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	first := readFile(t, filepath.Join(ws, ".podium", "sync.yaml"))
	r2 := runPodium(t, ws, nil, "init", "--registry", "https://new.example.com")
	if r2.Exit != 2 || !strings.Contains(r2.Stderr, "already exists") {
		t.Errorf("second init exit=%d stderr=%s, want exit 2 with 'already exists'", r2.Exit, r2.Stderr)
	}
	if readFile(t, filepath.Join(ws, ".podium", "sync.yaml")) != first {
		t.Errorf("sync.yaml changed despite refused overwrite")
	}
	if r3 := runPodium(t, ws, nil, "init", "--registry", "https://new.example.com", "--force"); r3.Exit != 0 {
		t.Fatalf("forced init exit=%d stderr=%s", r3.Exit, r3.Stderr)
	}
	if yaml := readFile(t, filepath.Join(ws, ".podium", "sync.yaml")); !strings.Contains(yaml, "https://new.example.com") {
		t.Errorf("sync.yaml not overwritten with --force:\n%s", yaml)
	}
}

// workspace init adds .gitignore entries.
func TestHarness_InitGitignore(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	if r := runPodium(t, ws, nil, "init", "--registry", "https://example.com"); r.Exit != 0 {
		t.Fatalf("init exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	gi := readFile(t, filepath.Join(ws, ".gitignore"))
	for _, want := range []string{".podium/sync.local.yaml", ".podium/overlay/"} {
		if !strings.Contains(gi, want) {
			t.Errorf(".gitignore missing %q:\n%s", want, gi)
		}
	}
}

// sync --dry-run reports without writing.
func TestHarness_SyncDryRun(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"glossary/ARTIFACT.md": agentArtifact("glossary")})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none", "--dry-run")
	if res.Exit != 0 {
		t.Fatalf("dry-run exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "dry-run") {
		t.Errorf("stdout missing dry-run marker:\n%s", res.Stdout)
	}
	if _, err := os.Stat(filepath.Join(target, "glossary", "ARTIFACT.md")); err == nil {
		t.Errorf("dry-run wrote a file")
	}
}

// sync --json emits a structured envelope.
func TestHarness_SyncJSON(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"glossary/ARTIFACT.md": agentArtifact("glossary")})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none", "--json")
	if res.Exit != 0 {
		t.Fatalf("json sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	var env map[string]any
	if err := json.Unmarshal([]byte(res.Stdout), &env); err != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", err, res.Stdout)
	}
	// spec §7.5: {profile, target, harness, scope, artifacts}.
	for _, k := range []string{"profile", "target", "harness", "scope", "artifacts"} {
		if _, ok := env[k]; !ok {
			t.Errorf("json envelope missing %q: %v", k, env)
		}
	}
	if env["harness"] != "none" {
		t.Errorf("harness = %v, want none", env["harness"])
	}
}

// PODIUM_IDENTITY_PROVIDER=injected-session-token accepted.
func TestHarness_MCPInjectedSessionToken(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")})
	// A syntactically valid (unsigned) JWT shape; the bridge accepts the var at startup.
	tok := "eyJhbGciOiJub25lIn0.eyJzdWIiOiJhbGljZSJ9."
	chAssertInitOK(t, chMCPEnv(t, reg,
		"PODIUM_HARNESS=claude-code",
		"PODIUM_IDENTITY_PROVIDER=injected-session-token",
		"PODIUM_SESSION_TOKEN="+tok))
}

// oauth-device-code is the default (absent var) and the binary still starts.
func TestHarness_MCPDefaultIdentityProvider(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")})
	chAssertInitOK(t, chMCPEnv(t, reg, "PODIUM_IDENTITY_PROVIDER="))
}

// every documented harness adapter id is registered.
func TestHarness_AllHarnessIDsRegistered(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")})
	ids := []string{"none", "claude-code", "claude-desktop", "claude-cowork", "cursor", "codex", "gemini", "opencode", "pi", "hermes"}
	for _, id := range ids {
		id := id
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			res := mcpExec(t, chMCPEnv(t, reg, "PODIUM_HARNESS="+id), rpcReq{ID: 1, Method: "initialize", Params: chInitParams})
			if strings.Contains(res.Stdout, "config.unknown_harness") || strings.Contains(res.Stderr, "config.unknown_harness") {
				t.Errorf("harness %q reported config.unknown_harness", id)
			}
			result := rpcResult(t, res.Stdout, 1)
			if result["protocolVersion"] != "2024-11-05" {
				t.Errorf("harness %q: protocolVersion=%v", id, result["protocolVersion"])
			}
		})
	}
}

// sync is idempotent across two runs.
func TestHarness_SyncIdempotent(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"greet/ARTIFACT.md":      greetSkillArtifact,
		"greet/SKILL.md":         skillBody("greet"),
		"rules/code/ARTIFACT.md": chRule("always", ""),
	})
	target := t.TempDir()
	chSync(t, reg, target, "claude-code")
	first := readTreeFiltered(t, target)
	chSync(t, reg, target, "claude-code")
	second := readTreeFiltered(t, target)
	if len(first) != len(second) {
		t.Fatalf("file count changed: %d -> %d", len(first), len(second))
	}
	for path, content := range first {
		if second[path] != content {
			t.Errorf("content for %s changed between runs", path)
		}
	}
}

// PODIUM_OVERLAY_PATH overrides the registry for load_artifact. Spec: §6.4 —
// the overlay keeps its own collision rule, which §4.6 Same-ID copies does not
// govern.
func TestHarness_MCPOverlayOverridesRegistry(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"my-rule/ARTIFACT.md": "---\ntype: rule\nversion: 1.0.0\nrule_mode: always\n---\n\nREGISTRY V1 body.\n",
	})
	overlay := writeRegistry(t, map[string]string{
		"my-rule/ARTIFACT.md": "---\ntype: rule\nversion: 2.0.0\nrule_mode: always\n---\n\nOVERLAY V2 body.\n",
	})
	mat := t.TempDir()
	res := mcpExec(t, chMCPEnv(t, reg, "PODIUM_HARNESS=none", "PODIUM_OVERLAY_PATH="+overlay, "PODIUM_MATERIALIZE_ROOT="+mat),
		toolCall(1, "load_artifact", map[string]any{"id": "my-rule"}))
	result := rpcResult(t, res.Stdout, 1)
	body, _ := result["manifest_body"].(string)
	fm, _ := result["frontmatter"].(string)
	if !strings.Contains(body+fm, "OVERLAY V2") && !strings.Contains(fm, "2.0.0") {
		t.Errorf("overlay did not take precedence; body=%q frontmatter=%q", body, fm)
	}
}

// Spec: §6.4, §11 — an overlay artifact that declares extends: on the
// registry-side ID replaces that artifact wholesale through podium-mcp. The
// consumer resolves no extends: chain for an overlay artifact, so load_artifact
// returns the overlay's own body and frontmatter without an error.
func TestHarness_MCPOverlayWithExtendsReplaces(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"my-rule/ARTIFACT.md": "---\ntype: rule\nversion: 1.0.0\nrule_mode: always\ndescription: base\n---\n\nREGISTRY V1 body.\n",
	})
	overlayManifest := "---\ntype: rule\nversion: 2.0.0\nrule_mode: always\ndescription: overlay\nextends: my-rule\n---\n\nOVERLAY V2 body.\n"
	overlay := writeRegistry(t, map[string]string{"my-rule/ARTIFACT.md": overlayManifest})
	mat := t.TempDir()
	res := mcpExec(t, chMCPEnv(t, reg, "PODIUM_HARNESS=none", "PODIUM_OVERLAY_PATH="+overlay, "PODIUM_MATERIALIZE_ROOT="+mat),
		toolCall(1, "load_artifact", map[string]any{"id": "my-rule"}))
	result := rpcResult(t, res.Stdout, 1)
	if isErr, _ := result["isError"].(bool); isErr {
		t.Fatalf("load_artifact returned an error result: %v", result)
	}
	body, _ := result["manifest_body"].(string)
	if !strings.Contains(body, "OVERLAY V2 body.") || strings.Contains(body, "REGISTRY V1") {
		t.Errorf("manifest_body = %q, want the overlay body only", body)
	}
	// The overlay load result carries the frontmatter through its derived
	// fields: the overlay's version, the overlay layer, and the §4.7.6 digest
	// over the overlay's own authored ARTIFACT.md, extends: line included.
	if result["version"] != "2.0.0" || result["layer"] != "overlay" {
		t.Errorf("version=%v layer=%v, want 2.0.0 from the overlay layer", result["version"], result["layer"])
	}
	if want := "sha256:" + version.CanonicalContentHash([]byte(overlayManifest), nil, nil); result["content_hash"] != want {
		t.Errorf("content_hash = %v, want %v (the overlay's authored bytes)", result["content_hash"], want)
	}
}

// ---- §6.7 harness-adapter findings --------------

// a session_end hook materializes for codex. The §6.7.1 matrix grades
// codex hook_event ✓, which requires the adapter to config-merge every common
// event; session_end was previously unmapped and produced no output. spec: §6.7.1.
func TestHarness_CodexSessionEndHookMaterializes(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"audit/teardown/ARTIFACT.md": "---\ntype: hook\nversion: 1.0.0\ndescription: teardown.\n" +
			"hook_event: session_end\nhook_action: |\n  echo bye\n---\n\nbody\n",
	})
	target := t.TempDir()
	chSync(t, reg, target, "codex")
	cfg := readFile(t, filepath.Join(target, ".codex", "config.toml"))
	if !strings.Contains(cfg, "[[hooks.SessionEnd]]") {
		t.Errorf("session_end hook did not config-merge a SessionEnd table:\n%s", cfg)
	}
}

// an agent that declares mcpServers and targets codex (✗ for the
// mcpServers field) is an ingest lint error. Before the fix the lint never
// evaluated the mcpServers row, so the field was dropped silently. spec: §6.7.1.
func TestHarness_MCPServersTargetingCodexLintErrors(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"agents/warehouse/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: d.\n" +
			"mcpServers:\n  - name: finance-warehouse\n    command: npx\n" +
			"target_harnesses: [codex]\n---\n\nbody\n",
	})
	res := runPodium(t, "", nil, "lint", "--registry", reg)
	if res.Exit != 1 {
		t.Fatalf("lint exit=%d, want 1\nstdout=%s", res.Exit, res.Stdout)
	}
	if !strings.Contains(res.Stdout, "mcpServers") || !strings.Contains(res.Stdout, "codex") {
		t.Errorf("expected a capability error naming mcpServers and codex:\n%s", res.Stdout)
	}
}

// the same agent targeting claude-code (✓ for mcpServers) lints clean.
func TestHarness_MCPServersTargetingClaudeCodeLintClean(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"agents/warehouse/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: d.\n" +
			"mcpServers:\n  - name: finance-warehouse\n    command: npx\n" +
			"target_harnesses: [claude-code]\n---\n\nbody\n",
	})
	res := runPodium(t, "", nil, "lint", "--registry", reg)
	if res.Exit != 0 {
		t.Fatalf("lint exit=%d, want 0\nstdout=%s", res.Exit, res.Stdout)
	}
	if strings.Contains(res.Stdout, "[error]") {
		t.Errorf("claude-code ✓ for mcpServers must lint clean:\n%s", res.Stdout)
	}
}

// podium sync refuses when sync.yaml pins a min_server_version above
// this binary (§6.7 "Versioning": older binaries refuse to start).
func TestHarness_SyncRefusesBelowMinServerVersion(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"glossary/ARTIFACT.md": agentArtifact("glossary")})
	ws := t.TempDir()
	chWriteSyncYAML(t, ws, "defaults:\n  registry: "+reg+"\n  min_server_version: \"99.0.0\"\n")
	res := runPodium(t, ws, []string{"PODIUM_REGISTRY="}, "sync")
	if res.Exit != 2 {
		t.Fatalf("sync exit=%d, want 2\nstderr=%s", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "config.server_version_too_old") {
		t.Errorf("stderr missing config.server_version_too_old:\n%s", res.Stderr)
	}
}

// podium sync proceeds when the pinned min_server_version is at or
// below this binary's version.
func TestHarness_SyncAllowsAtOrAboveMinServerVersion(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"glossary/ARTIFACT.md": agentArtifact("glossary")})
	ws := t.TempDir()
	chWriteSyncYAML(t, ws, "defaults:\n  registry: "+reg+"\n  min_server_version: \"0.0.1\"\n")
	res := runPodium(t, ws, []string{"PODIUM_REGISTRY="}, "sync")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d, want 0\nstderr=%s", res.Exit, res.Stderr)
	}
	mustExist(t, filepath.Join(ws, "glossary", "ARTIFACT.md"))
}

// the podium-mcp bridge refuses to start when sync.yaml pins a
// min_server_version above this binary. The bridge reads the pin from the
// workspace .podium/sync.yaml in its working directory. spec: §6.7 "Versioning".
func TestHarness_MCPRefusesBelowMinServerVersion(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	chWriteSyncYAML(t, ws, "defaults:\n  registry: https://registry.example\n  min_server_version: \"99.0.0\"\n")
	env := []string{
		"PODIUM_REGISTRY=https://registry.example",
		"PODIUM_CACHE_DIR=" + t.TempDir(),
	}
	// loadConfig refuses before the serve loop, so the bridge exits without
	// reading stdin; a bounded deadline guards against any hang.
	res := runBin(t, cmdharness.Bin(t, "podium-mcp"), ws, env, nil, 30*time.Second, mcpSeamArgs(t)...)
	if res.Exit != 2 {
		t.Fatalf("podium-mcp exit=%d, want 2\nstderr=%s", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "config.server_version_too_old") {
		t.Errorf("stderr missing config.server_version_too_old:\n%s", res.Stderr)
	}
}
