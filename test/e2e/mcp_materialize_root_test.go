package e2e

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness/cmdharness"
)

// mrUpgradeNotes is the upgrade note the refusal of an unset root points to.
const mrUpgradeNotes = "https://lennylabs.github.io/podium/deployment/operations/upgrade-notes#required-materialization-root-of-podium-mcp"

// mrStartRefused starts podium-mcp with env and no default for
// PODIUM_MATERIALIZE_ROOT, removing the variable entirely when unset is true,
// and returns its exit status and standard error. The process gets its own
// empty HOME, cache directory, audit sink path, and working directory, which
// the caller checks for side effects.
func mrStartRefused(t *testing.T, env []string, unset bool, args ...string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cmdharness.Bin(t, "podium-mcp"), append(cmdharness.MCPSeamArgs(t), args...)...)
	cmd.Dir = t.TempDir()
	full := isolatedEnv(t, env...)
	if unset {
		full = withoutVar(full, cmdharness.MaterializeRootSetting)
	}
	cmd.Env = full
	cmd.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("podium-mcp = %v, want a refusal\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("a refused start wrote to standard output: %q", stdout.String())
	}
	if entries, _ := os.ReadDir(cmd.Dir); len(entries) != 0 {
		t.Errorf("a refused start wrote into its working directory: %v", entries)
	}
	return exitErr.ExitCode(), cmdharness.StripCoverageNoise(stderr.String())
}

// Spec: §6.2, §6.9 — an unset or empty PODIUM_MATERIALIZE_ROOT refuses the
// start with config.invalid before any side effect: no cache directory, no
// audit file, and nothing under HOME. The message says the variable is
// required, gives the project-directory form and the none form with an
// example of each, and points to the upgrade notes.
func TestMCP_MaterializeRootRequiredRefusesTheStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		unset bool
	}{{"unset", true}, {"empty", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			home, scratch := t.TempDir(), t.TempDir()
			cache := filepath.Join(scratch, "cache")
			audit := filepath.Join(scratch, "audit.log")
			env := []string{
				"HOME=" + home, "USERPROFILE=" + home,
				"PODIUM_REGISTRY=http://127.0.0.1:1",
				"PODIUM_VERIFY_SIGNATURES=never",
				"PODIUM_CACHE_DIR=" + cache,
				"PODIUM_AUDIT_SINK=" + audit,
				cmdharness.MaterializeRootSetting + "=",
			}
			code, stderr := mrStartRefused(t, env, tc.unset)
			if code != 2 {
				t.Errorf("exit = %d, want 2\nstderr:\n%s", code, stderr)
			}
			for _, want := range []string{
				"config.invalid",
				"PODIUM_MATERIALIZE_ROOT is required",
				"the --materialize-root flag, and the materialize-root configuration-file key are all unset or empty",
				"PODIUM_MATERIALIZE_ROOT=/path/to/project",
				"PODIUM_MATERIALIZE_ROOT=.",
				"project directory",
				"PODIUM_MATERIALIZE_ROOT=none",
				"Claude Desktop",
				mrUpgradeNotes,
			} {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr lacks %q:\n%s", want, stderr)
				}
			}
			for _, p := range []string{cache, audit} {
				if _, err := os.Stat(p); !os.IsNotExist(err) {
					t.Errorf("a refused start created %s (%v)", p, err)
				}
			}
			if entries, _ := os.ReadDir(home); len(entries) != 0 {
				t.Errorf("a refused start wrote under HOME: %v", entries)
			}
		})
	}
}

// Spec: §6.2 — the --materialize-root flag is the equivalent of the
// variable: with the variable unset, the flag set to none starts the server.
func TestMCP_MaterializeRootFlagSatisfiesTheRequirement(t *testing.T) {
	t.Parallel()
	res := runBin(t, cmdharness.Bin(t, "podium-mcp"), t.TempDir(),
		[]string{"PODIUM_REGISTRY=http://127.0.0.1:1", "PODIUM_VERIFY_SIGNATURES=never", cmdharness.MaterializeRootSetting + "="},
		[]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n"), 30*time.Second, "--materialize-root", "none")
	if res.Exit != 0 {
		t.Fatalf("exit = %d, want 0\nstderr:\n%s", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stdout, `"load_artifact"`) {
		t.Errorf("tools/list did not answer:\n%s", res.Stdout)
	}
}

// mrBaseEnv is the environment of a start whose subject is the root setting:
// a registry that is never reached and no signature material.
func mrBaseEnv(t *testing.T, root string) []string {
	t.Helper()
	return []string{
		"PODIUM_REGISTRY=http://127.0.0.1:1",
		"PODIUM_VERIFY_SIGNATURES=never",
		"PODIUM_CACHE_DIR=" + filepath.Join(t.TempDir(), "cache"),
		cmdharness.MaterializeRootSetting + "=" + root,
	}
}

// Spec: §6.2 — a value with leading or trailing whitespace, a
// whitespace-only value, and a miscased none refuse the start with
// config.invalid naming the value, before any side effect.
func TestMCP_MaterializeRootTypingErrorsRefuseTheStart(t *testing.T) {
	t.Parallel()
	for _, value := range []string{" ", "none ", " none", "NONE", "None"} {
		t.Run(strconv.Quote(value), func(t *testing.T) {
			t.Parallel()
			code, stderr := mrStartRefused(t, mrBaseEnv(t, value), false)
			if code != 2 {
				t.Errorf("exit = %d, want 2\nstderr:\n%s", code, stderr)
			}
			if want := "config.invalid: PODIUM_MATERIALIZE_ROOT " + strconv.Quote(value); !strings.Contains(stderr, want) {
				t.Errorf("stderr lacks %q:\n%s", want, stderr)
			}
		})
	}
}

// Spec: §6.2 — a whitespace or miscased value from the --materialize-root flag
// or the materialize-root configuration-file key refuses the start, and the
// refusal names that setting rather than the valid variable beside it.
func TestMCP_MaterializeRootRefusalNamesItsSource(t *testing.T) {
	t.Parallel()
	badKey := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(badKey, []byte("materialize-root: NONE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"flag", []string{"--materialize-root= none"}, `config.invalid: the --materialize-root flag " none" has leading or trailing whitespace`},
		{"config key", []string{"--config", badKey}, "config.invalid: the materialize-root configuration-file key (" + badKey + `) "NONE" is not none`},
	} {
		code, stderr := mrStartRefused(t, mrBaseEnv(t, "none"), false, tc.args...)
		if code != 2 || !strings.Contains(stderr, tc.want) {
			t.Errorf("%s: exit = %d, want 2 and %q\nstderr:\n%s", tc.name, code, tc.want, stderr)
		}
		if strings.Contains(stderr, "PODIUM_MATERIALIZE_ROOT \"") {
			t.Errorf("%s: the refusal blames the variable:\n%s", tc.name, stderr)
		}
	}
}

// Spec: §6.2 — an empty --materialize-root flag or materialize-root
// configuration-file key counts as unset, so the variable still applies, and
// a start whose every source is empty refuses with a message that names the
// variable, the flag, and the key.
func TestMCP_EmptyFlagOrKeyDoesNotHideTheVariable(t *testing.T) {
	t.Parallel()
	emptyKey := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(emptyKey, []byte("materialize-root: \"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tools := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n")
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"empty flag", []string{"--materialize-root="}},
		{"empty config key", []string{"--config", emptyKey}},
	} {
		res := runBin(t, cmdharness.Bin(t, "podium-mcp"), t.TempDir(), mrBaseEnv(t, "none"), tools, 30*time.Second, tc.args...)
		if res.Exit != 0 || !strings.Contains(res.Stdout, `"load_artifact"`) {
			t.Errorf("%s with the variable set: exit = %d, want a start\nstderr:\n%s", tc.name, res.Exit, res.Stderr)
		}
	}
	code, stderr := mrStartRefused(t, mrBaseEnv(t, ""), false, "--config", emptyKey, "--materialize-root=")
	if code != 2 || !strings.Contains(stderr, "the variable, the --materialize-root flag, and the materialize-root configuration-file key are all unset or empty") {
		t.Errorf("every source empty: exit = %d, stderr:\n%s", code, stderr)
	}
}

// mrRegistry starts a standalone registry that serves one agent artifact.
func mrRegistry(t *testing.T) *serverProc {
	t.Helper()
	return startServer(t, writeRegistry(t, map[string]string{
		"team/widget/ARTIFACT.md": agentArtifact("Widget agent."),
	}))
}

// Spec: §6.2, §6.6 — under none a load returns the manifest content with an
// empty materialized_at, runs no adapter, and writes nothing: no artifact
// file and no output record in the working directory, and nothing under a
// destination argument.
func TestMCP_NoneRootLoadsContentOnly(t *testing.T) {
	t.Parallel()
	srv := mrRegistry(t)
	ws, elsewhere := t.TempDir(), t.TempDir()
	env := append(mcpServerEnv(t, srv.BaseURL), "PODIUM_HARNESS=claude-code", cmdharness.MaterializeRootSetting+"=none")
	res := mcpExecIn(t, ws, env,
		toolCall(1, "load_artifact", map[string]any{"id": "team/widget"}),
		toolCall(2, "load_artifact", map[string]any{"id": "team/widget", "destination": elsewhere}))
	for _, id := range []int{1, 2} {
		result := rpcResult(t, res.Stdout, id)
		if e, ok := result["error"]; ok && e != nil {
			t.Fatalf("call %d: %v\nstderr:\n%s", id, e, res.Stderr)
		}
		if mb, _ := result["manifest_body"].(string); !strings.Contains(mb, "Widget agent. body.") {
			t.Errorf("call %d: manifest_body = %q, want the artifact body", id, mb)
		}
		paths, ok := result["materialized_at"].([]any)
		if !ok || len(paths) != 0 {
			t.Errorf("call %d: materialized_at = %#v, want an empty list", id, result["materialized_at"])
		}
	}
	for _, dir := range []string{ws, elsewhere} {
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Errorf("a load under none wrote into %s: %v", dir, entries)
		}
	}
}

// Spec: §6.2, §5.1 — a relative root resolves against the working directory
// at the start, every materialized_at entry is absolute, and ./none names a
// directory called none rather than content-only loads.
func TestMCP_RelativeRootResolvesAgainstTheWorkingDirectory(t *testing.T) {
	t.Parallel()
	srv := mrRegistry(t)
	for _, tc := range []struct{ value, dir string }{
		{"proj", "proj"},
		{"./none", "none"},
	} {
		t.Run(tc.value, func(t *testing.T) {
			ws := t.TempDir()
			env := append(mcpServerEnv(t, srv.BaseURL), "PODIUM_HARNESS=none", cmdharness.MaterializeRootSetting+"="+tc.value)
			res := mcpExecIn(t, ws, env, toolCall(1, "load_artifact", map[string]any{"id": "team/widget"}))
			result := rpcResult(t, res.Stdout, 1)
			if e, ok := result["error"]; ok && e != nil {
				t.Fatalf("load: %v\nstderr:\n%s", e, res.Stderr)
			}
			mustExist(t, filepath.Join(ws, tc.dir, "team", "widget", "ARTIFACT.md"))
			paths, _ := result["materialized_at"].([]any)
			if len(paths) == 0 {
				t.Fatalf("materialized_at empty: %v", result)
			}
			for _, p := range paths {
				s, _ := p.(string)
				if !filepath.IsAbs(s) || !strings.Contains(s, string(filepath.Separator)+tc.dir+string(filepath.Separator)) {
					t.Errorf("materialized_at entry %q is not an absolute path under %s", s, tc.dir)
				}
			}
		})
	}
}

// Spec: §5, §6.6 — the load_artifact schema has no destination argument, and
// a call that passes destination, or the former path alias, writes under
// PODIUM_MATERIALIZE_ROOT and nothing under the path it named.
func TestMCP_DestinationArgumentDoesNotRedirectTheWrite(t *testing.T) {
	t.Parallel()
	srv := mrRegistry(t)
	root, elsewhere, other := t.TempDir(), t.TempDir(), t.TempDir()
	env := append(mcpServerEnv(t, srv.BaseURL), "PODIUM_HARNESS=none", cmdharness.MaterializeRootSetting+"="+root)
	res := mcpExec(t, env,
		rpcReq{ID: 1, Method: "tools/list"},
		toolCall(2, "load_artifact", map[string]any{"id": "team/widget", "destination": elsewhere}),
		toolCall(3, "load_artifact", map[string]any{"id": "team/widget", "path": other}))
	tools, _ := rpcResult(t, res.Stdout, 1)["tools"].([]any)
	found := false
	for _, raw := range tools {
		tool, _ := raw.(map[string]any)
		if tool["name"] != "load_artifact" {
			continue
		}
		found = true
		schema, _ := tool["inputSchema"].(map[string]any)
		props, _ := schema["properties"].(map[string]any)
		for _, key := range []string{"destination", "materialize_root", "path"} {
			if _, has := props[key]; has {
				t.Errorf("load_artifact schema declares %q", key)
			}
		}
	}
	if !found {
		t.Fatalf("tools/list has no load_artifact:\n%s", res.Stdout)
	}
	for _, id := range []int{2, 3} {
		result := rpcResult(t, res.Stdout, id)
		if e, ok := result["error"]; ok && e != nil {
			t.Fatalf("call %d: %v\nstderr:\n%s", id, e, res.Stderr)
		}
		for _, p := range result["materialized_at"].([]any) {
			if s, _ := p.(string); !strings.HasPrefix(s, root+string(filepath.Separator)) {
				t.Errorf("call %d: materialized_at entry %q is not under the configured root", id, s)
			}
		}
	}
	mustExist(t, filepath.Join(root, "team", "widget", "ARTIFACT.md"))
	for _, dir := range []string{elsewhere, other} {
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Errorf("the load wrote under the argument's path %s: %v", dir, entries)
		}
	}
}
