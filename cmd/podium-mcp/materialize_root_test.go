package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/sign"
)

// Spec: §6.2 — an empty value refuses with errMaterializeRootUnset, none
// selects content-only loads (an empty root), ./none names a directory, and
// a relative path resolves against the working directory.
func TestResolveMaterializeRoot(t *testing.T) {
	wd := t.TempDir()
	t.Chdir(wd) // relative values resolve against this dir; not parallel-safe
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	abs := filepath.Join(t.TempDir(), "proj")
	cases := []struct {
		raw, want string
		refused   bool
	}{
		{raw: "", refused: true},
		{raw: "none", want: ""},
		{raw: "./none", want: filepath.Join(cwd, "none")},
		{raw: "none/", want: filepath.Join(cwd, "none")},
		{raw: ".", want: cwd},
		{raw: "rel/sub", want: filepath.Join(cwd, "rel", "sub")},
		{raw: abs, want: abs},
	}
	for _, c := range cases {
		got, err := resolveMaterializeRoot(c.raw, materializeRootEnvSource)
		if c.refused {
			if err != errMaterializeRootUnset {
				t.Errorf("resolveMaterializeRoot(%q) error = %v, want errMaterializeRootUnset", c.raw, err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("resolveMaterializeRoot(%q) = %q, %v, want %q", c.raw, got, err, c.want)
		}
	}
}

// Spec: §6.2 — a value with leading or trailing whitespace, a whitespace-only
// value, and a value that equals none when case is ignored but is not none
// refuse with config.invalid naming the value.
func TestResolveMaterializeRoot_RefusesTypingErrors(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{" ", "none ", " none", "\tproj", "proj\n", "NONE", "None", "nOnE"} {
		_, err := resolveMaterializeRoot(raw, materializeRootEnvSource)
		if err == nil {
			t.Errorf("resolveMaterializeRoot(%q) = nil error, want a refusal", raw)
			continue
		}
		msg := err.Error()
		if !strings.HasPrefix(msg, "config.invalid: PODIUM_MATERIALIZE_ROOT ") || !strings.Contains(msg, strconv.Quote(raw)) {
			t.Errorf("resolveMaterializeRoot(%q) error = %q, want config.invalid naming the value", raw, msg)
		}
	}
}

// Spec: §6.2 — an empty --materialize-root flag or materialize-root
// configuration-file key counts as unset, so a root from a lower-precedence
// source still applies, and a set flag still wins.
func TestApplyFlagsAndConfig_EmptyMaterializeRootIsUnset(t *testing.T) {
	t.Setenv("PODIUM_CONFIG", "")
	cfgFile := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(cfgFile, []byte("materialize-root: \"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	nullFile := filepath.Join(t.TempDir(), "n.yaml")
	if err := os.WriteFile(nullFile, []byte("materialize-root:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"empty flag", []string{"--materialize-root="}, "/env"},
		{"empty flag, separate value", []string{"--materialize-root", ""}, "/env"},
		{"empty config key", []string{"--config", cfgFile}, "/env"},
		{"null config key", []string{"--config", nullFile}, "/env"},
		{"set flag over empty key", []string{"--config", cfgFile, "--materialize-root=/flag"}, "/flag"},
	} {
		c := &config{materializeRoot: "/env"}
		if err := applyFlagsAndConfig(c, tc.args); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if c.materializeRoot != tc.want {
			t.Errorf("%s: materializeRoot = %q, want %q", tc.name, c.materializeRoot, tc.want)
		}
	}
}

// Spec: §6.2 — a refusal of a whitespace or miscased value names the setting
// that supplied it: the flag, the configuration-file key with its path, or the
// variable. A valid variable under a bad flag or key does not take the blame,
// and an empty flag leaves the variable as the source.
func TestApplyFlagsAndConfig_RecordsTheMaterializeRootSource(t *testing.T) {
	t.Setenv("PODIUM_CONFIG", "")
	badKey := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(badKey, []byte("materialize-root: NONE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	keySource := "the materialize-root configuration-file key (" + badKey + ")"
	for _, tc := range []struct {
		name, env string
		args      []string
		want      string
	}{
		{"bad flag over a valid variable", "none", []string{"--materialize-root= none"}, `config.invalid: the --materialize-root flag " none" has leading or trailing whitespace`},
		{"bad key over a valid variable", "none", []string{"--config", badKey}, "config.invalid: " + keySource + ` "NONE" is not none`},
		{"bad variable under an empty flag", "None", []string{"--materialize-root="}, `config.invalid: PODIUM_MATERIALIZE_ROOT "None" is not none`},
	} {
		c := &config{materializeRoot: tc.env, materializeRootSource: materializeRootEnvSource}
		if err := applyFlagsAndConfig(c, tc.args); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		_, err := resolveMaterializeRoot(c.materializeRoot, c.materializeRootSource)
		if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want prefix %q", tc.name, err, tc.want)
		}
	}
}

// Spec: §6.2, §6.9 — the refusal of an unset root carries config.invalid,
// says the variable is required, gives the project-directory form and the
// none form with an example of each, and points to the upgrade notes.
func TestErrMaterializeRootUnset_Message(t *testing.T) {
	t.Parallel()
	msg := errMaterializeRootUnset.Error()
	for _, want := range []string{
		"config.invalid",
		"PODIUM_MATERIALIZE_ROOT is required",
		"the variable, the --materialize-root flag, and the materialize-root configuration-file key are all unset or empty",
		"PODIUM_MATERIALIZE_ROOT=/path/to/project",
		"PODIUM_MATERIALIZE_ROOT=.",
		"PODIUM_MATERIALIZE_ROOT=none",
		"Claude Desktop",
		materializeRootUpgradeNotes,
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q lacks %q", msg, want)
		}
	}
}

// Spec: §6.2 — loadConfig refuses an unset and an empty root with
// config.invalid before any other check, and resolves a value from the
// --materialize-root flag as from the variable.
func TestLoadConfig_MaterializeRootRequired(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  bool
	}{{"unset", false}, {"empty", true}} {
		t.Run(tc.name, func(t *testing.T) {
			hermetic(t)
			t.Setenv("PODIUM_REGISTRY", "http://127.0.0.1:1")
			// t.Setenv restores the variable after the case, also when
			// the unset case removes it.
			t.Setenv("PODIUM_MATERIALIZE_ROOT", "")
			if !tc.set {
				if err := os.Unsetenv("PODIUM_MATERIALIZE_ROOT"); err != nil {
					t.Fatal(err)
				}
			}
			_, err := loadConfig(testPaths(t))
			if err != errMaterializeRootUnset {
				t.Fatalf("loadConfig error = %v, want errMaterializeRootUnset", err)
			}
		})
	}
	t.Run("relative value resolves at the start", func(t *testing.T) {
		hermetic(t)
		t.Setenv("PODIUM_REGISTRY", "http://127.0.0.1:1")
		t.Setenv("PODIUM_MATERIALIZE_ROOT", "proj")
		cwd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := loadConfig(testPaths(t))
		if err != nil {
			t.Fatalf("loadConfig: %v", err)
		}
		if want := filepath.Join(cwd, "proj"); cfg.materializeRoot != want {
			t.Errorf("materializeRoot = %q, want %q", cfg.materializeRoot, want)
		}
	})
	t.Run("none selects content-only loads", func(t *testing.T) {
		hermetic(t)
		t.Setenv("PODIUM_REGISTRY", "http://127.0.0.1:1")
		cfg, err := loadConfig(testPaths(t))
		if err != nil {
			t.Fatalf("loadConfig: %v", err)
		}
		if cfg.materializeRoot != "" {
			t.Errorf("materializeRoot = %q, want empty under none", cfg.materializeRoot)
		}
	})
}

// widgetRegistry serves one agent artifact on every request.
func widgetRegistry(t *testing.T) *httptest.Server {
	t.Helper()
	body := loadArtifactJSON(t, map[string]any{
		"id": "acme/widget", "type": "agent", "version": "1.0.0",
		"manifest_body": "body", "frontmatter": "---\ntype: agent\n---\n",
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Spec: §6.6 — the load_artifact arguments carry no destination: a call that
// passes destination, or the former materialize_root and path aliases, writes
// under the configured root and nothing under the path it named.
func TestLoadArtifact_DestinationArgumentDoesNotRedirect(t *testing.T) {
	t.Parallel()
	srv := widgetRegistry(t)
	root := t.TempDir()
	s := newTestServer(t, &config{registry: srv.URL, harness: "none", materializeRoot: root, verifyPolicy: sign.PolicyNever})
	for _, key := range []string{"destination", "materialize_root", "path"} {
		elsewhere := t.TempDir()
		out, _ := s.loadArtifact(map[string]any{"id": "acme/widget", key: elsewhere}).(map[string]any)
		paths, _ := out["materialized_at"].([]string)
		if len(paths) == 0 {
			t.Fatalf("%s: materialized_at empty: %v", key, out)
		}
		for _, p := range paths {
			if !strings.HasPrefix(p, root+string(filepath.Separator)) {
				t.Errorf("%s: materialized path %q is not under the configured root %q", key, p, root)
			}
		}
		if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
			t.Errorf("%s: the load wrote under the argument's path: %v", key, entries)
		}
	}
}

// Spec: §6.6 — under none (an empty resolved root) a load returns the
// manifest content with an empty materialized_at, runs no hook, and writes
// nothing: no artifact file and no output record.
func TestLoadArtifact_NoneReturnsContentAndWritesNothing(t *testing.T) {
	wd := t.TempDir()
	t.Chdir(wd) // a stray relative write would land here; not parallel-safe
	srv := widgetRegistry(t)
	root, err := resolveMaterializeRoot(materializeRootNone, materializeRootEnvSource)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	s := newTestServer(t, &config{registry: srv.URL, harness: "claude-code", materializeRoot: root, verifyPolicy: sign.PolicyNever})
	s.hooks = append(s.hooks, tagHook{tag: "H", order: &order})
	out, _ := s.loadArtifact(map[string]any{"id": "acme/widget", "destination": wd}).(map[string]any)
	if out["manifest_body"] != "body" || out["id"] != "acme/widget" {
		t.Fatalf("result = %v, want the manifest content", out)
	}
	if paths, ok := out["materialized_at"].([]string); !ok || len(paths) != 0 {
		t.Errorf("materialized_at = %#v, want an empty list", out["materialized_at"])
	}
	if len(order) != 0 {
		t.Errorf("a hook ran under none: %v", order)
	}
	if entries, _ := os.ReadDir(wd); len(entries) != 0 {
		t.Errorf("the load wrote under none: %v", entries)
	}
}
