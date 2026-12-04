package cmdharness

import (
	"path/filepath"
	"slices"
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
