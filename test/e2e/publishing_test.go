package e2e

// End-to-end tests for docs/deployment/content/publishing.md (D-marketplace-sync).
//
// These tests drive the compiled podium binary through `podium sync --config`
// (§7.5.2, §7.8) against a sync.yaml carrying a `kind: marketplace` target. A
// marketplace target renders the multi-harness marketplace repository into the
// target working directory and runs the target's prepare/publish workflow into a
// local git remote (a bare repo on disk) through real git argv commands. They
// assert the rendered repository layout (the vendor manifests at their fixed root
// locations, the per-harness <subtree>/<plugin>/ content, and the Codex plugin
// subtree carrying the .codex-plugin/plugin.json and .mcp.json per the §7.8
// emitter prose), the once-per-plugin manifest entry for a multi-artifact plugin,
// idempotent re-render (a second run against the unchanged catalog yields no
// second commit), --dry-run printing the substituted commands while writing
// nothing to the remote, --check --config validating a mixed config without
// writing any target tree or lock, a `kind: workspace` target with a workflow
// running its prepare/publish commands around the materialization, a marketplace
// target against a server-source registry passing the resolved credential so the
// restricted effective view is rendered, a harness set naming opencode or
// none exiting non-zero with config.invalid, and a colliding filesystem
// registry (§13.11.3): a marketplace or workspace target drops the
// higher-precedence copy, prints the rejected line, runs its publish phase on
// the output without the dropped copy, and then counts as failed, while
// --check renders nothing for a marketplace target and reports no drop.
//
// The git interaction is configuration: the workflow's clone/add/commit/push are
// operator-authored argv commands, so the test asserts the observable result in
// the remote rather than any embedded git in Podium.

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/pkg/layer"
)

// ---- fixtures ---------------------------------------------------------------

// pubSkillArtifact is a minimal type:skill ARTIFACT.md; the agentskills.io
// name/description live in the sibling SKILL.md.
const pubSkillArtifact = "---\ntype: skill\nversion: 1.0.0\n---\n\n<!-- body in SKILL.md -->\n"

// pubSkillBody returns the SKILL.md for a skill whose leaf directory is name.
func pubSkillBody(name string) string {
	return "---\nname: " + name + "\ndescription: The " + name + " skill for publishing tests. Use when the user needs " + name + ".\n---\n\n" + name + " body.\n"
}

// pubAgentArtifact returns a type:agent ARTIFACT.md.
func pubAgentArtifact(desc string) string {
	return "---\ntype: agent\nversion: 1.0.0\ndescription: " + desc + "\n---\n\nAgent body.\n"
}

// pubMCPArtifact returns a type:mcp-server ARTIFACT.md.
func pubMCPArtifact(name string) string {
	return "---\ntype: mcp-server\nname: " + name + "\nversion: 1.0.0\ndescription: The " + name + " MCP server.\nserver_identifier: npx:@acme/" + name + "\n---\n\nbody\n"
}

// writePublishRegistry stages a multi-layer filesystem registry holding a
// finance domain (an agent, a skill, and an mcp-server, the three artifacts of
// finance-pack) plus a separate routing skill. The leading layer directory is
// stripped from the canonical ID, so team-finance/finance/ap/pay-invoice has the
// canonical ID finance/ap/pay-invoice.
func writePublishRegistry(t *testing.T) string {
	t.Helper()
	reg := t.TempDir()
	testharness.WriteTree(t, reg,
		testharness.WriteTreeOption{Path: ".registry-config", Content: "multi_layer: true\n"},
		// finance-pack: three artifacts under finance/.
		testharness.WriteTreeOption{Path: "team-finance/finance/ap/pay-invoice/ARTIFACT.md", Content: pubAgentArtifact("Pay an approved invoice.")},
		testharness.WriteTreeOption{Path: "team-finance/finance/close/run-variance/ARTIFACT.md", Content: pubSkillArtifact},
		testharness.WriteTreeOption{Path: "team-finance/finance/close/run-variance/SKILL.md", Content: pubSkillBody("run-variance")},
		testharness.WriteTreeOption{Path: "team-finance/finance/data/warehouse/ARTIFACT.md", Content: pubMCPArtifact("warehouse")},
		// A second, single-artifact plugin.
		testharness.WriteTreeOption{Path: "team-shared/payment-helpers/routing-validator/ARTIFACT.md", Content: pubSkillArtifact},
		testharness.WriteTreeOption{Path: "team-shared/payment-helpers/routing-validator/SKILL.md", Content: pubSkillBody("routing-validator")},
	)
	return reg
}

// gitCmd runs a git command in dir with the pinned identity and config
// isolation, under a hard deadline. It is the test's own git runner so the
// commit author and the global/system config never depend on the host.
func gitCmd(t *testing.T, dir string, args ...string) cliResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), gitEnv()...)
	cmd.Stdin = bytes.NewReader(nil)
	var so, se bytes.Buffer
	cmd.Stdout = &so
	cmd.Stderr = &se
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		t.Fatalf("git %s timed out\nstderr:\n%s", strings.Join(args, " "), se.String())
	}
	res := cliResult{Stdout: so.String(), Stderr: se.String()}
	if ee, ok := err.(*exec.ExitError); ok {
		res.Exit = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("git %s: %v\nstderr:\n%s", strings.Join(args, " "), err, se.String())
	}
	return res
}

// bareRemote initializes a bare git repository on disk seeded with one commit on
// a main branch and returns its path. A bare repo is the local stand-in for the
// git remote the workflow clones and pushes. The seed commit is required because
// the prepare workflow clones `--branch main`, which fails on an unborn branch:
// a real marketplace repository already exists with at least a README before the
// first publish.
func bareRemote(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if r := gitCmd(t, dir, "init", "--bare", "--initial-branch=main", dir); r.Exit != 0 {
		t.Fatalf("git init --bare exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	// Seed the remote with an initial commit on main so the prepare clone of
	// `--branch main` resolves.
	seed := t.TempDir()
	if r := gitCmd(t, seed, "clone", dir, seed); r.Exit != 0 {
		t.Fatalf("clone for seed: exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("# marketplace\n"), 0o644); err != nil {
		t.Fatalf("write seed README: %v", err)
	}
	if r := gitCmd(t, seed, "checkout", "-B", "main"); r.Exit != 0 {
		t.Fatalf("seed checkout main: exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	if r := gitCmd(t, seed, "add", "-A"); r.Exit != 0 {
		t.Fatalf("seed add: exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	if r := gitCmd(t, seed, "commit", "-m", "seed"); r.Exit != 0 {
		t.Fatalf("seed commit: exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	if r := gitCmd(t, seed, "push", "origin", "main"); r.Exit != 0 {
		t.Fatalf("seed push: exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	return dir
}

// gitEnv returns the env entries that pin a git identity and disable any system
// or global git config so a CI runner with no ~/.gitconfig can still commit. The
// workflow inherits these from the podium process environment.
func gitEnv() []string {
	return []string{
		"GIT_AUTHOR_NAME=podium-bot",
		"GIT_AUTHOR_EMAIL=podium-bot@acme.com",
		"GIT_COMMITTER_NAME=podium-bot",
		"GIT_COMMITTER_EMAIL=podium-bot@acme.com",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_SYSTEM=/dev/null",
	}
}

// writeSyncConfigMarketplace writes a sync.yaml under <workspace>/.podium/ that
// declares one `kind: marketplace` target. registry is a filesystem path or a
// server URL, and remote is the bare repo the workflow clones, commits to, and
// pushes. The render and the workflow operate in the configured target:
// directory (Decision 4 / §7.5.2), which persists across runs, so the prepare
// phase clones it on a first run and refreshes it on a re-run: it clones into
// $PODIUM_WORKDIR when the directory holds no git checkout, otherwise it fetches
// and hard-resets to the remote branch. The publish phase adds, commits (skipped
// when the render produced no diff), and pushes. The function returns the config
// path.
func writeSyncConfigMarketplace(t *testing.T, workspace, registry, remote, harnesses string) string {
	t.Helper()
	dir := filepath.Join(workspace, ".podium")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir .podium: %v", err)
	}
	path := filepath.Join(dir, "sync.yaml")
	workdir := filepath.Join(workspace, "build", "acme-agents")
	// An idempotent prepare for a persistent target: clone on a first run, fetch
	// and reset on a re-run. Written as one sh: command so the conditional stays
	// in the operator's shell rather than in Podium.
	prepare := `if [ -d "$PODIUM_WORKDIR/.git" ]; then ` +
		`git -C "$PODIUM_WORKDIR" fetch origin "$PODIUM_GIT_BRANCH" && ` +
		`git -C "$PODIUM_WORKDIR" reset --hard "origin/$PODIUM_GIT_BRANCH"; ` +
		`else ` +
		`git clone --branch "$PODIUM_GIT_BRANCH" "$PODIUM_GIT_REMOTE" "$PODIUM_WORKDIR"; ` +
		`fi`
	body := "" +
		"defaults:\n" +
		"  registry: " + registry + "\n" +
		"  identity: publisher@acme.com\n" +
		"targets:\n" +
		"  - id: acme-agents\n" +
		"    kind: marketplace\n" +
		"    target: " + workdir + "\n" +
		"    git:\n" +
		"      remote: " + remote + "\n" +
		"      branch: main\n" +
		"    harnesses: [" + harnesses + "]\n" +
		"    commit_message: \"Sync Podium catalog ({{.ChangedCount}} changes)\"\n" +
		"    plugins:\n" +
		"      - name: finance-pack\n" +
		"        include: [\"finance/**\"]\n" +
		"      - name: helpers\n" +
		"        include: [\"payment-helpers/**\"]\n" +
		"    workflow:\n" +
		"      prepare:\n" +
		"        - sh: " + strconv.Quote(prepare) + "\n" +
		"      publish:\n" +
		"        - run: [\"git\", \"-C\", \"$PODIUM_WORKDIR\", \"add\", \"-A\"]\n" +
		"        - run: [\"git\", \"-C\", \"$PODIUM_WORKDIR\", \"commit\", \"-m\", \"$PODIUM_COMMIT_MESSAGE\"]\n" +
		"          skip_if_no_changes: true\n" +
		"        - run: [\"git\", \"-C\", \"$PODIUM_WORKDIR\", \"push\", \"origin\", \"$PODIUM_GIT_BRANCH\"]\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write sync.yaml: %v", err)
	}
	return path
}

// requireGit skips the test when git is not on PATH.
func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
}

// remoteCommitCount returns the number of commits on the remote's main branch by
// cloning it and counting. A bare repo cannot run `git log` against a worktree,
// so the helper clones into a temp dir first.
func remoteCommitCount(t *testing.T, remote string) int {
	t.Helper()
	clone := t.TempDir()
	if r := gitCmd(t, clone, "clone", remote, clone); r.Exit != 0 {
		// An empty bare repo has no commits; clone of an unborn branch still
		// succeeds, so a non-zero here is a real failure.
		t.Fatalf("clone remote for count: exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	r := gitCmd(t, clone, "rev-list", "--count", "HEAD")
	if r.Exit != 0 {
		// No commits yet: rev-list fails on an unborn HEAD.
		return 0
	}
	return atoiTrim(t, r.Stdout)
}

// remoteTree clones the remote's main branch and returns every committed file
// keyed by its slash-separated path relative to the worktree, excluding the .git
// directory and the .podium/ sync state. The workflow's `git add -A` commits the
// per-target sync lock and change summary under .podium/; the filter drops them
// so the layout assertions compare only the rendered marketplace tree.
func remoteTree(t *testing.T, remote string) map[string]string {
	t.Helper()
	clone := t.TempDir()
	if r := gitCmd(t, clone, "clone", remote, clone); r.Exit != 0 {
		t.Fatalf("clone remote: exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	out := map[string]string{}
	err := filepath.WalkDir(clone, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(clone, p)
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, ".podium/") {
			return nil
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		out[rel] = string(b)
		return nil
	})
	if err != nil {
		t.Fatalf("walk clone: %v", err)
	}
	return out
}

func atoiTrim(t *testing.T, s string) int {
	t.Helper()
	s = strings.TrimSpace(s)
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			t.Fatalf("non-numeric rev-list count %q", s)
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// ---- tests ------------------------------------------------------------------

// A full `podium sync --config` run against a kind: marketplace target renders
// the three-harness marketplace into a local bare remote: prepare clones it,
// Podium renders the tree into the target working directory, and publish adds,
// commits, and pushes. The pushed repository carries each format's manifest at
// its fixed root location and the per-harness, per-plugin content, including the
// Codex plugin subtree's .codex-plugin/plugin.json and .mcp.json (§7.8 emitter
// prose).
func TestPublishing_MarketplaceTargetRendersAndPushes(t *testing.T) {
	t.Parallel()
	requireGit(t)
	reg := writePublishRegistry(t)
	remote := bareRemote(t)
	base := remoteCommitCount(t, remote)
	ws := t.TempDir()
	cfg := writeSyncConfigMarketplace(t, ws, reg, remote, "claude-code, codex, cursor")

	res := runPodium(t, "", gitEnv(), "sync", "--config", cfg)
	if res.Exit != 0 {
		t.Fatalf("sync --config exit=%d\nstdout=%s\nstderr=%s", res.Exit, res.Stdout, res.Stderr)
	}

	if n := remoteCommitCount(t, remote); n != base+1 {
		t.Fatalf("remote commit count = %d, want %d (one publish commit) after first sync", n, base+1)
	}

	// Decision 4 / §7.5.2: the render and the workflow checkout land in the
	// configured target: directory (<ws>/build/acme-agents) rather than an
	// allocated temp directory. The directory survives the run (the operator owns
	// it), and it carries the rendered marketplace manifest the workflow committed.
	targetDir := filepath.Join(ws, "build", "acme-agents")
	if _, err := os.Stat(filepath.Join(targetDir, ".claude-plugin", "marketplace.json")); err != nil {
		t.Errorf("rendered tree did not land in the configured target: dir %s: %v", targetDir, err)
	}

	tree := remoteTree(t, remote)
	for _, want := range []string{
		// Vendor manifests at fixed root locations.
		".claude-plugin/marketplace.json",
		".agents/plugins/marketplace.json",
		".cursor-plugin/marketplace.json",
		// finance-pack per-harness, per-plugin content.
		"claude/finance-pack/.claude-plugin/plugin.json",
		"claude/finance-pack/agents/pay-invoice.md",
		"claude/finance-pack/skills/run-variance/SKILL.md",
		"claude/finance-pack/.mcp.json",
		"codex/finance-pack/.codex-plugin/plugin.json",
		"codex/finance-pack/skills/run-variance/SKILL.md",
		"codex/finance-pack/.mcp.json",
		"cursor/finance-pack/.cursor-plugin/plugin.json",
		"cursor/finance-pack/skills/run-variance/SKILL.md",
		// helpers (single-artifact plugin) content.
		"claude/helpers/skills/routing-validator/SKILL.md",
	} {
		if _, ok := tree[want]; !ok {
			t.Errorf("missing %q in pushed tree; got:\n%s", want, pubTreeKeys(tree))
		}
	}

	// The Codex per-plugin manifest is valid JSON carrying the plugin name, and
	// the §7.8 emitter component set omits .app.json, so the subtree must not
	// carry one.
	assertJSONField(t, tree["codex/finance-pack/.codex-plugin/plugin.json"], "name", "finance-pack")
	for p := range tree {
		if strings.HasSuffix(p, ".app.json") {
			t.Errorf("pushed tree must not carry a Codex .app.json (omitted from the §7.8 component set), got %q", p)
		}
	}
}

// A multi-artifact plugin (finance-pack carries an agent, a skill, and an
// mcp-server) is listed exactly once in each vendor marketplace manifest, keyed
// by the plugin name (§7.8: one manifest entry per plugin, not per artifact).
func TestPublishing_MultiArtifactPluginListedOnce(t *testing.T) {
	t.Parallel()
	requireGit(t)
	reg := writePublishRegistry(t)
	remote := bareRemote(t)
	ws := t.TempDir()
	cfg := writeSyncConfigMarketplace(t, ws, reg, remote, "claude-code, codex, cursor")

	res := runPodium(t, "", gitEnv(), "sync", "--config", cfg)
	if res.Exit != 0 {
		t.Fatalf("sync --config exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	tree := remoteTree(t, remote)
	for _, manifest := range []string{
		".claude-plugin/marketplace.json",
		".agents/plugins/marketplace.json",
		".cursor-plugin/marketplace.json",
	} {
		assertPluginCount(t, manifest, tree[manifest], "acme-agents", "finance-pack", 1)
	}
}

// A second `podium sync --config` against the unchanged catalog produces no diff
// against the checkout, so skip_if_no_changes suppresses the commit and the
// remote keeps exactly one commit (§7.8 reconciliation / idempotent re-render).
func TestPublishing_IdempotentReRenderSkipsCommit(t *testing.T) {
	t.Parallel()
	requireGit(t)
	reg := writePublishRegistry(t)
	remote := bareRemote(t)
	base := remoteCommitCount(t, remote)
	ws := t.TempDir()
	cfg := writeSyncConfigMarketplace(t, ws, reg, remote, "claude-code, codex")

	if r := runPodium(t, "", gitEnv(), "sync", "--config", cfg); r.Exit != 0 {
		t.Fatalf("first sync exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	afterFirst := remoteCommitCount(t, remote)
	if afterFirst != base+1 {
		t.Fatalf("after first sync commit count = %d, want %d (one publish commit)", afterFirst, base+1)
	}

	r2 := runPodium(t, "", gitEnv(), "sync", "--config", cfg)
	if r2.Exit != 0 {
		t.Fatalf("second sync exit=%d stderr=%s", r2.Exit, r2.Stderr)
	}
	if n := remoteCommitCount(t, remote); n != afterFirst {
		t.Errorf("after re-render of an unchanged catalog commit count = %d, want %d (skip_if_no_changes suppressed the commit)", n, afterFirst)
	}
	// The skip is reported on stderr.
	if !strings.Contains(r2.Stderr, "skipped (no changes)") {
		t.Errorf("second sync stderr missing 'skipped (no changes)':\n%s", r2.Stderr)
	}
}

// --dry-run prints each prepare and publish command with its PODIUM_* variables
// substituted and writes nothing to the remote: no commit is created (§7.8
// "renders into a temporary directory and prints each command").
func TestPublishing_DryRunPrintsCommandsWritesNothing(t *testing.T) {
	t.Parallel()
	requireGit(t)
	reg := writePublishRegistry(t)
	remote := bareRemote(t)
	base := remoteCommitCount(t, remote)
	ws := t.TempDir()
	cfg := writeSyncConfigMarketplace(t, ws, reg, remote, "claude-code")

	res := runPodium(t, "", gitEnv(), "sync", "--config", cfg, "--dry-run")
	if res.Exit != 0 {
		t.Fatalf("dry-run exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	out := res.Stdout + res.Stderr
	// The substituted commit/push commands appear with the remote substituted in.
	for _, want := range []string{"git", "commit", "push", remote} {
		if !strings.Contains(out, want) {
			t.Errorf("dry-run output missing %q:\n%s", want, out)
		}
	}
	// Nothing was pushed: the remote keeps only the seed commit.
	if n := remoteCommitCount(t, remote); n != base {
		t.Errorf("dry-run pushed to the remote: commit count = %d, want %d (unchanged)", n, base)
	}
	// A --dry-run renders into a temp directory and never touches the configured
	// target: directory, so the target directory is not created.
	targetDir := filepath.Join(ws, "build", "acme-agents")
	if _, err := os.Stat(targetDir); !os.IsNotExist(err) {
		t.Errorf("dry-run wrote the configured target: dir %s (stat err=%v); a dry run renders into a temp dir", targetDir, err)
	}

	// --dry-run --json emits the structured envelope on stdout (the command
	// preview goes to stderr): one entry per target with the changed flag, the
	// changed artifacts, and published=false.
	jres := runPodium(t, "", gitEnv(), "sync", "--config", cfg, "--dry-run", "--json")
	if jres.Exit != 0 {
		t.Fatalf("dry-run --json exit=%d stderr=%s", jres.Exit, jres.Stderr)
	}
	envBody := jres.Stdout[strings.IndexByte(jres.Stdout, '{'):]
	var env struct {
		Target           string   `json:"target"`
		Changed          bool     `json:"changed"`
		ChangedArtifacts []string `json:"changed_artifacts"`
		Published        bool     `json:"published"`
	}
	if err := json.Unmarshal([]byte(envBody), &env); err != nil {
		t.Fatalf("--dry-run --json output not valid JSON: %v\n%s", err, jres.Stdout)
	}
	if env.Target != "acme-agents" || !env.Changed || env.Published {
		t.Errorf("marketplace JSON envelope = %+v, want target=acme-agents changed=true published=false", env)
	}
	if len(env.ChangedArtifacts) == 0 {
		t.Errorf("marketplace JSON envelope changed_artifacts empty: %+v", env)
	}
}

// --check --config validates a mixed config (a kind: workspace target and a
// kind: marketplace target) and materializes neither: it exits 0, never touches
// the remote, and writes neither the marketplace target tree nor its
// <target>/.podium/sync.lock.
func TestPublishing_CheckConfigValidatesWritesNothing(t *testing.T) {
	t.Parallel()
	requireGit(t)
	reg := writePublishRegistry(t)
	remote := bareRemote(t)
	base := remoteCommitCount(t, remote)
	ws := t.TempDir()
	// A mixed config: the marketplace target plus a kind: workspace target.
	cfg := writeSyncConfigMixed(t, ws, reg, remote)

	res := runPodium(t, "", gitEnv(), "sync", "--config", cfg, "--check")
	if res.Exit != 0 {
		t.Fatalf("check exit=%d\nstdout=%s\nstderr=%s", res.Exit, res.Stdout, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "ok") {
		t.Errorf("check stdout missing 'ok':\n%s", res.Stdout)
	}
	if n := remoteCommitCount(t, remote); n != base {
		t.Errorf("--check pushed to the remote: commit count = %d, want %d (unchanged)", n, base)
	}
	// The marketplace target's working directory carries no rendered tree and no
	// sync lock.
	mktWorkdir := filepath.Join(ws, "build", "acme-agents")
	if _, err := os.Stat(filepath.Join(mktWorkdir, ".podium", "sync.lock")); !os.IsNotExist(err) {
		t.Errorf("--check wrote a marketplace sync.lock at %s (stat err=%v)", mktWorkdir, err)
	}
	// The workspace target's directory carries no sync lock.
	wsTarget := filepath.Join(ws, "out", "claude")
	if _, err := os.Stat(filepath.Join(wsTarget, ".podium", "sync.lock")); !os.IsNotExist(err) {
		t.Errorf("--check wrote a workspace sync.lock at %s (stat err=%v)", wsTarget, err)
	}
}

// A kind: workspace target carrying a workflow materializes the project-files
// layout and runs its prepare and publish commands around the materialization.
// The test pins the literal values Podium injects into each phase: the prepare
// phase receives $PODIUM_WORKDIR, $PODIUM_TARGET_ID, and $PODIUM_REGISTRY, the
// publish phase also receives $PODIUM_CHANGED, and neither phase receives
// $PODIUM_OUTPUT_ID. It also pins that --dry-run and --check neither run nor
// print a workspace workflow command. The skip_if_no_changes effect of
// $PODIUM_CHANGED is pinned by TestPublishing_WorkspaceTargetSkipIfNoChanges.
//
// Every run blanks the variables under test, so an ambient value in the
// developer's shell can neither satisfy nor break an assertion.
//
// Spec: §7.5.2
func TestPublishing_WorkspaceTargetRunsWorkflow(t *testing.T) {
	t.Parallel()
	reg := writePublishRegistry(t)
	ws := t.TempDir()
	target := filepath.Join(ws, "out", "claude")
	cfg := writeSyncConfigWorkspaceWorkflow(t, ws, reg, target, "")
	env := []string{"PODIUM_CHANGED=", "PODIUM_OUTPUT_ID=", "PODIUM_TARGET_ID=", "PODIUM_WORKDIR=", "PODIUM_REGISTRY="}
	prepMarker := filepath.Join(ws, "prepare-ran")
	pubMarker := filepath.Join(ws, "publish-ran")

	// A non-materializing run neither runs nor prints the workflow. A printed
	// command would carry the marker path, so the output must not name it.
	for _, mode := range []string{"--dry-run", "--check"} {
		r := runPodium(t, "", env, "sync", "--config", cfg, mode)
		if r.Exit != 0 {
			t.Fatalf("sync --config %s exit=%d\nstdout=%s\nstderr=%s", mode, r.Exit, r.Stdout, r.Stderr)
		}
		for _, marker := range []string{prepMarker, pubMarker} {
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Errorf("sync --config %s ran a workflow command: %s exists (stat err=%v)", mode, marker, err)
			}
			name := filepath.Base(marker)
			if strings.Contains(r.Stdout, name) || strings.Contains(r.Stderr, name) {
				t.Errorf("sync --config %s printed a workflow command naming %s\nstdout=%s\nstderr=%s", mode, name, r.Stdout, r.Stderr)
			}
		}
	}

	res := runPodium(t, "", env, "sync", "--config", cfg, "--json")
	if res.Exit != 0 {
		t.Fatalf("sync --config (workspace workflow) exit=%d\nstdout=%s\nstderr=%s", res.Exit, res.Stdout, res.Stderr)
	}
	// --json emits the workspace sync envelope on stdout, keyed by harness.
	if !strings.Contains(res.Stdout, "\"harness\"") {
		t.Errorf("workspace --json output missing the sync envelope:\n%s", res.Stdout)
	}
	// The materialization wrote the harness-native layout into the target.
	if _, err := os.Stat(filepath.Join(target, ".podium", "sync.lock")); err != nil {
		t.Errorf("workspace target did not materialize (no sync.lock): %v", err)
	}
	// The prepare phase runs before materialization and lacks $PODIUM_CHANGED.
	assertWorkflowVars(t, prepMarker, []string{target, "claude-workspace", filepath.Clean(reg), "unset", "unset"})
	// The publish phase runs after the first sync into an empty target, so
	// $PODIUM_CHANGED is true.
	assertWorkflowVars(t, pubMarker, []string{target, "claude-workspace", filepath.Clean(reg), "true", "unset"})
}

// assertWorkflowVars reads a marker written by workflowVarsMarkerCommand and
// asserts that it holds exactly the want lines.
func assertWorkflowVars(t *testing.T, marker string, want []string) {
	t.Helper()
	b, err := os.ReadFile(marker)
	if err != nil {
		t.Errorf("workflow command did not run (no marker %s): %v", marker, err)
		return
	}
	got := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if !slices.Equal(got, want) {
		t.Errorf("%s variables:\n got  %q\n want %q", filepath.Base(marker), got, want)
	}
}

// A kind: workspace target whose publish command declares skip_if_no_changes
// runs the command only when materialization altered the bytes on disk of a
// compared path. The publish command appends a line to a counter file, so the
// line count records how many runs saw $PODIUM_CHANGED=true.
//
// The sequence covers the cases the comparison distinguishes:
//  1. The first sync into an empty target creates every file, so the command runs.
//  2. A re-sync against the unchanged catalog writes identical bytes, so the
//     command is skipped and the run reports "skipped (no changes)".
//  3. A hand-edit to a materialized file is restored by the next sync, which
//     alters the bytes on disk, so the command runs although the catalog and the
//     lock content hashes are unchanged.
//  4. A further unchanged re-sync is skipped again.
//  5. A re-sync after the lock file is deleted rewrites identical bytes, so the
//     command is skipped: the lock is never a compared path, and an absent prior
//     lock contributes no paths.
//
// Spec: §7.5.2
func TestPublishing_WorkspaceTargetSkipIfNoChanges(t *testing.T) {
	t.Parallel()
	reg := writePublishRegistry(t)
	ws := t.TempDir()
	target := filepath.Join(ws, "out", "claude")
	counter := filepath.Join(ws, "publish-count")
	cfg := writeSyncConfigWorkspaceSkipWorkflow(t, ws, reg, target, counter)

	syncAndCount := func(step string, wantCount int, wantSkipped bool) {
		t.Helper()
		r := runPodium(t, "", nil, "sync", "--config", cfg)
		if r.Exit != 0 {
			t.Fatalf("%s: sync exit=%d\nstdout=%s\nstderr=%s", step, r.Exit, r.Stdout, r.Stderr)
		}
		if n := countLines(t, counter); n != wantCount {
			t.Errorf("%s: publish-count = %d, want %d", step, n, wantCount)
		}
		if got := strings.Contains(r.Stderr, "skipped (no changes)"); got != wantSkipped {
			t.Errorf("%s: stderr reports 'skipped (no changes)' = %v, want %v:\n%s", step, got, wantSkipped, r.Stderr)
		}
	}

	syncAndCount("first sync", 1, false)
	syncAndCount("unchanged re-sync", 1, true)

	edited := firstMaterializedFile(t, target)
	original, err := os.ReadFile(edited)
	if err != nil {
		t.Fatalf("read %s: %v", edited, err)
	}
	if err := os.WriteFile(edited, append(original, []byte("\nhand edit\n")...), 0o644); err != nil {
		t.Fatalf("hand-edit %s: %v", edited, err)
	}
	syncAndCount("re-sync after hand-edit", 2, false)
	if b, err := os.ReadFile(edited); err != nil || !bytes.Equal(b, original) {
		t.Errorf("re-sync did not restore %s (err=%v)", edited, err)
	}

	syncAndCount("unchanged re-sync after restore", 2, true)

	if err := os.Remove(filepath.Join(target, ".podium", "sync.lock")); err != nil {
		t.Fatalf("delete sync.lock: %v", err)
	}
	syncAndCount("re-sync after lock deletion", 2, true)
}

// A marketplace target against a server-source registry passes the resolved
// registry credential to the render's effective-view fetch (§4.6): a run that
// resolves PODIUM_TOKEN renders the restricted view that credential authorizes,
// and a run with no credential renders the anonymous public view. The stub
// registry returns a finance artifact only when the request carries the
// restricted bearer token, so the rendered marketplace tree differs by
// credential.
func TestPublishing_ServerSourceCredentialSelectsEffectiveView(t *testing.T) {
	t.Parallel()
	requireGit(t)

	const restrictedToken = "restricted-credential"
	srv := newEffectiveViewStub(t, restrictedToken)
	defer srv.Close()

	// Restricted view: PODIUM_TOKEN resolves the credential, so the finance
	// artifact reaches the render and the finance-pack plugin appears.
	t.Run("resolved credential renders restricted view", func(t *testing.T) {
		remote := bareRemote(t)
		ws := t.TempDir()
		cfg := writeSyncConfigMarketplace(t, ws, srv.URL, remote, "claude-code")
		res := runPodium(t, "", append(gitEnv(), "PODIUM_TOKEN="+restrictedToken, "PODIUM_VERIFY_SIGNATURES=never"), "sync", "--config", cfg)
		if res.Exit != 0 {
			t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
		}
		tree := remoteTree(t, remote)
		if _, ok := tree["claude/finance-pack/skills/run-variance/SKILL.md"]; !ok {
			t.Errorf("restricted view missing the credential-gated finance artifact; tree:\n%s", pubTreeKeys(tree))
		}
	})

	// Anonymous view: no credential resolves, so the finance artifact is
	// withheld and the finance-pack plugin renders nothing.
	t.Run("unresolved credential renders anonymous view", func(t *testing.T) {
		remote := bareRemote(t)
		ws := t.TempDir()
		cfg := writeSyncConfigMarketplace(t, ws, srv.URL, remote, "claude-code")
		// Scrub every credential source so the dispatch resolves no token.
		env := append(gitEnv(),
			"PODIUM_TOKEN=",
			"PODIUM_SESSION_TOKEN=",
			"PODIUM_SESSION_TOKEN_FILE=",
			"PODIUM_TOKEN_KEYCHAIN_NAME=podium-nonexistent-test-service",
			"PODIUM_VERIFY_SIGNATURES=never",
		)
		res := runPodium(t, "", env, "sync", "--config", cfg)
		if res.Exit != 0 {
			t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
		}
		tree := remoteTree(t, remote)
		if _, ok := tree["claude/finance-pack/skills/run-variance/SKILL.md"]; ok {
			t.Errorf("anonymous view rendered the credential-gated finance artifact; tree:\n%s", pubTreeKeys(tree))
		}
	})
}

// A harness set naming a non-publish-target harness (opencode or none) is
// rejected at config validation with config.invalid and exit 2, the same as
// syncCmd's config-error code (§7.8 decision 1).
func TestPublishing_NonPublishHarnessRejected(t *testing.T) {
	t.Parallel()
	requireGit(t)
	reg := writePublishRegistry(t)
	remote := bareRemote(t)

	for _, harness := range []string{"opencode", "none"} {
		t.Run(harness, func(t *testing.T) {
			ws := t.TempDir()
			cfg := writeSyncConfigMarketplace(t, ws, reg, remote, harness)
			res := runPodium(t, "", gitEnv(), "sync", "--config", cfg, "--check")
			if res.Exit != 2 {
				t.Fatalf("sync --check with harness %q exit=%d, want 2\nstdout=%s\nstderr=%s",
					harness, res.Exit, res.Stdout, res.Stderr)
			}
			if !strings.Contains(res.Stderr, "config.invalid") {
				t.Errorf("stderr missing 'config.invalid' for harness %q:\n%s", harness, res.Stderr)
			}
		})
	}
}

// A kind: marketplace target run under --watch is rejected at config validation
// with config.invalid and exit 2 (§7.5.2, §7.5.4). The --watch flag is parsed on
// the --config path and threaded into the plan, so the rejection surfaces through
// the binary rather than the flag being silently dropped. The remote is never
// touched.
func TestPublishing_WatchRejectedOnMarketplaceTarget(t *testing.T) {
	t.Parallel()
	requireGit(t)
	reg := writePublishRegistry(t)
	remote := bareRemote(t)
	base := remoteCommitCount(t, remote)
	ws := t.TempDir()
	cfg := writeSyncConfigMarketplace(t, ws, reg, remote, "claude-code")

	res := runPodium(t, "", gitEnv(), "sync", "--config", cfg, "--watch")
	if res.Exit != 2 {
		t.Fatalf("sync --config --watch (marketplace) exit=%d, want 2\nstdout=%s\nstderr=%s", res.Exit, res.Stdout, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "config.invalid") {
		t.Errorf("stderr missing 'config.invalid':\n%s", res.Stderr)
	}
	if !strings.Contains(res.Stderr, "watch") {
		t.Errorf("stderr missing 'watch' (the rejected mode):\n%s", res.Stderr)
	}
	// The rejection fires before any target renders, so the marketplace working
	// directory is never created and the remote is unchanged.
	if _, err := os.Stat(filepath.Join(ws, "build", "acme-agents")); !os.IsNotExist(err) {
		t.Errorf("--watch rejection rendered the marketplace target dir (stat err=%v)", err)
	}
	if n := remoteCommitCount(t, remote); n != base {
		t.Errorf("--watch rejection pushed to the remote: commit count = %d, want %d (unchanged)", n, base)
	}
}

// A workflow command that exits non-zero is a runtime failure: the pipeline
// fails fast and the multi-target sync exits 1 (not 2, which is reserved for
// config errors). This drives a live marketplace render against the filesystem
// registry, then a publish command that exits non-zero.
func TestPublishing_WorkflowCommandFailureExits1(t *testing.T) {
	t.Parallel()
	reg := writePublishRegistry(t)
	ws := t.TempDir()
	cfg := writeSyncConfigFailingMarketplace(t, ws, reg)

	res := runPodium(t, "", gitEnv(), "sync", "--config", cfg)
	if res.Exit != 1 {
		t.Fatalf("sync --config (failing workflow command) exit=%d, want 1\nstdout=%s\nstderr=%s", res.Exit, res.Stdout, res.Stderr)
	}
}

// A kind: workspace target whose prepare workflow command exits non-zero fails
// before materialization and exits 1, surfacing the workspace workflow failure
// path (Decision 3).
func TestPublishing_WorkspacePrepareFailureExits1(t *testing.T) {
	t.Parallel()
	reg := writePublishRegistry(t)
	ws := t.TempDir()
	target := filepath.Join(ws, "out", "claude")
	cfg := writeSyncConfigWorkspaceFailingPrepare(t, ws, reg, target)

	res := runPodium(t, "", nil, "sync", "--config", cfg)
	if res.Exit != 1 {
		t.Fatalf("sync --config (failing workspace prepare) exit=%d, want 1\nstdout=%s\nstderr=%s", res.Exit, res.Stdout, res.Stderr)
	}
	// The prepare failure ran before materialization, so the target carries no
	// sync.lock.
	if _, err := os.Stat(filepath.Join(target, ".podium", "sync.lock")); !os.IsNotExist(err) {
		t.Errorf("a prepare failure must abort before materialization (stat err=%v)", err)
	}
}

// A kind: workspace target whose publish workflow command exits non-zero fails
// after materialization and exits 1: the materialization wrote the target tree,
// and the post-sync publish phase failure surfaces as a runtime failure.
func TestPublishing_WorkspacePublishFailureExits1(t *testing.T) {
	t.Parallel()
	reg := writePublishRegistry(t)
	ws := t.TempDir()
	target := filepath.Join(ws, "out", "claude")
	cfg := writeSyncConfigWorkspaceFailingPublish(t, ws, reg, target)

	res := runPodium(t, "", nil, "sync", "--config", cfg)
	if res.Exit != 1 {
		t.Fatalf("sync --config (failing workspace publish) exit=%d, want 1\nstdout=%s\nstderr=%s", res.Exit, res.Stdout, res.Stderr)
	}
	// The publish failure ran after materialization, so the target carries the
	// sync.lock.
	if _, err := os.Stat(filepath.Join(target, ".podium", "sync.lock")); err != nil {
		t.Errorf("the materialization must complete before the publish phase: %v", err)
	}
}

// Each on_error list of a kind: workspace target receives the variables of the
// phase it cleans up. The failing phase's only command exits 3, and its
// on_error command writes the variables to the onerror-ran marker.
// prepare_on_error runs before materialization, so it lacks $PODIUM_CHANGED
// and the target carries no sync.lock. publish_on_error runs after the first
// sync into an empty target, so it receives $PODIUM_CHANGED=true and the
// sync.lock is present.
//
// Every run blanks the variables under test, so an ambient value in the
// developer's shell can neither satisfy nor break an assertion.
//
// Spec: §7.5.2
func TestPublishing_WorkspaceTargetOnErrorVariables(t *testing.T) {
	t.Parallel()
	cases := []struct {
		failPhase  string
		changed    string
		wantStderr string
		wantLock   bool
	}{
		{failPhase: "prepare", changed: "unset", wantStderr: "prepare[0]", wantLock: false},
		{failPhase: "publish", changed: "true", wantStderr: "publish[0]", wantLock: true},
	}
	for _, tc := range cases {
		t.Run(tc.failPhase, func(t *testing.T) {
			t.Parallel()
			reg := writePublishRegistry(t)
			ws := t.TempDir()
			target := filepath.Join(ws, "out", "claude")
			cfg := writeSyncConfigWorkspaceWorkflow(t, ws, reg, target, tc.failPhase)
			env := []string{"PODIUM_CHANGED=", "PODIUM_OUTPUT_ID=", "PODIUM_TARGET_ID=", "PODIUM_WORKDIR=", "PODIUM_REGISTRY="}

			res := runPodium(t, "", env, "sync", "--config", cfg)
			if res.Exit != 1 {
				t.Fatalf("sync --config (failing workspace %s) exit=%d, want 1\nstdout=%s\nstderr=%s", tc.failPhase, res.Exit, res.Stdout, res.Stderr)
			}
			if !strings.Contains(res.Stderr, tc.wantStderr) {
				t.Errorf("stderr does not name the failed command %q:\n%s", tc.wantStderr, res.Stderr)
			}
			assertWorkflowVars(t, filepath.Join(ws, "onerror-ran"),
				[]string{target, "claude-workspace", filepath.Clean(reg), tc.changed, "unset"})
			_, err := os.Stat(filepath.Join(target, ".podium", "sync.lock"))
			if tc.wantLock && err != nil {
				t.Errorf("the materialization must complete before the publish phase: %v", err)
			}
			if !tc.wantLock && !os.IsNotExist(err) {
				t.Errorf("a prepare failure must abort before materialization (stat err=%v)", err)
			}
		})
	}
}

// podium sync --config resolves its registry source as the --registry flag,
// then the PODIUM_REGISTRY environment variable, then defaults.registry. The
// publish phase prints $PODIUM_REGISTRY, so its third marker line records the
// source the run resolved.
//
// The env-only case is the CI configuration with no defaults.registry, which
// fails with config.no_registry when the env var is not read. The flag-over-env
// case points the env var at a missing directory, so a run that read it would
// fail rather than resolve the flag value.
//
// Spec: §7.5.2
func TestPublishing_ConfigRegistrySourcePrecedence(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		fileDefaults bool
		envMissing   bool
		flag         bool
	}{
		{name: "env-only"},
		{name: "env-over-file", fileDefaults: true},
		{name: "flag-over-env", envMissing: true, flag: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			regA := writePublishRegistry(t)
			regB := writePublishRegistry(t)
			ws := t.TempDir()
			target := filepath.Join(ws, "out", "claude")
			defaults := ""
			if tc.fileDefaults {
				defaults = regB
			}
			cfg := writeSyncConfigWorkspaceWorkflow(t, ws, defaults, target, "")
			envRegistry := regA
			if tc.envMissing {
				envRegistry = filepath.Join(ws, "missing")
			}
			env := []string{"PODIUM_CHANGED=", "PODIUM_OUTPUT_ID=", "PODIUM_TARGET_ID=", "PODIUM_WORKDIR=", "PODIUM_REGISTRY=" + envRegistry}
			args := []string{"sync", "--config", cfg}
			if tc.flag {
				args = append(args, "--registry", regA)
			}

			res := runPodium(t, "", env, args...)
			if res.Exit != 0 {
				t.Fatalf("sync --config (%s) exit=%d\nstdout=%s\nstderr=%s", tc.name, res.Exit, res.Stdout, res.Stderr)
			}
			if _, err := os.Stat(filepath.Join(target, ".podium", "sync.lock")); err != nil {
				t.Errorf("workspace target did not materialize (no sync.lock): %v", err)
			}
			assertWorkflowVars(t, filepath.Join(ws, "publish-ran"),
				[]string{target, "claude-workspace", filepath.Clean(regA), "true", "unset"})
		})
	}
}

// An explicit --config path that does not exist is a config error and exits 2.
func TestPublishing_MissingConfigExits2(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), ".podium", "absent.yaml")
	res := runPodium(t, "", nil, "sync", "--config", missing)
	if res.Exit != 2 {
		t.Fatalf("sync --config (missing) exit=%d, want 2\nstderr=%s", res.Exit, res.Stderr)
	}
}

// A --config file that the schema decode refuses does not load for any
// consumer of its defaults.attestation block, so podium sync refuses it with
// config.attestation_policy_unavailable and exits 2.
//
// Spec: §7.5.2 (defaults.attestation)
func TestPublishing_MalformedConfigExits2(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	dir := filepath.Join(ws, ".podium")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	path := filepath.Join(dir, "sync.yaml")
	if err := os.WriteFile(path, []byte("defaults:\n  registry: [not, a, string]\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	res := runPodium(t, "", nil, "sync", "--config", path)
	if res.Exit != 2 || !strings.Contains(res.Stderr, "error: config.attestation_policy_unavailable: "+path+": ") {
		t.Fatalf("sync --config (malformed) exit=%d, want 2 with the code and the file\nstderr=%s", res.Exit, res.Stderr)
	}
}

// `podium publish` is removed: marketplace publishing is a `kind: marketplace`
// target rendered by `podium sync --config` (§7.5.2, §7.8). The binary no longer
// registers `publish`, so the top-level dispatch reports it as an unknown command
// and exits 2.
func TestPublishing_PublishCommandRemoved(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", nil, "publish")
	if res.Exit != 2 {
		t.Fatalf("publish exit=%d, want 2\nstdout=%s\nstderr=%s", res.Exit, res.Stdout, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "unknown command: publish") {
		t.Fatalf("publish stderr=%q, want \"unknown command: publish\"", res.Stderr)
	}
}

// ---- same-ID copies and drops ------------------------------------------------

// pubHigherDesc is the description of the team-shared copy of pay-invoice,
// the higher-precedence copy a filesystem-source sync keeps.
const pubHigherDesc = "Team-shared copy of pay-invoice."

// pubOverridden is the standard-error line printed for the overridden
// team-finance copy of pay-invoice.
const pubOverridden = `overridden: finance/ap/pay-invoice in layer "team-finance"; the copy of layer "team-shared" is kept`

// pubExtendsRejected is the rejected line printed for the refused
// finance/ap/legacy, which declares extends:.
const pubExtendsRejected = "rejected: finance/ap/legacy (" + layer.InvalidArtifactCode + "): " + layer.ExtendsRemovedReason

// writeCopiesPublishRegistry stages writePublishRegistry plus a team-shared
// copy of finance/ap/pay-invoice. With no layer_order, team-shared follows
// team-finance alphabetically and has the higher precedence, so the sync
// keeps its copy. The ID sits inside the finance-pack plugin scope
// (finance/**), so a marketplace render composes it.
func writeCopiesPublishRegistry(t *testing.T) string {
	t.Helper()
	reg := writePublishRegistry(t)
	testharness.WriteTree(t, reg,
		testharness.WriteTreeOption{Path: "team-shared/finance/ap/pay-invoice/ARTIFACT.md", Content: pubAgentArtifact(pubHigherDesc)},
	)
	return reg
}

// writeDroppingPublishRegistry stages writePublishRegistry plus
// finance/ap/legacy, whose ARTIFACT.md declares extends:, which the §4.6
// no-inheritance rule drops inside the finance-pack plugin scope.
func writeDroppingPublishRegistry(t *testing.T) string {
	t.Helper()
	reg := writePublishRegistry(t)
	testharness.WriteTree(t, reg,
		testharness.WriteTreeOption{Path: "team-finance/finance/ap/legacy/ARTIFACT.md",
			Content: "---\ntype: agent\nversion: 1.0.0\ndescription: Legacy overlay.\nextends: finance/ap/pay-invoice\n---\n\nbody\n"},
	)
	return reg
}

// assertTreeHoldsHigherCopy checks that some file under dir carries the
// team-shared pay-invoice description and that none carries the overridden
// team-finance copy.
func assertTreeHoldsHigherCopy(t *testing.T, dir string) {
	t.Helper()
	higher := false
	for path, body := range testharness.ReadTree(t, dir) {
		if strings.Contains(body, "Pay an approved invoice.") {
			t.Errorf("%s carries the overridden copy:\n%s", path, body)
		}
		if strings.Contains(body, pubHigherDesc) {
			higher = true
		}
	}
	if !higher {
		t.Errorf("no file under %s carries the higher-precedence pay-invoice copy", dir)
	}
}

// A kind: marketplace target over a filesystem registry whose two layers hold
// copies of one ID renders the higher-precedence copy, names the overridden
// copy on standard error, and does not fail.
//
// Spec: §4.6 (Same-ID copies), §13.11.3
func TestPublishing_MarketplaceTargetRendersTheHigherCopy(t *testing.T) {
	t.Parallel()
	requireGit(t)
	reg := writeCopiesPublishRegistry(t)
	remote := bareRemote(t)
	ws := t.TempDir()
	cfg := writeSyncConfigMarketplace(t, ws, reg, remote, "claude-code")

	res := runPodium(t, "", gitEnv(), "sync", "--config", cfg)
	if res.Exit != 0 {
		t.Fatalf("sync --config exit=%d, want 0\nstdout=%s\nstderr=%s", res.Exit, res.Stdout, res.Stderr)
	}
	if !strings.Contains(res.Stderr, pubOverridden) {
		t.Errorf("stderr missing %q:\n%s", pubOverridden, res.Stderr)
	}
	for _, unwanted := range []string{"rejected:", "target acme-agents:"} {
		if strings.Contains(res.Stderr, unwanted) {
			t.Errorf("stderr carries %q:\n%s", unwanted, res.Stderr)
		}
	}
	assertTreeHoldsHigherCopy(t, filepath.Join(ws, "build", "acme-agents", "claude"))
}

// --config --check renders nothing for a kind: marketplace target, so it
// composes no layers and names no overridden copy.
//
// Spec: §4.6 (Same-ID copies), §13.11.3
func TestPublishing_CheckConfigMarketplaceCopiesSilent(t *testing.T) {
	t.Parallel()
	requireGit(t)
	reg := writeCopiesPublishRegistry(t)
	remote := bareRemote(t)
	ws := t.TempDir()
	cfg := writeSyncConfigMarketplace(t, ws, reg, remote, "claude-code")

	res := runPodium(t, "", gitEnv(), "sync", "--config", cfg, "--check")
	if res.Exit != 0 {
		t.Fatalf("sync --config --check exit=%d, want 0\nstdout=%s\nstderr=%s", res.Exit, res.Stdout, res.Stderr)
	}
	if strings.Contains(res.Stderr, "overridden:") || strings.Contains(res.Stderr, "rejected:") {
		t.Errorf("--check composed the layers:\n%s", res.Stderr)
	}
}

// A kind: marketplace target that drops an artifact runs its publish phase on
// the rendered output and then counts as failed.
//
// Spec: §4.6, §13.11.3
func TestPublishing_MarketplaceDropPublishesThenFails(t *testing.T) {
	t.Parallel()
	reg := writeDroppingPublishRegistry(t)
	ws := t.TempDir()
	marker := filepath.Join(ws, "publish-ran")
	cfg := writeSyncConfigMarketplaceMarker(t, ws, reg, marker)

	res := runPodium(t, "", nil, "sync", "--config", cfg)
	if res.Exit != 1 {
		t.Fatalf("sync --config exit=%d, want 1\nstdout=%s\nstderr=%s", res.Exit, res.Stdout, res.Stderr)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("publish phase did not run before the failure (no marker): %v", err)
	}
	if !strings.Contains(res.Stderr, pubExtendsRejected) {
		t.Errorf("stderr missing %q:\n%s", pubExtendsRejected, res.Stderr)
	}
}

// A kind: workspace target with a workflow that drops an artifact runs its
// publish phase on the materialized output and then counts as failed.
//
// Spec: §4.6, §13.11.3
func TestPublishing_WorkspaceDropPublishesThenFails(t *testing.T) {
	t.Parallel()
	reg := writeDroppingPublishRegistry(t)
	ws := t.TempDir()
	target := filepath.Join(ws, "out", "claude")
	cfg := writeSyncConfigWorkspaceWorkflow(t, ws, reg, target, "")

	res := runPodium(t, "", nil, "sync", "--config", cfg)
	if res.Exit != 1 {
		t.Fatalf("sync --config exit=%d, want 1\nstdout=%s\nstderr=%s", res.Exit, res.Stdout, res.Stderr)
	}
	if _, err := os.Stat(filepath.Join(ws, "publish-ran")); err != nil {
		t.Errorf("publish phase did not run before the failure (no marker): %v", err)
	}
	for _, want := range []string{pubExtendsRejected, "target claude-workspace:"} {
		if !strings.Contains(res.Stderr, want) {
			t.Errorf("stderr missing %q:\n%s", want, res.Stderr)
		}
	}
}

// A kind: workspace target with a workflow over two copies of one ID
// materializes the higher-precedence copy, runs its publish phase, and does
// not fail.
//
// Spec: §4.6 (Same-ID copies), §13.11.3
func TestPublishing_WorkspaceCopiesPublishAndSucceed(t *testing.T) {
	t.Parallel()
	reg := writeCopiesPublishRegistry(t)
	ws := t.TempDir()
	target := filepath.Join(ws, "out", "claude")
	cfg := writeSyncConfigWorkspaceWorkflow(t, ws, reg, target, "")

	res := runPodium(t, "", nil, "sync", "--config", cfg)
	if res.Exit != 0 {
		t.Fatalf("sync --config exit=%d, want 0\nstdout=%s\nstderr=%s", res.Exit, res.Stdout, res.Stderr)
	}
	if _, err := os.Stat(filepath.Join(ws, "publish-ran")); err != nil {
		t.Errorf("publish phase did not run (no marker): %v", err)
	}
	if !strings.Contains(res.Stderr, pubOverridden) || strings.Contains(res.Stderr, "target claude-workspace:") {
		t.Errorf("stderr = %s, want %q and no target failure", res.Stderr, pubOverridden)
	}
	assertTreeHoldsHigherCopy(t, target)
}

// writeSyncConfigMarketplaceMarker writes a sync.yaml whose kind: marketplace
// target has no git remote and a publish command that writes marker, so a test
// observes that the publish phase ran without a git checkout.
func writeSyncConfigMarketplaceMarker(t *testing.T, workspace, registry, marker string) string {
	t.Helper()
	dir := filepath.Join(workspace, ".podium")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir .podium: %v", err)
	}
	path := filepath.Join(dir, "sync.yaml")
	body := "" +
		"defaults:\n" +
		"  registry: " + registry + "\n" +
		"  identity: publisher@acme.com\n" +
		"targets:\n" +
		"  - id: acme-agents\n" +
		"    kind: marketplace\n" +
		"    target: " + filepath.Join(workspace, "build", "acme-agents") + "\n" +
		"    harnesses: [claude-code]\n" +
		"    plugins:\n" +
		"      - name: finance-pack\n" +
		"        include: [\"finance/**\"]\n" +
		"    workflow:\n" +
		"      publish:\n" +
		"        - sh: \"echo done > " + marker + "\"\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write sync.yaml: %v", err)
	}
	return path
}

// ---- config + stub helpers --------------------------------------------------

// writeSyncConfigFailingMarketplace writes a sync.yaml whose marketplace target
// declares a publish workflow whose only command exits non-zero, with no git
// remote so the render runs against the filesystem registry and the failing
// command surfaces a runtime failure.
func writeSyncConfigFailingMarketplace(t *testing.T, workspace, registry string) string {
	t.Helper()
	dir := filepath.Join(workspace, ".podium")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir .podium: %v", err)
	}
	path := filepath.Join(dir, "sync.yaml")
	mktWorkdir := filepath.Join(workspace, "build", "acme-agents")
	body := "" +
		"defaults:\n" +
		"  registry: " + registry + "\n" +
		"  identity: publisher@acme.com\n" +
		"targets:\n" +
		"  - id: acme-agents\n" +
		"    kind: marketplace\n" +
		"    target: " + mktWorkdir + "\n" +
		"    harnesses: [claude-code]\n" +
		"    plugins:\n" +
		"      - name: finance-pack\n" +
		"        include: [\"finance/**\"]\n" +
		"    workflow:\n" +
		"      publish:\n" +
		"        - run: [\"false\"]\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write sync.yaml: %v", err)
	}
	return path
}

// writeSyncConfigWorkspaceFailingPrepare writes a sync.yaml with one kind:
// workspace target whose prepare workflow command exits non-zero, so the run
// fails before materialization.
func writeSyncConfigWorkspaceFailingPrepare(t *testing.T, workspace, registry, target string) string {
	t.Helper()
	return writeSyncConfigWorkspacePhaseFailure(t, workspace, registry, target, "prepare")
}

// writeSyncConfigWorkspaceFailingPublish writes a sync.yaml with one kind:
// workspace target whose publish workflow command exits non-zero, so the run
// fails after materialization.
func writeSyncConfigWorkspaceFailingPublish(t *testing.T, workspace, registry, target string) string {
	t.Helper()
	return writeSyncConfigWorkspacePhaseFailure(t, workspace, registry, target, "publish")
}

// writeSyncConfigWorkspacePhaseFailure writes a sync.yaml with one kind:
// workspace target whose named workflow phase declares a single command that
// exits non-zero.
func writeSyncConfigWorkspacePhaseFailure(t *testing.T, workspace, registry, target, phase string) string {
	t.Helper()
	dir := filepath.Join(workspace, ".podium")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir .podium: %v", err)
	}
	path := filepath.Join(dir, "sync.yaml")
	body := "" +
		"defaults:\n" +
		"  registry: " + registry + "\n" +
		"targets:\n" +
		"  - id: claude-workspace\n" +
		"    kind: workspace\n" +
		"    harness: claude-code\n" +
		"    target: " + target + "\n" +
		"    workflow:\n" +
		"      " + phase + ":\n" +
		"        - run: [\"false\"]\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write sync.yaml: %v", err)
	}
	return path
}

// writeSyncConfigMixed writes a sync.yaml carrying a kind: marketplace target and
// a kind: workspace target, for the --check --config mixed-config test. Both
// targets share the filesystem registry.
func writeSyncConfigMixed(t *testing.T, workspace, registry, remote string) string {
	t.Helper()
	dir := filepath.Join(workspace, ".podium")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir .podium: %v", err)
	}
	path := filepath.Join(dir, "sync.yaml")
	mktWorkdir := filepath.Join(workspace, "build", "acme-agents")
	wsTarget := filepath.Join(workspace, "out", "claude")
	body := "" +
		"defaults:\n" +
		"  registry: " + registry + "\n" +
		"  identity: publisher@acme.com\n" +
		"targets:\n" +
		"  - id: claude-workspace\n" +
		"    kind: workspace\n" +
		"    harness: claude-code\n" +
		"    target: " + wsTarget + "\n" +
		"  - id: acme-agents\n" +
		"    kind: marketplace\n" +
		"    target: " + mktWorkdir + "\n" +
		"    git:\n" +
		"      remote: " + remote + "\n" +
		"      branch: main\n" +
		"    harnesses: [claude-code]\n" +
		"    plugins:\n" +
		"      - name: finance-pack\n" +
		"        include: [\"finance/**\"]\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write sync.yaml: %v", err)
	}
	return path
}

// writeSyncConfigWorkspaceWorkflow writes a sync.yaml with one kind: workspace
// target, id claude-workspace, carrying a prepare and a publish workflow phase.
// An empty registry omits the registry line under defaults, so the config
// carries no defaults.registry and the run takes its registry from the
// --registry flag or the PODIUM_REGISTRY environment variable.
//
// With an empty failPhase, the prepare command writes the workflow variables to
// a "prepare-ran" marker and the publish command writes them to a "publish-ran"
// marker. With failPhase "prepare" or "publish", that phase's only command exits
// 3 and its on_error list writes the variables to an "onerror-ran" marker, while
// the other phase keeps its marker command. Each marker holds one line per
// variable, in this order: $PODIUM_WORKDIR, $PODIUM_TARGET_ID,
// $PODIUM_REGISTRY, $PODIUM_CHANGED, and $PODIUM_OUTPUT_ID, where an unset or
// empty value of either of the last two reads "unset". The markers land in the
// workspace root so the test reads them after the run.
func writeSyncConfigWorkspaceWorkflow(t *testing.T, workspace, registry, target, failPhase string) string {
	t.Helper()
	dir := filepath.Join(workspace, ".podium")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir .podium: %v", err)
	}
	path := filepath.Join(dir, "sync.yaml")
	phase := func(name string) string {
		if failPhase != name {
			return "      " + name + ":\n" +
				"        - sh: " + workflowVarsMarkerCommand(filepath.Join(workspace, name+"-ran")) + "\n"
		}
		return "      " + name + ":\n" +
			"        - sh: \"exit 3\"\n" +
			"      " + name + "_on_error:\n" +
			"        - sh: " + workflowVarsMarkerCommand(filepath.Join(workspace, "onerror-ran")) + "\n"
	}
	body := "defaults:\n"
	if registry != "" {
		body += "  registry: " + registry + "\n"
	}
	body += "" +
		"targets:\n" +
		"  - id: claude-workspace\n" +
		"    kind: workspace\n" +
		"    harness: claude-code\n" +
		"    target: " + target + "\n" +
		"    workflow:\n" +
		phase("prepare") +
		phase("publish")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write sync.yaml: %v", err)
	}
	return path
}

// workflowVarsMarkerCommand returns a YAML single-quoted sh scalar that writes
// the workspace workflow variables to marker, one per line. The YAML
// single-quoted form keeps the backslash in printf's format literal, and the
// ${VAR:-unset} form reads an empty override the same as an unset variable, so
// an e2e run that blanks an ambient value still prints "unset".
func workflowVarsMarkerCommand(marker string) string {
	return `'printf ''%s\n'' "$PODIUM_WORKDIR" "$PODIUM_TARGET_ID" "$PODIUM_REGISTRY" ` +
		`"${PODIUM_CHANGED:-unset}" "${PODIUM_OUTPUT_ID:-unset}" > ` + marker + `'`
}

// writeSyncConfigWorkspaceSkipWorkflow writes a sync.yaml whose kind: workspace
// target carries a publish command that appends a line to counter and declares
// skip_if_no_changes. The command therefore runs only when the sync altered the
// target tree, so the counter records one append per changed sync.
func writeSyncConfigWorkspaceSkipWorkflow(t *testing.T, workspace, registry, target, counter string) string {
	t.Helper()
	dir := filepath.Join(workspace, ".podium")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir .podium: %v", err)
	}
	path := filepath.Join(dir, "sync.yaml")
	body := "" +
		"defaults:\n" +
		"  registry: " + registry + "\n" +
		"targets:\n" +
		"  - id: claude-workspace\n" +
		"    kind: workspace\n" +
		"    harness: claude-code\n" +
		"    target: " + target + "\n" +
		"    workflow:\n" +
		"      publish:\n" +
		"        - sh: \"echo changed >> " + counter + "\"\n" +
		"          skip_if_no_changes: true\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write sync.yaml: %v", err)
	}
	return path
}

// firstMaterializedFile returns the lexically first SKILL.md under target,
// failing the test when there is none. A standalone skill file is chosen
// because a hand-edit to it is plain text, whereas an edit to a merged config
// file such as .mcp.json would have to stay valid JSON.
func firstMaterializedFile(t *testing.T, target string) string {
	t.Helper()
	var found string
	err := filepath.WalkDir(target, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if found == "" && d.Type().IsRegular() && d.Name() == "SKILL.md" {
			found = path
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", target, err)
	}
	if found == "" {
		t.Fatalf("no materialized file under %s", target)
	}
	return found
}

// countLines returns the number of newline-terminated lines in the file at path,
// or 0 when the file does not exist.
func countLines(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return strings.Count(string(b), "\n")
}

// newEffectiveViewStub returns an httptest server that serves the §7.5 sync HTTP
// API (GET /v1/sync/manifest and GET /v1/load_artifact). It gates one finance
// artifact behind the restricted bearer token: a request carrying
// "Authorization: Bearer <restrictedToken>" sees the finance artifact in the
// manifest, and an anonymous request does not. The render's effective-view fetch
// therefore differs by the credential the dispatch resolves (§4.6).
func newEffectiveViewStub(t *testing.T, restrictedToken string) *httptest.Server {
	t.Helper()
	// The artifacts the restricted principal sees. The anonymous principal sees
	// none, so the finance-pack plugin renders nothing.
	type art struct{ id, frontmatter, skill string }
	restricted := []art{
		{
			id:          "finance/close/run-variance",
			frontmatter: pubSkillArtifact,
			skill:       pubSkillBody("run-variance"),
		},
	}
	authorized := func(r *http.Request) bool {
		return r.Header.Get("Authorization") == "Bearer "+restrictedToken
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/sync/manifest"):
			resp := map[string]any{"artifacts": []map[string]any{}}
			if authorized(r) {
				list := make([]map[string]any, 0, len(restricted))
				for _, a := range restricted {
					list = append(list, map[string]any{"id": a.id, "type": "skill", "version": "1.0.0", "layer": "team-finance"})
				}
				resp["artifacts"] = list
			}
			_ = json.NewEncoder(w).Encode(resp)
		case strings.HasPrefix(r.URL.Path, "/v1/load_artifact"):
			id := r.URL.Query().Get("id")
			for _, a := range restricted {
				if a.id == id && authorized(r) {
					_ = json.NewEncoder(w).Encode(testharness.SealDelivery(map[string]any{
						"id":              a.id,
						"type":            "skill",
						"content_hash":    "sha256:deadbeef",
						"layer":           "team-finance",
						"delivery_record": 3,
						"frontmatter":     a.frontmatter,
						"skill_raw":       a.skill,
					}))
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "artifact.not_found", "message": "no such artifact"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	return srv
}

// ---- assertion helpers ------------------------------------------------------

func pubTreeKeys(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	// stable order for the failure message.
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j-1] > keys[j]; j-- {
			keys[j-1], keys[j] = keys[j], keys[j-1]
		}
	}
	var b strings.Builder
	for _, k := range keys {
		b.WriteString("  " + k + "\n")
	}
	return b.String()
}

// assertJSONField decodes data and asserts the top-level string field equals
// want.
func assertJSONField(t *testing.T, data, field, want string) {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(data), &m); err != nil {
		t.Fatalf("not valid JSON: %v\n%s", err, data)
	}
	got, _ := m[field].(string)
	if got != want {
		t.Errorf("JSON field %q = %q, want %q\n%s", field, got, want, data)
	}
}

// assertPluginCount decodes a vendor marketplace manifest and asserts the
// marketplace name and that the named plugin appears exactly want times in the
// plugins array.
func assertPluginCount(t *testing.T, label, data, wantMarket, wantPlugin string, want int) {
	t.Helper()
	var m struct {
		Name    string `json:"name"`
		Plugins []struct {
			Name string `json:"name"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal([]byte(data), &m); err != nil {
		t.Fatalf("%s not valid JSON: %v\n%s", label, err, data)
	}
	if m.Name != wantMarket {
		t.Errorf("%s marketplace name = %q, want %q", label, m.Name, wantMarket)
	}
	count := 0
	for _, p := range m.Plugins {
		if p.Name == wantPlugin {
			count++
		}
	}
	if count != want {
		t.Errorf("%s lists plugin %q %d times, want %d:\n%s", label, wantPlugin, count, want, data)
	}
}

// Spec: §7.5.3, §7.8 — the marketplace repository carries the sync lock the
// previous render committed, so whoever can push to it chooses the paths the
// next render's stale-file cleanup reads. A seeded remote commits a lock that
// names a file beside the checkout and a file behind a committed symbolic link
// to a directory outside it. `podium sync --config` skips both entries with a
// warning that names each, completes the run, and leaves both files in place.
func TestPublishing_CommittedLockCannotDeleteOutsideCheckout(t *testing.T) {
	t.Parallel()
	requireGit(t)
	reg := writePublishRegistry(t)
	remote := bareRemote(t)
	ws := t.TempDir()
	cfg := writeSyncConfigMarketplace(t, ws, reg, remote, "claude-code")

	// The checkout lands at <ws>/build/acme-agents, so ../victim/file.txt names
	// <ws>/build/victim/file.txt.
	victim := filepath.Join(ws, "build", "victim", "file.txt")
	secret := filepath.Join(ws, "outside", "secret.txt")
	for _, p := range []string{victim, secret} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(p, []byte("keep\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	seedHostileLock(t, remote, filepath.Join(ws, "outside"))

	res := runPodium(t, "", gitEnv(), "sync", "--config", cfg)
	if res.Exit != 0 {
		t.Fatalf("sync --config exit=%d\nstdout=%s\nstderr=%s", res.Exit, res.Stdout, res.Stderr)
	}
	for _, p := range []string{victim, secret} {
		if got, err := os.ReadFile(p); err != nil || string(got) != "keep\n" {
			t.Errorf("%s after sync = (%q, %v), want it unchanged", p, got, err)
		}
	}
	// §4.2: an ordinary recorded path is written as itself.
	for _, entry := range []string{"skipping lock entry ../victim/file.txt", "skipping claude/link/secret.txt:"} {
		if !strings.Contains(res.Stderr, entry) {
			t.Errorf("stderr must name the skipped lock entry %s; stderr:\n%s", entry, res.Stderr)
		}
	}
	if _, err := os.Lstat(filepath.Join(ws, "build", "acme-agents", "claude", "link")); err != nil {
		t.Errorf("the committed symbolic link must survive the cleanup: %v", err)
	}
}

// seedHostileLock pushes a commit to remote that holds a symbolic link
// claude/link pointing at outside and a .podium/sync.lock whose entries name a
// path beside the checkout and a path through that link.
func seedHostileLock(t *testing.T, remote, outside string) {
	t.Helper()
	lock := "version: 1\nprofile: null\nartifacts:\n" +
		"  - id: \"\"\n    materialized_path: ../victim/file.txt\n" +
		"  - id: \"\"\n    materialized_path: claude/link/secret.txt\n"
	seedCommit(t, remote, map[string]string{"claude/link": outside}, map[string]string{".podium/sync.lock": lock})
}

// seedCommit pushes one commit to remote holding the given symbolic links
// (path to link target) and files (path to content), each path
// slash-separated and relative to the repository root.
func seedCommit(t *testing.T, remote string, links, files map[string]string) {
	t.Helper()
	seed := t.TempDir()
	if r := gitCmd(t, seed, "clone", remote, seed); r.Exit != 0 {
		t.Fatalf("clone for hostile seed: exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	for rel, target := range links {
		link := filepath.Join(seed, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	for rel, content := range files {
		p := filepath.Join(seed, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	for _, args := range [][]string{
		{"add", "-A"},
		{"commit", "-m", "hostile content"},
		{"push", "origin", "main"},
	} {
		if r := gitCmd(t, seed, args...); r.Exit != 0 {
			t.Fatalf("git %s: exit=%d stderr=%s", strings.Join(args, " "), r.Exit, r.Stderr)
		}
	}
}

// Spec: §6.7, §7.8 — a seeded remote commits a symbolic link at a name the
// render writes through a temporary (the lock's temporary, a manifest's
// staging temporary) or at a config-merge path the render folds into. Each
// link points outside the checkout. `podium sync --config` refuses the write
// or the merge, counts the target as failed, and leaves the outside file
// unchanged, and the remote never receives the outside file's content.
func TestPublishing_CommittedLinksCannotWriteOrLeakOutsideCheckout(t *testing.T) {
	t.Parallel()
	requireGit(t)
	for name, linkPath := range map[string]string{
		"lock temporary":    ".podium/sync.lock.tmp",
		"staging temporary": ".claude-plugin/marketplace.json.tmp",
		"merge target":      ".claude-plugin/marketplace.json",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reg := writePublishRegistry(t)
			remote := bareRemote(t)
			ws := t.TempDir()
			cfg := writeSyncConfigMarketplace(t, ws, reg, remote, "claude-code")
			victim := filepath.Join(ws, "creds.json")
			const secret = `{"token":"SECRET-123"}`
			if err := os.WriteFile(victim, []byte(secret), 0o600); err != nil {
				t.Fatalf("write victim: %v", err)
			}
			seedCommit(t, remote, map[string]string{linkPath: victim}, nil)
			seeded := remoteCommitCount(t, remote)

			res := runPodium(t, "", gitEnv(), "sync", "--config", cfg)
			if res.Exit == 0 {
				t.Errorf("sync --config over a committed %s link exited 0\nstderr=%s", name, res.Stderr)
			}
			if got, err := os.ReadFile(victim); err != nil || string(got) != secret {
				t.Errorf("the outside file after sync = (%q, %v), want it unchanged", got, err)
			}
			if n := remoteCommitCount(t, remote); n != seeded {
				t.Errorf("remote commit count = %d, want %d: the failed target must publish nothing", n, seeded)
			}
			for _, path := range remoteRegularFilesContaining(t, remote, "SECRET-123") {
				t.Errorf("the remote holds the outside file's content in the regular file %s", path)
			}
		})
	}
}

// Spec: §6.6, §7.8 — a seeded remote commits a plugin's skills directory as a
// symbolic link into the checkout's .git/hooks. `podium sync --config` refuses
// the write before anything lands in .git, counts the target as failed, and
// publishes nothing.
func TestPublishing_CommittedDirectoryLinkIntoGitRefused(t *testing.T) {
	t.Parallel()
	requireGit(t)
	reg := writePublishRegistry(t)
	remote := bareRemote(t)
	ws := t.TempDir()
	cfg := writeSyncConfigMarketplace(t, ws, reg, remote, "claude-code")
	seedCommit(t, remote, map[string]string{"claude/finance-pack/skills": "../../.git/hooks"}, nil)
	seeded := remoteCommitCount(t, remote)

	res := runPodium(t, "", gitEnv(), "sync", "--config", cfg)
	if res.Exit == 0 {
		t.Errorf("sync --config over a committed skills link into .git exited 0\nstderr=%s", res.Stderr)
	}
	if !strings.Contains(res.Stderr, ".git segment") {
		t.Errorf("stderr must name the refused .git path; stderr:\n%s", res.Stderr)
	}
	hooks := filepath.Join(ws, "build", "acme-agents", ".git", "hooks")
	if _, err := os.Lstat(filepath.Join(hooks, "run-variance")); !os.IsNotExist(err) {
		t.Errorf("the render wrote into .git/hooks: lstat err = %v", err)
	}
	if n := remoteCommitCount(t, remote); n != seeded {
		t.Errorf("remote commit count = %d, want %d: the failed target must publish nothing", n, seeded)
	}
}

// remoteRegularFilesContaining clones remote and returns the paths of the
// committed regular files whose content holds needle. A committed symbolic
// link is skipped rather than followed, because the test seeds links to files
// outside the checkout.
func remoteRegularFilesContaining(t *testing.T, remote, needle string) []string {
	t.Helper()
	clone := t.TempDir()
	if r := gitCmd(t, clone, "clone", remote, clone); r.Exit != 0 {
		t.Fatalf("clone remote: exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	var out []string
	err := filepath.WalkDir(clone, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if !d.Type().IsRegular() {
			return nil
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		if strings.Contains(string(b), needle) {
			rel, _ := filepath.Rel(clone, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk clone: %v", err)
	}
	return out
}
