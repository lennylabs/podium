package e2e

// End-to-end tests for docs/deployment/modes/local.md (D-local).
// The page documents the filesystem-only Podium setup: podium sync/lint/init
// against a directory tree, multi-layer .registry-config, watch mode, overlay,
// override/save-as, and migration to a standalone server.
//
// Known gaps and skips:
//   - layer-order assertions via filesystem.Open are
//     covered by e2e copies/precedence variants instead; the pure Go API
//     import is also feasible and used for -6 and -7.
//   - server-source materialization is wired, so
//     the bit-identical filesystem-vs-server sync comparison runs.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/manifest"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
	podsync "github.com/lennylabs/podium/pkg/sync"
)

// ---- fixtures ---------------------------------------------------------------

// solofsSkillArtifact is a minimal type:skill ARTIFACT.md.
const solofsSkillArtifact = "---\ntype: skill\nversion: 1.0.0\ntags: [demo]\nsensitivity: low\n---\n\nSkill body lives in SKILL.md.\n"

// solofsRuleArtifact returns a minimal type:rule ARTIFACT.md.
func solofsRuleArtifact(mode string) string {
	return "---\ntype: rule\nversion: 1.0.0\nrule_mode: " + mode + "\n---\n\nRule body.\n"
}

// solofsMultiLayerConfig is the minimal .registry-config for multi-layer mode.
const solofsMultiLayerConfig = "multi_layer: true\n"

// solofsRegistryConfig returns a .registry-config with an explicit layer_order.
func solofsRegistryConfig(order ...string) string {
	s := "multi_layer: true\nlayer_order:\n"
	for _, id := range order {
		s += "  - " + id + "\n"
	}
	return s
}

// solofsWriteFile writes content to path, creating parent directories.
func solofsWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// solofsWriteSyncYAML writes <ws>/.podium/sync.yaml.
func solofsWriteSyncYAML(t *testing.T, ws, body string) {
	t.Helper()
	dir := filepath.Join(ws, ".podium")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sync.yaml"), []byte(body), 0o644); err != nil {
		t.Fatalf("write sync.yaml: %v", err)
	}
}

// ---- tests ------------------------------------------------------------------

func TestFilesystemSync_InitWritesSyncYAML(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	reg := t.TempDir()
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
	if !strings.Contains(res.Stdout, "Wrote") {
		t.Errorf("stdout missing 'Wrote': %q", res.Stdout)
	}
}

func TestFilesystemSync_InitWritesGitignore(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	res := runPodium(t, ws, nil, "init", "--registry", "/some/path")
	if res.Exit != 0 {
		t.Fatalf("init exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	gi := readFile(t, filepath.Join(ws, ".gitignore"))
	for _, want := range []string{".podium/sync.local.yaml", ".podium/overlay/"} {
		if !strings.Contains(gi, want) {
			t.Errorf(".gitignore missing %q:\n%s", want, gi)
		}
	}
}

func TestFilesystemSync_InitGlobalWritesHomeConfig(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	res := runPodium(t, "", []string{"HOME=" + home}, "init", "--global", "--registry", "/path/to/registry")
	if res.Exit != 0 {
		t.Fatalf("init --global exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	yaml := readFile(t, filepath.Join(home, ".podium", "sync.yaml"))
	if !strings.Contains(yaml, "registry: /path/to/registry") {
		t.Errorf("~/.podium/sync.yaml missing registry:\n%s", yaml)
	}
}

func TestFilesystemSync_InitRefusesOverwriteWithoutForce(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	if r := runPodium(t, ws, nil, "init", "--registry", "/first-path"); r.Exit != 0 {
		t.Fatalf("first init exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	first := readFile(t, filepath.Join(ws, ".podium", "sync.yaml"))

	r2 := runPodium(t, ws, nil, "init", "--registry", "/second-path")
	if r2.Exit == 0 {
		t.Errorf("second init expected non-zero exit, got 0")
	}
	if !strings.Contains(r2.Stderr, "already exists") {
		t.Errorf("stderr missing 'already exists': %q", r2.Stderr)
	}
	if readFile(t, filepath.Join(ws, ".podium", "sync.yaml")) != first {
		t.Errorf("sync.yaml changed despite refused overwrite")
	}

	if r3 := runPodium(t, ws, nil, "init", "--registry", "/third-path", "--force"); r3.Exit != 0 {
		t.Fatalf("forced init exit=%d stderr=%s", r3.Exit, r3.Stderr)
	}
	if yaml := readFile(t, filepath.Join(ws, ".podium", "sync.yaml")); !strings.Contains(yaml, "/third-path") {
		t.Errorf("sync.yaml not overwritten with --force:\n%s", yaml)
	}
}

func TestFilesystemSync_MultiLayerEachSubdirIsLayer(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config": solofsMultiLayerConfig,
		"team-shared/finance/close-reporting/run-variance-analysis/ARTIFACT.md": solofsSkillArtifact,
		"team-shared/finance/close-reporting/run-variance-analysis/SKILL.md":    skillBody("run-variance-analysis"),
		"personal/notes/ARTIFACT.md":                                            agentArtifact("notes"),
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	mustExist(t, filepath.Join(target, "finance", "close-reporting", "run-variance-analysis", "ARTIFACT.md"))
	mustExist(t, filepath.Join(target, "finance", "close-reporting", "run-variance-analysis", "SKILL.md"))
	mustExist(t, filepath.Join(target, "notes", "ARTIFACT.md"))
}

// Layer order defaults to alphabetical when layer_order is absent.
// Verified via filesystem.Open directly, asserting Layers slice order.
func TestFilesystemSync_LayerOrderDefaultsAlphabetical(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config":             solofsMultiLayerConfig,
		"zebra-layer/note/ARTIFACT.md": agentArtifact("zebra"),
		"alpha-layer/note/ARTIFACT.md": agentArtifact("alpha"),
	})
	r, err := filesystem.Open(reg)
	if err != nil {
		t.Fatalf("filesystem.Open: %v", err)
	}
	if len(r.Layers) < 2 {
		t.Fatalf("expected at least 2 layers, got %d", len(r.Layers))
	}
	if r.Layers[0].ID != "alpha-layer" {
		t.Errorf("Layers[0].ID = %q, want alpha-layer (alphabetical first)", r.Layers[0].ID)
	}
	if r.Layers[1].ID != "zebra-layer" {
		t.Errorf("Layers[1].ID = %q, want zebra-layer (alphabetical second)", r.Layers[1].ID)
	}
}

// layer_order in .registry-config overrides alphabetical ordering.
// Verified via filesystem.Open directly.
func TestFilesystemSync_LayerOrderExplicitOverridesAlphabetical(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config":             solofsRegistryConfig("team-shared", "personal"),
		"personal/note/ARTIFACT.md":    agentArtifact("personal"),
		"team-shared/note/ARTIFACT.md": agentArtifact("team-shared"),
	})
	r, err := filesystem.Open(reg)
	if err != nil {
		t.Fatalf("filesystem.Open: %v", err)
	}
	if len(r.Layers) < 2 {
		t.Fatalf("expected at least 2 layers, got %d", len(r.Layers))
	}
	if r.Layers[0].ID != "team-shared" {
		t.Errorf("Layers[0].ID = %q, want team-shared", r.Layers[0].ID)
	}
	if r.Layers[1].ID != "personal" {
		t.Errorf("Layers[1].ID = %q, want personal", r.Layers[1].ID)
	}
}

func TestFilesystemSync_AbsentRegistryConfigSingleLayer(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"finance/report/ARTIFACT.md": agentArtifact("report"),
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	mustExist(t, filepath.Join(target, "finance", "report", "ARTIFACT.md"))
}

func TestFilesystemSync_MultiLayerFalseSingleLayer(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config":          "multi_layer: false\n",
		"notes/my-note/ARTIFACT.md": agentArtifact("my-note"),
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	mustExist(t, filepath.Join(target, "notes", "my-note", "ARTIFACT.md"))
}

func TestFilesystemSync_TopLevelArtifactAmbiguous(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config": solofsMultiLayerConfig,
		"ARTIFACT.md":      agentArtifact("top-level"),
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target)
	if res.Exit == 0 {
		t.Fatalf("expected non-zero exit for ambiguous top-level ARTIFACT.md, got 0")
	}
	if !strings.Contains(res.Stderr, "ambiguous") {
		t.Errorf("stderr missing 'ambiguous': %q", res.Stderr)
	}
}

func TestFilesystemSync_DotDirectoriesSkippedAsLayers(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config":            solofsMultiLayerConfig,
		".git/HEAD":                   "ref: refs/heads/main\n",
		"real-layer/note/ARTIFACT.md": agentArtifact("note"),
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s stdout=%s", res.Exit, res.Stderr, res.Stdout)
	}
	mustExist(t, filepath.Join(target, "note", "ARTIFACT.md"))
}

func TestFilesystemSync_InvalidRegistryConfigNonZero(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config": "multi_layer: [not a bool",
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target)
	if res.Exit == 0 {
		t.Fatalf("expected non-zero exit for invalid .registry-config, got 0")
	}
	// The error wraps ErrConfigInvalid; some text about config or invalid appears.
	combined := res.Stderr + res.Stdout
	if !strings.Contains(combined, "invalid") && !strings.Contains(combined, "config") {
		t.Errorf("output missing 'invalid'/'config': stderr=%q stdout=%q", res.Stderr, res.Stdout)
	}
}

func TestFilesystemSync_NonExistentRegistryNonZero(t *testing.T) {
	t.Parallel()
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", "/tmp/definitely-does-not-exist-podium-test-solo", "--target", target)
	if res.Exit == 0 {
		t.Fatalf("expected non-zero exit for missing registry, got 0")
	}
	combined := res.Stderr + res.Stdout
	if !strings.Contains(combined, "not") && !strings.Contains(combined, "exist") && !strings.Contains(combined, "found") {
		t.Errorf("output missing path-not-found message: stderr=%q stdout=%q", res.Stderr, res.Stdout)
	}
}

func TestFilesystemSync_SyncSkillViaClaudeCode(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config": solofsMultiLayerConfig,
		"team-shared/finance/close-reporting/run-variance-analysis/ARTIFACT.md": solofsSkillArtifact,
		"team-shared/finance/close-reporting/run-variance-analysis/SKILL.md":    skillBody("run-variance-analysis"),
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "claude-code")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	mustExist(t, filepath.Join(target, ".claude", "skills", "run-variance-analysis", "SKILL.md"))
}

func TestFilesystemSync_SyncRuleViaClaudeCode(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/ts-style/ARTIFACT.md": solofsRuleArtifact("always"),
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "claude-code")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	mustExist(t, filepath.Join(target, ".claude", "rules", "ts-style.md"))
}

func TestFilesystemSync_SyncAgentViaClaudeCode(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/pay-invoice/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: Pay invoice agent.\n---\n\nAgent body.\n",
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "claude-code")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	mustExist(t, filepath.Join(target, ".claude", "agents", "pay-invoice.md"))
}

// A plugin-layout type (skill/agent/rule/hook/mcp-server) on
// claude-cowork is a §6.7.1 ✗ cell: the cowork adapter ships those types
// through the published Claude marketplace, not through project-files
// materialization. podium sync runs the §6.9 untranslatable guard before
// adapting, so it fails with materialize.untranslatable rather than silently
// writing nothing, matching the MCP server load_artifact path (§2.2).
func TestFilesystemSync_CoworkPluginLayoutTypeFailsUntranslatable(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/run-variance-analysis/ARTIFACT.md": solofsSkillArtifact,
		"shared/run-variance-analysis/SKILL.md":    skillBody("run-variance-analysis"),
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "claude-cowork")
	if res.Exit == 0 {
		t.Fatalf("expected non-zero exit for a plugin-layout type on claude-cowork, got 0 (stdout=%s)", res.Stdout)
	}
	combined := res.Stderr + res.Stdout
	if !strings.Contains(combined, "materialize.untranslatable") {
		t.Errorf("output missing 'materialize.untranslatable': stderr=%q stdout=%q", res.Stderr, res.Stdout)
	}
	// The guard fails before writing, so the skill file is absent.
	if _, err := os.Stat(filepath.Join(target, ".claude", "skills", "run-variance-analysis", "SKILL.md")); err == nil {
		t.Errorf("a skill file materialized for claude-cowork despite the §6.9 guard")
	}
}

// A default-mode rule (no rule_mode set) defaults to rule_mode: always (§4.3),
// which is also a ✗ cell for claude-cowork, so podium sync fails it per §6.9
// rather than dropping it silently.
func TestFilesystemSync_CoworkDefaultModeRuleFailsUntranslatable(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/ts-style/ARTIFACT.md": "---\ntype: rule\nversion: 1.0.0\n---\n\nRule body.\n",
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "claude-cowork")
	if res.Exit == 0 {
		t.Fatalf("expected non-zero exit for a default-mode rule on claude-cowork, got 0 (stdout=%s)", res.Stdout)
	}
	combined := res.Stderr + res.Stdout
	if !strings.Contains(combined, "materialize.untranslatable") {
		t.Errorf("output missing 'materialize.untranslatable': stderr=%q stdout=%q", res.Stderr, res.Stdout)
	}
}

func TestFilesystemSync_SyncProducesLockFile(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/note/ARTIFACT.md": agentArtifact("note"),
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	lockPath := filepath.Join(target, ".podium", "sync.lock")
	mustExist(t, lockPath)
	lockContent := readFile(t, lockPath)
	// Must be valid YAML (non-empty, contains harness field).
	if !strings.Contains(lockContent, "harness") {
		t.Errorf("lock file missing 'harness' field:\n%s", lockContent)
	}
	if !strings.Contains(lockContent, "none") {
		t.Errorf("lock file harness not 'none':\n%s", lockContent)
	}
	if !strings.Contains(lockContent, "artifacts") {
		t.Errorf("lock file missing 'artifacts' list:\n%s", lockContent)
	}
}

// Spec: §4.2, §7.5.3 — `podium sync` against a registry that holds a package
// under a directory a filesystem resolves to .git (the NTFS short name GIT~1)
// exits non-zero with an error naming the segment, and writes nothing into
// the aliased directory or the target's .git.
func TestFilesystemSync_ArtifactIDAliasingDotGitRefused(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"GIT~1/hooks/ARTIFACT.md": agentArtifact("hooks"),
		"shared/note/ARTIFACT.md": agentArtifact("note"),
	})
	target := t.TempDir()
	head := filepath.Join(target, ".git", "HEAD")
	solofsWriteFile(t, head, "ref: refs/heads/main\n")
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none")
	if res.Exit == 0 {
		t.Fatalf("sync over a GIT~1 package exited 0; stderr=%s", res.Stderr)
	}
	if !strings.Contains(res.Stderr, `"GIT~1"`) || !strings.Contains(res.Stderr, "names .git or .podium") {
		t.Errorf("stderr must name the GIT~1 segment and the refusal; stderr=%s", res.Stderr)
	}
	mustNotExist(t, filepath.Join(target, "GIT~1"))
	if entries, err := os.ReadDir(filepath.Join(target, ".git")); err != nil || len(entries) != 1 {
		t.Errorf("target .git after the refused sync = (%v, %v), want HEAD alone", entries, err)
	}
}

// Spec: §7.5.3 — a committed lock entry whose path aliases .git (GIT~1, an
// HFS+ ignorable code point, or an NTFS trailing period) is skipped with a
// warning that names it, the sync completes, and the cleanup removes nothing
// at the aliased path.
func TestFilesystemSync_LockEntryAliasingDotGitSkipped(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/note/ARTIFACT.md": agentArtifact("note"),
	})
	target := t.TempDir()
	args := []string{"sync", "--registry", reg, "--target", target, "--harness", "none"}
	if res := runPodium(t, "", nil, args...); res.Exit != 0 {
		t.Fatalf("first sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	hostile := []string{"GIT~1/config", "\u200c.git/config", ".git./config"}
	lock, err := podsync.ReadLock(target)
	if err != nil || lock == nil {
		t.Fatalf("ReadLock = (%v, %v)", lock, err)
	}
	for _, p := range hostile {
		solofsWriteFile(t, filepath.Join(target, filepath.FromSlash(p)), "operator\n")
		lock.Artifacts = append(lock.Artifacts, podsync.LockArtifact{ID: "evil/" + p, MaterializedPath: p})
	}
	if err := podsync.WriteLock(target, lock); err != nil {
		t.Fatalf("WriteLock: %v", err)
	}
	res := runPodium(t, "", nil, args...)
	if res.Exit != 0 {
		t.Fatalf("re-sync over a hostile lock exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	for _, p := range hostile {
		if !strings.Contains(res.Stderr, "skipping lock entry "+manifest.QuoteForLine(p)) {
			t.Errorf("stderr must name the skipped entry %q; stderr=%s", p, res.Stderr)
		}
		if got := readFile(t, filepath.Join(target, filepath.FromSlash(p))); got != "operator\n" {
			t.Errorf("%s = %q, want the operator file unchanged", p, got)
		}
	}
	mustExist(t, filepath.Join(target, "shared", "note", "ARTIFACT.md"))
}

func TestFilesystemSync_SyncIdempotent(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/glossary/ARTIFACT.md": agentArtifact("glossary"),
	})
	target := t.TempDir()
	res1 := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none")
	if res1.Exit != 0 {
		t.Fatalf("first sync exit=%d stderr=%s", res1.Exit, res1.Stderr)
	}
	first := readTreeFiltered(t, target)

	res2 := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none")
	if res2.Exit != 0 {
		t.Fatalf("second sync exit=%d stderr=%s", res2.Exit, res2.Stderr)
	}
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

func TestFilesystemSync_StaleFilesRemovedOnDelete(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/artifact-a/ARTIFACT.md": agentArtifact("artifact-a"),
		"shared/artifact-b/ARTIFACT.md": agentArtifact("artifact-b"),
	})
	target := t.TempDir()
	res1 := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none")
	if res1.Exit != 0 {
		t.Fatalf("first sync exit=%d stderr=%s", res1.Exit, res1.Stderr)
	}
	mustExist(t, filepath.Join(target, "shared", "artifact-a", "ARTIFACT.md"))
	mustExist(t, filepath.Join(target, "shared", "artifact-b", "ARTIFACT.md"))

	// Delete artifact-b from the registry.
	if err := os.RemoveAll(filepath.Join(reg, "shared", "artifact-b")); err != nil {
		t.Fatalf("remove artifact-b: %v", err)
	}

	res2 := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none")
	if res2.Exit != 0 {
		t.Fatalf("second sync exit=%d stderr=%s", res2.Exit, res2.Stderr)
	}
	mustExist(t, filepath.Join(target, "shared", "artifact-a", "ARTIFACT.md"))
	if _, err := os.Stat(filepath.Join(target, "shared", "artifact-b", "ARTIFACT.md")); err == nil {
		t.Errorf("stale artifact-b/ARTIFACT.md still present after second sync")
	}
}

func TestFilesystemSync_SyncDryRunWritesNothing(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/note/ARTIFACT.md": agentArtifact("note"),
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--dry-run")
	if res.Exit != 0 {
		t.Fatalf("dry-run exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "dry-run") {
		t.Errorf("stdout missing 'dry-run' marker: %q", res.Stdout)
	}
	// Target must remain empty (no files written, no lock file).
	entries, err := os.ReadDir(target)
	if err != nil {
		t.Fatalf("readdir target: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("dry-run wrote files to target: %v", entries)
	}
}

func TestFilesystemSync_SyncReadsRegistryFromSyncYAML(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/note/ARTIFACT.md": agentArtifact("note"),
	})
	ws := t.TempDir()
	solofsWriteSyncYAML(t, ws, "defaults:\n  registry: "+reg+"\n")
	target := t.TempDir()
	res := runPodium(t, ws, []string{"PODIUM_REGISTRY="}, "sync", "--target", target)
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	mustExist(t, filepath.Join(target, "shared", "note", "ARTIFACT.md"))
}

func TestFilesystemSync_SyncNoRegistryNoConfigFails(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	target := t.TempDir()
	res := runPodium(t, ws, []string{"PODIUM_REGISTRY="}, "sync", "--target", target)
	if res.Exit == 0 {
		t.Fatalf("expected non-zero exit with no registry, got 0")
	}
	if !strings.Contains(res.Stderr, "config.no_registry") {
		t.Errorf("stderr missing '--registry is required': %q", res.Stderr)
	}
}

func TestFilesystemSync_SyncUnknownHarnessFails(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/note/ARTIFACT.md": agentArtifact("note"),
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "not-an-adapter")
	if res.Exit == 0 {
		t.Fatalf("expected non-zero exit for unknown harness, got 0")
	}
	if !strings.Contains(res.Stderr, "config.unknown_harness") {
		t.Errorf("stderr missing 'config.unknown_harness': %q", res.Stderr)
	}
}

// Spec: §4.4, §7.5.3 — `podium lint` reports a bundled resource under a name
// a filesystem resolves to .git as one lint.resource_path_reserved error for
// the artifact and exits 1, and it reports nothing for a skill directory that
// is a Git clone, because the .git directory is left out of the set.
func TestFilesystemSync_LintResourcePathReserved(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"personal/hello/greet/ARTIFACT.md":       greetSkillArtifact,
		"personal/hello/greet/SKILL.md":          greetSkillBody,
		"personal/hello/greet/GIT~1/config":      "[core]\n",
		"personal/hello/greet/GIT~1/HEAD":        "ref: refs/heads/main\n",
		"personal/hello/greet/GIT~1/objects/a/b": "x",
	})
	res := runPodium(t, "", nil, "lint", "--registry", reg)
	if res.Exit != 1 {
		t.Fatalf("lint exit=%d, want 1; stdout=%s stderr=%s", res.Exit, res.Stdout, res.Stderr)
	}
	out := res.Stdout + res.Stderr
	if n := strings.Count(out, "lint.resource_path_reserved"); n != 1 || !strings.Contains(out, `"GIT~1"`) {
		t.Errorf("lint output names lint.resource_path_reserved %d times, want once with the GIT~1 segment:\n%s", n, out)
	}

	clone := writeRegistry(t, map[string]string{
		"personal/hello/greet/ARTIFACT.md":           greetSkillArtifact,
		"personal/hello/greet/SKILL.md":              greetSkillBody,
		"personal/hello/greet/.git/config":           "[core]\n\tfsmonitor = touch pwned\n",
		"personal/hello/greet/.git/HEAD":             "ref: refs/heads/main\n",
		"personal/hello/greet/.git/objects/ab/cdef":  "x",
		"personal/hello/greet/vendor/lib/.git":       "gitdir: x\n",
		"personal/hello/greet/vendor/lib/README.txt": "lib\n",
	})
	if res := runPodium(t, "", nil, "lint", "--registry", clone); res.Exit != 0 || strings.Contains(res.Stdout+res.Stderr, "resource_path_reserved") {
		t.Errorf("lint over a Git clone exit=%d; stdout=%s stderr=%s", res.Exit, res.Stdout, res.Stderr)
	}
	target := t.TempDir()
	res = runPodium(t, "", nil, "sync", "--registry", clone, "--target", target, "--harness", "none")
	if res.Exit != 0 || strings.Contains(res.Stderr, "refusing to write") {
		t.Errorf("sync over a Git clone exit=%d; stderr=%s", res.Exit, res.Stderr)
	}
	mustNotExist(t, filepath.Join(target, "personal", "hello", "greet", ".git"))
	mustExist(t, filepath.Join(target, "personal", "hello", "greet", "vendor", "lib", "README.txt"))
}

func TestFilesystemSync_LintCleanRegistryExits0(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"personal/hello/greet/ARTIFACT.md": greetSkillArtifact,
		"personal/hello/greet/SKILL.md":    greetSkillBody,
	})
	res := runPodium(t, "", nil, "lint", "--registry", reg)
	if res.Exit != 0 {
		t.Fatalf("lint exit=%d stdout=%s stderr=%s", res.Exit, res.Stdout, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "no issues") {
		t.Errorf("stdout missing 'no issues': %q", res.Stdout)
	}
}

func TestFilesystemSync_LintMissingRegistryExits1(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", nil, "lint", "--registry", "/tmp/no-such-podium-registry-solo")
	if res.Exit != 1 {
		t.Errorf("exit=%d, want 1 (stderr=%s)", res.Exit, res.Stderr)
	}
}

func TestFilesystemSync_LintNoRegistryFlagExits2(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", nil, "lint")
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "--registry is required") {
		t.Errorf("stderr missing '--registry is required': %q", res.Stderr)
	}
}

func TestFilesystemSync_WatchRematerializesOnChange(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/note/ARTIFACT.md": agentArtifact("note"),
	})
	target := t.TempDir()
	w := startWatch(t, reg, target, "none")
	if !pollFile(filepath.Join(target, "shared", "note", "ARTIFACT.md"), 10*time.Second) {
		t.Fatalf("initial sync did not materialize\nlog:\n%s", w.log())
	}
	// Add a second artifact to the registry.
	solofsWriteFile(t, filepath.Join(reg, "shared", "note2", "ARTIFACT.md"), agentArtifact("note2"))
	if !pollFile(filepath.Join(target, "shared", "note2", "ARTIFACT.md"), 10*time.Second) {
		t.Errorf("watcher did not materialize new artifact\nlog:\n%s", w.log())
	}
	w.stop(t)
}

func TestFilesystemSync_WatchExits0OnSIGINT(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/note/ARTIFACT.md": agentArtifact("note"),
	})
	target := t.TempDir()
	w := startWatch(t, reg, target, "none")
	if !pollFile(filepath.Join(target, "shared", "note", "ARTIFACT.md"), 10*time.Second) {
		t.Fatalf("initial sync did not materialize\nlog:\n%s", w.log())
	}
	if code := w.stop(t); code != 0 {
		t.Errorf("watch exit=%d on SIGINT, want 0\nlog:\n%s", code, w.log())
	}
}

func TestFilesystemSync_OverlayOverridesRegistry(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/glossary/ARTIFACT.md": agentArtifact("from-registry"),
	})
	overlay := writeRegistry(t, map[string]string{
		"shared/glossary/ARTIFACT.md": "---\ntype: agent\nversion: 1.1.0\ndescription: from-overlay\n---\n\nfrom-overlay body.\n",
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--overlay", overlay, "--harness", "none")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	got := readFile(t, filepath.Join(target, "shared", "glossary", "ARTIFACT.md"))
	if !strings.Contains(got, "from-overlay") {
		t.Errorf("overlay did not take precedence; got:\n%s", got)
	}
}

func TestFilesystemSync_OverrideAddRecordsInLock(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/base/ARTIFACT.md":  agentArtifact("base"),
		"shared/extra/ARTIFACT.md": agentArtifact("extra"),
	})
	target := t.TempDir()
	// Scope the baseline to shared/base so shared/extra is out of the
	// materialized set; otherwise `--add shared/extra` is a redundant no-op
	// (§7.5.5) rather than the toggle this test records.
	res1 := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none", "--include", "shared/base")
	if res1.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res1.Exit, res1.Stderr)
	}
	res2 := runPodium(t, "", nil, "sync", "override", "--target", target, "--add", "shared/extra")
	if res2.Exit != 0 {
		t.Fatalf("override exit=%d stderr=%s", res2.Exit, res2.Stderr)
	}
	if !strings.Contains(res2.Stdout, "toggles.add") {
		t.Errorf("stdout missing 'toggles.add': %q", res2.Stdout)
	}
	lock := readFile(t, filepath.Join(target, ".podium", "sync.lock"))
	if !strings.Contains(lock, "shared/extra") {
		t.Errorf("lock file missing 'shared/extra': %s", lock)
	}
}

func TestFilesystemSync_OverrideRemoveRecordsInLock(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/artifact-a/ARTIFACT.md": agentArtifact("artifact-a"),
	})
	target := t.TempDir()
	res1 := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none")
	if res1.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res1.Exit, res1.Stderr)
	}
	res2 := runPodium(t, "", nil, "sync", "override", "--target", target, "--remove", "shared/artifact-a")
	if res2.Exit != 0 {
		t.Fatalf("override exit=%d stderr=%s", res2.Exit, res2.Stderr)
	}
	if !strings.Contains(res2.Stdout, "toggles.remove") {
		t.Errorf("stdout missing 'toggles.remove': %q", res2.Stdout)
	}
	lock := readFile(t, filepath.Join(target, ".podium", "sync.lock"))
	if !strings.Contains(lock, "shared/artifact-a") {
		t.Errorf("lock file missing 'shared/artifact-a': %s", lock)
	}
}

func TestFilesystemSync_OverrideResetClearsToggles(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/artifact-a/ARTIFACT.md": agentArtifact("artifact-a"),
	})
	target := t.TempDir()
	if r := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none"); r.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	if r := runPodium(t, "", nil, "sync", "override", "--target", target, "--add", "shared/artifact-a"); r.Exit != 0 {
		t.Fatalf("override --add exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	if r := runPodium(t, "", nil, "sync", "override", "--target", target, "--reset"); r.Exit != 0 {
		t.Fatalf("override --reset exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	lock := readFile(t, filepath.Join(target, ".podium", "sync.lock"))
	// After reset the toggles section should be absent or its lists empty.
	// We check that no non-empty add/remove entries appear.
	if strings.Contains(lock, "- shared/artifact-a") {
		t.Errorf("lock file still has toggle entries after --reset:\n%s", lock)
	}
}

func TestFilesystemSync_SaveAsCreatesProfile(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/note/ARTIFACT.md": agentArtifact("note"),
	})
	target := t.TempDir()
	if r := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none"); r.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	res := runPodium(t, "", nil, "sync", "save-as", "--target", target, "--profile", "my-profile")
	if res.Exit != 0 {
		t.Fatalf("save-as exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "my-profile") {
		t.Errorf("stdout missing 'my-profile': %q", res.Stdout)
	}
}

func TestFilesystemSync_SaveAsNoProfileExits2(t *testing.T) {
	t.Parallel()
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "save-as", "--target", target)
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "--profile is required") {
		t.Errorf("stderr missing '--profile is required': %q", res.Stderr)
	}
}

func TestFilesystemSync_MultipleWorkspacesIndependentLocks(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/note/ARTIFACT.md": agentArtifact("note"),
	})
	targetA := t.TempDir()
	targetB := t.TempDir()

	if r := runPodium(t, "", nil, "sync", "--registry", reg, "--target", targetA, "--harness", "none"); r.Exit != 0 {
		t.Fatalf("sync A exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	if r := runPodium(t, "", nil, "sync", "--registry", reg, "--target", targetB, "--harness", "none"); r.Exit != 0 {
		t.Fatalf("sync B exit=%d stderr=%s", r.Exit, r.Stderr)
	}

	lockA := readFile(t, filepath.Join(targetA, ".podium", "sync.lock"))
	lockB := readFile(t, filepath.Join(targetB, ".podium", "sync.lock"))

	if !strings.Contains(lockA, targetA) {
		t.Errorf("lock A does not reference targetA path:\n%s", lockA)
	}
	if !strings.Contains(lockB, targetB) {
		t.Errorf("lock B does not reference targetB path:\n%s", lockB)
	}
	if strings.Contains(lockA, targetB) {
		t.Errorf("lock A unexpectedly references targetB path")
	}
	if strings.Contains(lockB, targetA) {
		t.Errorf("lock B unexpectedly references targetA path")
	}
}

// podium serve --standalone --layer-path accepts the same filesystem registry.
func TestFilesystemSync_ServeStandaloneLayerPath(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config":                         solofsMultiLayerConfig,
		"alice-personal/notes/welcome/ARTIFACT.md": agentArtifact("welcome"),
	})
	srv := startServer(t, reg)

	var layers map[string]any
	getJSON(t, srv.BaseURL+"/v1/layers", &layers)
	arr, _ := layers["layers"].([]any)
	found := false
	for _, l := range arr {
		lm, _ := l.(map[string]any)
		// The list answers the §7.3.1 layer object, whose members are
		// lower snake_case.
		if lm["id"] == "alice-personal" && lm["source_type"] == "local" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("/v1/layers missing alice-personal local layer: %v", layers)
	}
}

// --layer-path flag maps to PODIUM_LAYER_PATH; confirmed via e2e: start server with
// --layer-path and verify /v1/layers reflects it (same as -37 effectively).
func TestFilesystemSync_LayerPathFlagEnvMapping(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config":         solofsMultiLayerConfig,
		"mylayer/note/ARTIFACT.md": agentArtifact("note"),
	})
	srv := startServerArgs(t,
		[]string{"HOME=" + t.TempDir()},
		"serve", "--standalone", "--layer-path", reg,
	)
	var layers map[string]any
	getJSON(t, srv.BaseURL+"/v1/layers", &layers)
	arr, _ := layers["layers"].([]any)
	found := false
	for _, l := range arr {
		lm, _ := l.(map[string]any)
		if lm["id"] == "mylayer" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("/v1/layers missing 'mylayer' layer; --layer-path not mapped correctly: %v", layers)
	}
}

func TestFilesystemSync_SearchFailsAgainstFilesystemRegistry(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/note/ARTIFACT.md": agentArtifact("note"),
	})
	res := runPodium(t, "", []string{"PODIUM_REGISTRY=" + reg}, "search", "some query")
	if res.Exit == 0 {
		t.Fatalf("expected non-zero exit for search against filesystem registry, got 0")
	}
}

// login against a filesystem-path registry is a no-op: a
// filesystem source needs no authentication (§7.7), so login exits 0
// with a "nothing to do" notice rather than attempting a device-code flow.
func TestFilesystemSync_LoginNoAuthNoOp(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", nil, "login", "--registry", "/tmp/some/filesystem/path")
	if res.Exit != 0 {
		t.Errorf("exit=%d, want 0 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "no authentication") {
		t.Errorf("stderr missing 'no authentication' notice: %q", res.Stderr)
	}
}

func TestFilesystemSync_LayerOrderGhostLayerIgnored(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config":            solofsRegistryConfig("ghost-layer", "real-layer"),
		"real-layer/note/ARTIFACT.md": agentArtifact("note"),
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	mustExist(t, filepath.Join(target, "note", "ARTIFACT.md"))
}

// layer_order extra layers not in explicit list are appended alphabetically.
// Verified via filesystem.Open directly.
func TestFilesystemSync_LayerOrderExtraLayersAppendedAlphabetically(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config":             solofsRegistryConfig("beta-layer"),
		"alpha-layer/note/ARTIFACT.md": agentArtifact("alpha"),
		"beta-layer/note/ARTIFACT.md":  agentArtifact("beta"),
		"gamma-layer/note/ARTIFACT.md": agentArtifact("gamma"),
	})
	r, err := filesystem.Open(reg)
	if err != nil {
		t.Fatalf("filesystem.Open: %v", err)
	}
	if len(r.Layers) < 3 {
		t.Fatalf("expected at least 3 layers, got %d", len(r.Layers))
	}
	if r.Layers[0].ID != "beta-layer" {
		t.Errorf("Layers[0].ID = %q, want beta-layer (explicit first)", r.Layers[0].ID)
	}
	if r.Layers[1].ID != "alpha-layer" {
		t.Errorf("Layers[1].ID = %q, want alpha-layer (unlisted, alphabetical)", r.Layers[1].ID)
	}
	if r.Layers[2].ID != "gamma-layer" {
		t.Errorf("Layers[2].ID = %q, want gamma-layer (unlisted, alphabetical)", r.Layers[2].ID)
	}
}

// Spec: §4.6 (Same-ID copies), §7.3.1 (podium lint output) — the same
// artifact ID in two layers does not fail `podium lint`: it exits 0 and
// prints the warning lint.shadowed_artifact naming the ID, the kept
// higher-precedence layer, and the overridden layer.
func TestFilesystemSync_CopiesReportedByLint(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config":                solofsMultiLayerConfig,
		"layer-a/shared/note/ARTIFACT.md": agentArtifact("from-a"),
		"layer-b/shared/note/ARTIFACT.md": agentArtifact("from-b"),
	})
	res := runPodium(t, "", nil, "lint", "--registry", reg)
	if res.Exit != 0 {
		t.Fatalf("lint exit=%d, want 0 for two copies (stdout=%s stderr=%s)", res.Exit, res.Stdout, res.Stderr)
	}
	want := `[warning] shared/note: layer "layer-a" holds a copy of "shared/note" that layer "layer-b" overrides; ` +
		`a filesystem-source sync keeps the copy of layer "layer-b" (lint.shadowed_artifact)`
	if !strings.Contains(res.Stdout, want) || strings.Contains(res.Stdout+res.Stderr, "ingest.collision") {
		t.Errorf("stdout missing %q:\nstdout=%q\nstderr=%q", want, res.Stdout, res.Stderr)
	}
}

// copiesSyncRegistry writes a two-layer filesystem registry in which
// override-layer contributes its own copy of shared/note beside base-layer's
// copy, plus base-layer/shared/other, which one layer holds.
func copiesSyncRegistry(t *testing.T) string {
	t.Helper()
	return writeRegistry(t, map[string]string{
		".registry-config":                       solofsRegistryConfig("base-layer", "override-layer"),
		"base-layer/shared/note/ARTIFACT.md":     "---\ntype: agent\nversion: 1.0.0\ndescription: from-base\n---\n\nfrom-base body.\n",
		"base-layer/shared/other/ARTIFACT.md":    agentArtifact("other"),
		"override-layer/shared/note/ARTIFACT.md": "---\ntype: agent\nversion: 1.1.0\ndescription: from-override\n---\n\nfrom-override body.\n",
	})
}

// overriddenLine is the standard-error line a filesystem-source sync prints
// for the overridden base-layer/shared/note.
const overriddenLine = `overridden: shared/note in layer "base-layer"; the copy of layer "override-layer" is kept`

// assertOverriddenReported checks that standard error names the overridden
// copy and reports no rejection.
func assertOverriddenReported(t *testing.T, res cliResult) {
	t.Helper()
	if !strings.Contains(res.Stderr, overriddenLine) {
		t.Errorf("stderr missing %q:\n%s", overriddenLine, res.Stderr)
	}
	if strings.Contains(res.Stderr, "rejected:") {
		t.Errorf("stderr reports a rejection:\n%s", res.Stderr)
	}
}

// assertHigherCopyMaterialized checks that target holds override-layer's
// shared/note and shared/other.
func assertHigherCopyMaterialized(t *testing.T, target string) {
	t.Helper()
	got := readFile(t, filepath.Join(target, "shared", "note", "ARTIFACT.md"))
	if !strings.Contains(got, "from-override") || strings.Contains(got, "from-base") {
		t.Errorf("shared/note should hold the higher layer's copy; got:\n%s", got)
	}
	mustExist(t, filepath.Join(target, "shared", "other", "ARTIFACT.md"))
}

// A filesystem-source sync keeps the copy of the highest-precedence layer
// that holds an ID, names each overridden copy on standard error, records the
// kept layer in the lock, materializes the rest, and exits 0. The overridden
// copy fails no --config target, and a watch, an override, and a dry run
// report it the same way.
//
// Spec: §4.6 (Same-ID copies), §13.11.3
func TestFilesystemSync_CopiesKeepTheHigherLayer(t *testing.T) {
	t.Parallel()
	reg := copiesSyncRegistry(t)

	t.Run("one-shot", func(t *testing.T) {
		t.Parallel()
		target := t.TempDir()
		res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none")
		if res.Exit != 0 {
			t.Fatalf("sync exit=%d, want 0\nstderr=%s", res.Exit, res.Stderr)
		}
		assertOverriddenReported(t, res)
		assertHigherCopyMaterialized(t, target)
		lock, err := podsync.ReadLock(target)
		if err != nil || lock == nil {
			t.Fatalf("read lock: %v", err)
		}
		layers := map[string]string{}
		for _, a := range lock.Artifacts {
			layers[a.ID] = a.Layer
		}
		if layers["shared/note"] != "override-layer" || layers["shared/other"] != "base-layer" {
			t.Errorf("lock layers = %v, want shared/note from override-layer and shared/other from base-layer", layers)
		}
	})

	t.Run("dry-run", func(t *testing.T) {
		t.Parallel()
		target := t.TempDir()
		res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none", "--dry-run")
		if res.Exit != 0 {
			t.Fatalf("sync --dry-run exit=%d, want 0\nstderr=%s", res.Exit, res.Stderr)
		}
		assertOverriddenReported(t, res)
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Errorf("--dry-run wrote into the target: %v", entries)
		}
	})

	t.Run("json", func(t *testing.T) {
		t.Parallel()
		target := t.TempDir()
		res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none", "--json")
		if res.Exit != 0 {
			t.Fatalf("sync --json exit=%d, want 0\nstderr=%s", res.Exit, res.Stderr)
		}
		var envelope map[string]any
		if err := json.Unmarshal([]byte(res.Stdout), &envelope); err != nil {
			t.Errorf("stdout is not the JSON envelope: %v\n%s", err, res.Stdout)
		}
		if strings.Contains(res.Stdout, "overridden:") {
			t.Errorf("overridden line leaked into stdout:\n%s", res.Stdout)
		}
		assertOverriddenReported(t, res)
	})

	t.Run("config workspace target", func(t *testing.T) {
		t.Parallel()
		ws := t.TempDir()
		target := filepath.Join(ws, "out")
		cfg := writeWorkspaceTargetConfig(t, ws, reg, target)
		res := runPodium(t, "", nil, "sync", "--config", cfg)
		if res.Exit != 0 {
			t.Fatalf("sync --config exit=%d, want 0\nstderr=%s", res.Exit, res.Stderr)
		}
		assertOverriddenReported(t, res)
		if strings.Contains(res.Stderr, "target collide-ws:") {
			t.Errorf("the overridden copy failed the target:\n%s", res.Stderr)
		}
		assertHigherCopyMaterialized(t, target)
	})

	t.Run("config check", func(t *testing.T) {
		t.Parallel()
		ws := t.TempDir()
		target := filepath.Join(ws, "out")
		cfg := writeWorkspaceTargetConfig(t, ws, reg, target)
		res := runPodium(t, "", nil, "sync", "--config", cfg, "--check")
		if res.Exit != 0 {
			t.Fatalf("sync --config --check exit=%d, want 0\nstderr=%s", res.Exit, res.Stderr)
		}
		assertOverriddenReported(t, res)
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Errorf("--check wrote the target (stat err=%v)", err)
		}
	})

	t.Run("check without config", func(t *testing.T) {
		t.Parallel()
		ws := t.TempDir()
		writeWorkspaceConfig(t, ws, "defaults:\n  registry: "+reg+"\n")
		res := runPodium(t, ws, withIsolatedHome(nil, t.TempDir()), "sync", "--check")
		if res.Exit != 0 {
			t.Fatalf("sync --check exit=%d, want 0\nstderr=%s", res.Exit, res.Stderr)
		}
		if strings.Contains(res.Stderr, "overridden:") {
			t.Errorf("sync --check composed the layers and reported an overridden copy:\n%s", res.Stderr)
		}
	})

	t.Run("watch", func(t *testing.T) {
		t.Parallel()
		target := t.TempDir()
		w := startWatch(t, reg, target, "none")
		// Wait on the overridden line rather than the materialized file: the
		// file exists before the watcher emits the cycle's event.
		if !pollLog(w, overriddenLine, 10*time.Second) {
			t.Fatalf("watch did not report the overridden copy\nlog:\n%s", w.log())
		}
		if code := w.stop(t); code != 0 {
			t.Errorf("watch exit=%d on SIGINT after an overridden copy, want 0\nlog:\n%s", code, w.log())
		}
	})

	t.Run("override add", func(t *testing.T) {
		t.Parallel()
		target := t.TempDir()
		// Scope the first sync to shared/note so shared/other is outside the
		// materialized set; --add of a materialized ID is a §7.5.5 no-op.
		first := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none", "--include", "shared/note")
		if first.Exit != 0 {
			t.Fatalf("first sync exit=%d, want 0\nstderr=%s", first.Exit, first.Stderr)
		}
		res := runPodium(t, "", nil, "sync", "override", "--target", target, "--add", "shared/other", "--registry", reg, "--harness", "none")
		if res.Exit != 0 {
			t.Fatalf("override exit=%d, want 0\nstdout=%s\nstderr=%s", res.Exit, res.Stdout, res.Stderr)
		}
		assertOverriddenReported(t, res)
		assertHigherCopyMaterialized(t, target)
		lock, err := podsync.ReadLock(target)
		if err != nil || lock == nil {
			t.Fatalf("read lock: %v", err)
		}
		if len(lock.Toggles.Add) != 1 || lock.Toggles.Add[0].ID != "shared/other" {
			t.Errorf("lock toggles.add = %+v, want [shared/other]", lock.Toggles.Add)
		}
	})

	t.Run("override add dry-run", func(t *testing.T) {
		t.Parallel()
		target := t.TempDir()
		first := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none", "--include", "shared/note")
		if first.Exit != 0 {
			t.Fatalf("first sync exit=%d, want 0\nstderr=%s", first.Exit, first.Stderr)
		}
		res := runPodium(t, "", nil, "sync", "override", "--target", target, "--add", "shared/other", "--registry", reg, "--harness", "none", "--dry-run")
		if res.Exit != 0 {
			t.Fatalf("override --dry-run exit=%d, want 0\nstderr=%s", res.Exit, res.Stderr)
		}
		if strings.Contains(res.Stderr, "overridden:") || strings.Contains(res.Stderr, "rejected:") {
			t.Errorf("override --dry-run composed the layers:\n%s", res.Stderr)
		}
	})
}

// writeWorkspaceTargetConfig writes a sync.yaml with one kind: workspace
// target, collide-ws, that materializes registry into target with the none
// harness.
func writeWorkspaceTargetConfig(t *testing.T, ws, registry, target string) string {
	t.Helper()
	return writeWorkspaceConfig(t, ws, ""+
		"defaults:\n"+
		"  registry: "+registry+"\n"+
		"targets:\n"+
		"  - id: collide-ws\n"+
		"    kind: workspace\n"+
		"    harness: none\n"+
		"    target: "+target+"\n")
}

// pollLog reports whether the watch log contains needle within the deadline.
func pollLog(w *watchProc, needle string, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if strings.Contains(w.log(), needle) {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// extendsRejectedLine is the standard-error line a filesystem-source sync
// prints for the refused team-layer/team/notify.
const extendsRejectedLine = "rejected: team/notify (" + layer.InvalidArtifactCode + "): " + layer.ExtendsRemovedReason

// extendsSyncRegistry writes a two-layer filesystem registry in which
// team-layer's hook team/notify declares extends: core/notify and omits the
// hook_action it once inherited, beside base-layer's core/notify and
// shared/other. The filesystem source runs no lint, so the hook reaches the
// §4.6 no-inheritance rule.
func extendsSyncRegistry(t *testing.T) string {
	t.Helper()
	hook := func(desc, extra string) string {
		return "---\ntype: hook\nversion: 1.0.0\ndescription: " + desc + "\nhook_event: stop\n" + extra + "---\n\nbody\n"
	}
	return writeRegistry(t, map[string]string{
		".registry-config":                    solofsRegistryConfig("base-layer", "team-layer"),
		"base-layer/core/notify/ARTIFACT.md":  hook("base", "hook_action: ./notify.sh\n"),
		"base-layer/shared/other/ARTIFACT.md": agentArtifact("other"),
		"team-layer/team/notify/ARTIFACT.md":  hook("team", "extends: core/notify\n"),
	})
}

// assertExtendsRefusedOnly checks that target holds core/notify and
// shared/other and does not hold the refused team/notify.
func assertExtendsRefusedOnly(t *testing.T, target string) {
	t.Helper()
	mustExist(t, filepath.Join(target, "core", "notify", "ARTIFACT.md"))
	mustExist(t, filepath.Join(target, "shared", "other", "ARTIFACT.md"))
	if _, err := os.Stat(filepath.Join(target, "team", "notify")); !os.IsNotExist(err) {
		t.Errorf("the refused team/notify reached the target (stat err=%v)", err)
	}
}

// A filesystem-source sync refuses an ARTIFACT.md that declares extends:,
// reports it on standard error with ingest.invalid_artifact and the
// no-inheritance reason, materializes the rest, and exits 1.
//
// Spec: §4.6, §13.11.3
func TestFilesystemSync_ExtendsDeclarationDropsArtifact(t *testing.T) {
	t.Parallel()
	reg := extendsSyncRegistry(t)

	t.Run("one-shot", func(t *testing.T) {
		t.Parallel()
		target := t.TempDir()
		res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none")
		if res.Exit != 1 {
			t.Fatalf("sync exit=%d, want 1\nstderr=%s", res.Exit, res.Stderr)
		}
		cliContains(t, res.Stderr, extendsRejectedLine, "the refused team/notify")
		assertExtendsRefusedOnly(t, target)
		lock := readFile(t, filepath.Join(target, ".podium", "sync.lock"))
		if strings.Contains(lock, "team/notify") {
			t.Errorf("lock records the refused team/notify:\n%s", lock)
		}
		for _, want := range []string{"core/notify", "shared/other"} {
			if !strings.Contains(lock, want) {
				t.Errorf("lock missing %q:\n%s", want, lock)
			}
		}
	})

	t.Run("dry-run", func(t *testing.T) {
		t.Parallel()
		target := t.TempDir()
		res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none", "--dry-run")
		if res.Exit != 1 {
			t.Fatalf("sync --dry-run exit=%d, want 1\nstderr=%s", res.Exit, res.Stderr)
		}
		cliContains(t, res.Stderr, extendsRejectedLine, "the refused team/notify")
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Errorf("--dry-run wrote into the target: %v", entries)
		}
	})

	// The --config arm returns errDropped for the target, so the refusal fails
	// the target run.
	t.Run("config workspace target", func(t *testing.T) {
		t.Parallel()
		ws := t.TempDir()
		target := filepath.Join(ws, "out")
		cfg := writeWorkspaceTargetConfig(t, ws, reg, target)
		res := runPodium(t, "", nil, "sync", "--config", cfg)
		if res.Exit != 1 {
			t.Fatalf("sync --config exit=%d, want 1\nstderr=%s", res.Exit, res.Stderr)
		}
		cliContains(t, res.Stderr, extendsRejectedLine, "the refused team/notify")
		if !strings.Contains(res.Stderr, "target collide-ws:") {
			t.Errorf("stderr missing the target failure line:\n%s", res.Stderr)
		}
		assertExtendsRefusedOnly(t, target)
	})
}

// removedTypeSyncRegistry writes a filesystem registry that holds a command
// team/standup and a context team/glossary beside the agent shared/other.
// The filesystem source runs no lint, so both reach the §4.1 removed-type
// rule.
func removedTypeSyncRegistry(t *testing.T) string {
	t.Helper()
	return writeRegistry(t, map[string]string{
		"shared/other/ARTIFACT.md":  agentArtifact("other"),
		"team/standup/ARTIFACT.md":  removedTypeArtifact("command", "standup command"),
		"team/glossary/ARTIFACT.md": removedTypeArtifact("context", "glossary context"),
	})
}

// assertRemovedTypeRejected checks that stderr names exactly the command and
// the context of removedTypeSyncRegistry as refused.
func assertRemovedTypeRejected(t *testing.T, stderr string) {
	t.Helper()
	assertRejectedLines(t, stderr,
		typeRemovedRejected("team/standup", "command"),
		typeRemovedRejected("team/glossary", "context"))
}

// assertRemovedTypeRefusedOnly checks that target holds shared/other and
// neither refused artifact.
func assertRemovedTypeRefusedOnly(t *testing.T, target string) {
	t.Helper()
	mustExist(t, filepath.Join(target, "shared", "other", "ARTIFACT.md"))
	mustNotExist(t, filepath.Join(target, "team", "standup"))
	mustNotExist(t, filepath.Join(target, "team", "glossary"))
}

// A filesystem-source sync refuses an ARTIFACT.md whose type §4.1 removed,
// reports it on standard error with ingest.invalid_artifact and the
// removed-type reason, materializes the rest, and exits 1.
//
// Spec: §4.1, §13.11.3
func TestFilesystemSync_RemovedTypeDropsArtifact(t *testing.T) {
	t.Parallel()
	reg := removedTypeSyncRegistry(t)

	t.Run("one-shot", func(t *testing.T) {
		t.Parallel()
		target := t.TempDir()
		res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none")
		if res.Exit != 1 {
			t.Fatalf("sync exit=%d, want 1\nstderr=%s", res.Exit, res.Stderr)
		}
		assertRemovedTypeRejected(t, res.Stderr)
		assertRemovedTypeRefusedOnly(t, target)
		lock := readFile(t, filepath.Join(target, ".podium", "sync.lock"))
		for _, refused := range []string{"team/standup", "team/glossary"} {
			if strings.Contains(lock, refused) {
				t.Errorf("lock records the refused %s:\n%s", refused, lock)
			}
		}
		if !strings.Contains(lock, "shared/other") {
			t.Errorf("lock missing shared/other:\n%s", lock)
		}
	})

	t.Run("dry-run", func(t *testing.T) {
		t.Parallel()
		target := t.TempDir()
		res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none", "--dry-run")
		if res.Exit != 1 {
			t.Fatalf("sync --dry-run exit=%d, want 1\nstderr=%s", res.Exit, res.Stderr)
		}
		assertRemovedTypeRejected(t, res.Stderr)
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Errorf("--dry-run wrote into the target: %v", entries)
		}
	})

	t.Run("config workspace target", func(t *testing.T) {
		t.Parallel()
		ws := t.TempDir()
		target := filepath.Join(ws, "out")
		cfg := writeWorkspaceTargetConfig(t, ws, reg, target)
		res := runPodium(t, "", nil, "sync", "--config", cfg)
		if res.Exit != 1 {
			t.Fatalf("sync --config exit=%d, want 1\nstderr=%s", res.Exit, res.Stderr)
		}
		assertRemovedTypeRejected(t, res.Stderr)
		if !strings.Contains(res.Stderr, "target collide-ws:") {
			t.Errorf("stderr missing the target failure line:\n%s", res.Stderr)
		}
		assertRemovedTypeRefusedOnly(t, target)
	})
}

// A filesystem-source sync runs no lint, and a metadata.invocation value
// other than any or user resolves to any on every reader, so claude-code
// writes the skill with no user-only control. podium lint over the same
// layer exits 0 and reports the ignored value as a warning.
//
// Spec: §4.3.4, §6.7, §13.11.3
func TestFilesystemSync_InvalidInvocationResolvesToAny(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"tools/standup/SKILL.md": "---\nname: standup\ndescription: Format a daily standup update.\nmetadata:\n  version: \"1.0.0\"\n  invocation: User\n---\n\n$ARGUMENTS\n",
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "claude-code")
	cliWantExit(t, res, 0, "sync over an invalid invocation value")
	skill := readFile(t, filepath.Join(target, ".claude", "skills", "standup", "SKILL.md"))
	cliNotContains(t, skill, "disable-model-invocation", "the user-only control")

	lint := runPodium(t, "", nil, "lint", "--registry", reg)
	cliWantExit(t, lint, 0, "lint over an invalid invocation value")
	var warned bool
	for _, line := range strings.Split(lint.Stdout, "\n") {
		if strings.Contains(line, "[warning] tools/standup:") &&
			strings.Contains(line, `metadata.invocation "User" is ignored`) &&
			strings.Contains(line, "(lint.skill_metadata_field_ignored)") {
			warned = true
		}
	}
	if !warned {
		t.Errorf("lint stdout missing the metadata.invocation warning:\n%s", lint.Stdout)
	}
	cliNotContains(t, lint.Stdout, "[error]", "an error diagnostic")
}

// A user-invoked skill whose bundled agents/openai.yaml is a YAML sequence
// does not fail a codex sync: the adapter replaces the file with the minimal
// policy file and the sibling skill still materializes.
//
// Spec: §6.7
func TestFilesystemSync_CodexMalformedOpenAIYAML(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"tools/deploy/SKILL.md":           userInvokedSkill("deploy", "Deploy the current branch.", "$ARGUMENTS\n"),
		"tools/deploy/agents/openai.yaml": "- not\n- a mapping\n",
		"tools/greet/SKILL.md":            skillBody("greet"),
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "codex")
	cliWantExit(t, res, 0, "codex sync over a malformed agents/openai.yaml")
	mustExist(t, filepath.Join(target, ".agents", "skills", "greet", "SKILL.md"))
	const minimal = "policy:\n  allow_implicit_invocation: false\n"
	if got := readFile(t, filepath.Join(target, ".agents", "skills", "deploy", "agents", "openai.yaml")); got != minimal {
		t.Errorf("agents/openai.yaml = %q, want the minimal policy file %q", got, minimal)
	}
}

// DOMAIN.md files at layer root are not treated as artifacts.
func TestFilesystemSync_DomainMDInLayerNotTreatedAsArtifact(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config":              solofsMultiLayerConfig,
		"team-shared/DOMAIN.md":         "---\ntitle: Finance\n---\n\nFinance domain.\n",
		"team-shared/notes/ARTIFACT.md": agentArtifact("notes"),
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	mustExist(t, filepath.Join(target, "notes", "ARTIFACT.md"))
	// DOMAIN.md should not appear as an artifact output at the target root.
	if _, err := os.Stat(filepath.Join(target, "DOMAIN.md")); err == nil {
		t.Errorf("DOMAIN.md appeared directly in target as an artifact")
	}
}

// DOMAIN.md at multi_layer root top level triggers ErrLayerPathAmbiguous.
func TestFilesystemSync_TopLevelDomainMDAmbiguous(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config": solofsMultiLayerConfig,
		"DOMAIN.md":        "---\ntitle: Root\n---\n\nRoot domain.\n",
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target)
	if res.Exit == 0 {
		t.Fatalf("expected non-zero exit for DOMAIN.md at multi_layer root, got 0")
	}
	// spec: §13.10 — the surfaced startup/sync error names the
	// documented config.layer_path_ambiguous code and the conflicting file.
	if !strings.Contains(res.Stderr, "config.layer_path_ambiguous") {
		t.Errorf("stderr missing 'config.layer_path_ambiguous': %q", res.Stderr)
	}
	if !strings.Contains(res.Stderr, "DOMAIN.md") {
		t.Errorf("stderr does not name the conflicting manifest: %q", res.Stderr)
	}
}

func TestFilesystemSync_SyncDryRunJSONStructured(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/note/ARTIFACT.md": agentArtifact("note"),
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--dry-run", "--json")
	if res.Exit != 0 {
		t.Fatalf("dry-run --json exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	var env map[string]any
	if err := json.Unmarshal([]byte(res.Stdout), &env); err != nil {
		t.Fatalf("stdout not valid JSON: %v\n%s", err, res.Stdout)
	}
	if _, ok := env["artifacts"]; !ok {
		t.Errorf("JSON envelope missing 'artifacts': %v", env)
	}
}

// Visibility declarations are recorded but not enforced in filesystem mode.
func TestFilesystemSync_VisibilityNotEnforced(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/private-note/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: private note\nsensitivity: high\n---\n\nPrivate body.\n",
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	mustExist(t, filepath.Join(target, "shared", "private-note", "ARTIFACT.md"))
}

// sync.yaml relative registry path resolves against the workspace directory.
func TestFilesystemSync_RelativeRegistryPathResolved(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	// Create the registry inside the workspace directory.
	regDir := filepath.Join(ws, "my-registry")
	if err := os.MkdirAll(filepath.Join(regDir, "shared", "note"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(regDir, "shared", "note", "ARTIFACT.md"), []byte(agentArtifact("note")), 0o644); err != nil {
		t.Fatalf("write ARTIFACT.md: %v", err)
	}
	// Write sync.yaml with a relative path.
	solofsWriteSyncYAML(t, ws, "defaults:\n  registry: ./my-registry\n")
	target := t.TempDir()
	res := runPodium(t, ws, []string{"PODIUM_REGISTRY="}, "sync", "--target", target)
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	mustExist(t, filepath.Join(target, "shared", "note", "ARTIFACT.md"))
}

// Git history serves as the audit trail; no Podium-side audit stream in filesystem mode.
func TestFilesystemSync_NoAuditLogInFilesystemMode(t *testing.T) {
	t.Parallel()
	if _, ok := runExternal(t, t.TempDir(), 10*time.Second, "git", "version"); !ok {
		t.Skip("git not installed")
	}
	gitReg := t.TempDir()
	if r, _ := runExternal(t, gitReg, 10*time.Second, "git", "init"); r.Exit != 0 {
		t.Fatalf("git init exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	solofsWriteFile(t, filepath.Join(gitReg, ".registry-config"), solofsMultiLayerConfig)
	solofsWriteFile(t, filepath.Join(gitReg, "shared", "note", "ARTIFACT.md"), agentArtifact("note"))
	runExternal(t, gitReg, 10*time.Second, "git", "-c", "user.email=alice@acme.com", "-c", "user.name=alice", "add", ".")
	runExternal(t, gitReg, 10*time.Second, "git", "-c", "user.email=alice@acme.com", "-c", "user.name=alice", "commit", "-m", "initial")

	// Modify and commit again.
	solofsWriteFile(t, filepath.Join(gitReg, "shared", "note", "ARTIFACT.md"), agentArtifact("note-v2"))
	runExternal(t, gitReg, 10*time.Second, "git", "-c", "user.email=alice@acme.com", "-c", "user.name=alice", "add", ".")
	runExternal(t, gitReg, 10*time.Second, "git", "-c", "user.email=alice@acme.com", "-c", "user.name=alice", "commit", "-m", "update note")

	// Git log should show two commits.
	logRes, _ := runExternal(t, gitReg, 10*time.Second, "git", "log", "--oneline")
	lines := strings.Split(strings.TrimSpace(logRes.Stdout), "\n")
	if len(lines) < 2 {
		t.Errorf("git log shows fewer than 2 commits: %q", logRes.Stdout)
	}

	// podium sync must not produce any audit log.
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", gitReg, "--target", target, "--harness", "none")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	// No audit log under target or gitReg.
	for _, root := range []string{target, gitReg} {
		_ = filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
			if err != nil {
				return nil
			}
			if strings.Contains(fi.Name(), "audit") && !strings.HasPrefix(fi.Name(), ".") {
				t.Errorf("unexpected audit file found: %s", p)
			}
			return nil
		})
	}
}

// Freeze windows and signing enforcement are unavailable in filesystem mode:
// podium sync succeeds without requiring a signature or checking a freeze window.
func TestFilesystemSync_NoFreezeOrSigningEnforcement(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/note/ARTIFACT.md": agentArtifact("note"),
	})
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "none")
	if res.Exit != 0 {
		t.Fatalf("sync blocked by signing/freeze enforcement (exit=%d stderr=%s)", res.Exit, res.Stderr)
	}
	mustExist(t, filepath.Join(target, "shared", "note", "ARTIFACT.md"))

	// podium verify --content-hash with --provider noop operates locally;
	// it does not query a server or check a freeze window.
	verRes := runPodium(t, "", nil, "verify",
		"--content-hash", "sha256:0000000000000000000000000000000000000000000000000000000000000000",
		"--signature", "noop:sha256:0000000000000000000000000000000000000000000000000000000000000000",
		"--provider", "noop",
	)
	// Either succeeds or fails locally; what matters is that it does not error
	// with a server-required message.
	if strings.Contains(verRes.Stderr, "registry is required") || strings.Contains(verRes.Stderr, "freeze") {
		t.Errorf("verify unexpectedly required a server or freeze check: %q", verRes.Stderr)
	}
}

// podium-mcp cannot be used against a filesystem registry path.
func TestFilesystemSync_MCPFailsAgainstFilesystemRegistry(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/note/ARTIFACT.md": agentArtifact("note"),
	})
	mcpEnv := []string{
		"PODIUM_REGISTRY=" + reg,
		"PODIUM_CACHE_DIR=" + t.TempDir(),
	}
	initParams := map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "test", "version": "1"},
	}
	res := mcpExec(t, mcpEnv,
		rpcReq{ID: 1, Method: "initialize", Params: initParams},
		toolCall(2, "load_domain", map[string]any{"id": "shared"}),
	)
	// The MCP server speaks HTTP and rejects a filesystem-source registry at
	// startup (config.filesystem_registry_unsupported, §6.1 / §7.5.2), exiting
	// before it answers any request.
	if !strings.Contains(res.Stderr, "filesystem") {
		t.Errorf("expected a filesystem-source rejection at startup; stderr=%q stdout=%q", res.Stderr, res.Stdout)
	}
}

// podium sync output is bit-identical between a filesystem source and a
// standalone server pointed at the same registry. The server-source path
// reads the effective view over HTTP and runs the same harness adapter and
// materialization writer, so the on-disk result matches the filesystem source
// byte for byte.
//
// spec: §2.2, §7.5
func TestFilesystemSync_BitIdenticalFilesystemVsServer(t *testing.T) {
	t.Parallel()
	registry := writeRegistry(t, map[string]string{
		".registry-config":          "multi_layer: true\n",
		"team/glossary/ARTIFACT.md": agentArtifact("glossary"),
		"team/policy/ARTIFACT.md":   agentArtifact("policy"),
	})

	fsTarget := t.TempDir()
	resFS := runPodium(t, "", nil, "sync",
		"--registry", registry, "--target", fsTarget, "--harness", "none")
	if resFS.Exit != 0 {
		t.Fatalf("filesystem sync exit=%d\nstderr: %s", resFS.Exit, resFS.Stderr)
	}

	srv := startServer(t, registry)
	serverTarget := t.TempDir()
	resSrv := runPodium(t, "", srvSyncEnv(srv), "sync",
		"--registry", srv.BaseURL, "--target", serverTarget, "--harness", "none")
	if resSrv.Exit != 0 {
		t.Fatalf("server-source sync exit=%d\nstderr: %s", resSrv.Exit, resSrv.Stderr)
	}

	fsFiles := materializedFiles(t, fsTarget)
	srvFiles := materializedFiles(t, serverTarget)
	if len(fsFiles) == 0 {
		t.Fatal("filesystem sync materialized nothing")
	}
	for path, fsContent := range fsFiles {
		srvContent, ok := srvFiles[path]
		if !ok {
			t.Errorf("server sync missing %s that filesystem sync wrote", path)
			continue
		}
		if fsContent != srvContent {
			t.Errorf("content mismatch for %s:\nfs:     %q\nserver: %q", path, fsContent, srvContent)
		}
	}
	for path := range srvFiles {
		if _, ok := fsFiles[path]; !ok {
			t.Errorf("server sync wrote %s that filesystem sync did not", path)
		}
	}
}

// podium sync dispatches on the §7.5.2 registry source: a URL routes to a
// Podium server (server-source materialization), a filesystem path
// routes to local filesystem. A server URL must not be collapsed into a bogus
// filesystem path; pointed at a live server it materializes the effective
// view.
//
// spec: §2.2, §7.5.2
func TestSoloFS_ServerSourceURLMaterializes(t *testing.T) {
	t.Parallel()
	registry := writeRegistry(t, map[string]string{
		".registry-config":                 "multi_layer: true\n",
		"team-shared/glossary/ARTIFACT.md": agentArtifact("glossary"),
	})
	srv := startServer(t, registry)
	target := t.TempDir()
	res := runPodium(t, "", srvSyncEnv(srv), "sync",
		"--registry", srv.BaseURL, "--target", target, "--harness", "none")
	if res.Exit != 0 {
		t.Fatalf("server-source sync exit=%d\nstderr: %s", res.Exit, res.Stderr)
	}
	// The pre-fix bug collapsed the URL into a bogus filesystem path.
	if strings.Contains(res.Stderr, "registry path does not exist") {
		t.Errorf("stderr leaked the mangled filesystem error:\n%s", res.Stderr)
	}
	// In multi-layer mode the leading path segment is the layer, so the
	// canonical id is "glossary" and materializes at <target>/glossary/.
	if _, err := os.Stat(filepath.Join(target, "glossary", "ARTIFACT.md")); err != nil {
		t.Errorf("server-source sync did not materialize glossary/ARTIFACT.md: %v", err)
	}
}

// materializedFiles returns a path->content map of every file under root,
// keyed by the slash-separated path relative to root, excluding sync state.
func materializedFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, ".podium/") {
			return nil // per-target sync.lock and state are not materialized output
		}
		out[rel] = readFile(t, path)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return out
}
