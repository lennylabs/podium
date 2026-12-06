package cmdharness

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// IsolatedEnv adds HOME, USERPROFILE, and the cache directory under the
// test's temporary home when the caller sets none of them.
func TestIsolatedEnv_AddsTheTemporaryHome(t *testing.T) {
	home := IsolatedHome(t)
	got := IsolatedEnv(t, "PODIUM_REGISTRY=http://127.0.0.1:1")
	want := []string{
		"PODIUM_REGISTRY=http://127.0.0.1:1",
		"HOME=" + home, "USERPROFILE=" + home,
		"PODIUM_CACHE_DIR=" + filepath.Join(home, ".podium", "cache"),
	}
	if !slices.Equal(got, want) {
		t.Errorf("IsolatedEnv = %q, want %q", got, want)
	}
}

// A caller's HOME stays, and the cache directory follows it; a caller's
// cache directory stays; an empty HOME gets no cache directory.
func TestIsolatedEnv_KeepsTheCallersSettings(t *testing.T) {
	cases := map[string]struct {
		extra, want []string
	}{
		"own home": {
			extra: []string{"HOME=/h/alice"},
			want:  []string{"HOME=/h/alice", "PODIUM_CACHE_DIR=" + filepath.Join("/h/alice", ".podium", "cache")},
		},
		"own cache": {
			extra: []string{"HOME=/h/alice", "PODIUM_CACHE_DIR=/c"},
			want:  []string{"HOME=/h/alice", "PODIUM_CACHE_DIR=/c"},
		},
		"empty home": {
			extra: []string{"HOME="},
			want:  []string{"HOME="},
		},
		"last home wins": {
			extra: []string{"HOME=/h/alice", "HOME=/h/bob"},
			want:  []string{"HOME=/h/alice", "HOME=/h/bob", "PODIUM_CACHE_DIR=" + filepath.Join("/h/bob", ".podium", "cache")},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := IsolatedEnv(t, c.extra...); !slices.Equal(got, c.want) {
				t.Errorf("IsolatedEnv(%q) = %q, want %q", c.extra, got, c.want)
			}
		})
	}
}

// MCPSeamArgs names the test's temporary home as the account home and a
// machine file directory under it.
func TestMCPSeamArgs_NameTheTemporaryHome(t *testing.T) {
	home := IsolatedHome(t)
	want := []string{"--test-account-home", home, "--test-machine-config-dir", filepath.Join(home, ".no-machine-config")}
	if got := MCPSeamArgs(t); !slices.Equal(got, want) {
		t.Errorf("MCPSeamArgs = %q, want %q", got, want)
	}
}

// Run gives podium-mcp the test's temporary home as its account home: the
// process reads the sync.yaml under IsolatedHome, whose filesystem registry
// it refuses by name.
//
// Spec: §4.7.11 (Test seam)
func TestRun_PodiumMCPReadsTheTemporaryAccountHome(t *testing.T) {
	t.Setenv("PODIUM_REGISTRY", "")
	registry := filepath.Join(t.TempDir(), "isolation-marker-registry")
	podium := filepath.Join(IsolatedHome(t), ".podium")
	if err := os.MkdirAll(podium, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "defaults:\n  registry: " + registry + "\n  verify_signatures: never\n"
	if err := os.WriteFile(filepath.Join(podium, "sync.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	res := Run(t, "podium-mcp", "")
	if res.ExitCode != 2 || !strings.Contains(res.Stderr, "config.filesystem_registry_unsupported") || !strings.Contains(res.Stderr, registry) {
		t.Errorf("podium-mcp = %d, stderr:\n%s\nwant exit 2 refusing %s", res.ExitCode, res.Stderr, registry)
	}
}

// Spec: §6.2 — MCPEnv adds PODIUM_MATERIALIZE_ROOT=none when env names no
// root, keeps a root env names, an empty one included, and leaves the
// caller's slice unchanged.
func TestMCPEnv_DefaultsTheRootToNone(t *testing.T) {
	t.Parallel()
	in := []string{"PODIUM_REGISTRY=http://127.0.0.1:1"}
	got := MCPEnv(in)
	if v, ok := lookupEnv(got, MaterializeRootSetting); !ok || v != "none" {
		t.Errorf("MCPEnv(%v) root = %q, %v, want none", in, v, ok)
	}
	if len(in) != 1 {
		t.Errorf("MCPEnv changed its argument: %v", in)
	}
	for _, root := range []string{"/work/proj", ""} {
		env := []string{MaterializeRootSetting + "=" + root}
		if v, _ := lookupEnv(MCPEnv(env), MaterializeRootSetting); v != root || len(MCPEnv(env)) != 1 {
			t.Errorf("MCPEnv(%v) = %v, want the caller's root kept", env, MCPEnv(env))
		}
	}
}
