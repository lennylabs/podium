package filesystem

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
)

// Spec: §13.11.1 Directory Layout — when .registry-config is absent, the
// path is a single local-source layer rooted at the path itself.
func TestOpen_NoConfig_SingleLayerMode(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{
			Path: "greetings/hello-world/SKILL.md",
			Content: `---
name: hello-world
description: Say hello.
---

Body.
`,
		},
	)
	reg, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if reg.Mode != ModeSingleLayer {
		t.Errorf("Mode = %s, want single-layer", reg.Mode)
	}
	if len(reg.Layers) != 1 {
		t.Fatalf("Layers length = %d, want 1", len(reg.Layers))
	}
	if reg.Layers[0].Path != root {
		t.Errorf("Layer path = %q, want %q", reg.Layers[0].Path, root)
	}
	if reg.Layers[0].ID != filepath.Base(root) {
		t.Errorf("Layer ID = %q, want %q", reg.Layers[0].ID, filepath.Base(root))
	}
}

// Spec: §13.11.1 — multi_layer: false in .registry-config is equivalent to
// no config: the path is a single layer.
func TestOpen_MultiLayerFalse_SingleLayerMode(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{
			Path:    ".registry-config",
			Content: "multi_layer: false\n",
		},
	)
	reg, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if reg.Mode != ModeSingleLayer {
		t.Errorf("Mode = %s, want single-layer", reg.Mode)
	}
}

// Spec: §13.11.1 — multi_layer: true treats each subdirectory as a layer;
// alphabetical order in the absence of layer_order.
func TestOpen_MultiLayer_AlphabeticalOrder(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{
			Path:    ".registry-config",
			Content: "multi_layer: true\n",
		},
		testharness.WriteTreeOption{
			Path:    "team-shared/greetings/hello/ARTIFACT.md",
			Content: "---\ntype: skill\nversion: 1.0.0\n---\nbody\n",
		},
		testharness.WriteTreeOption{
			Path:    "personal/notes/x/ARTIFACT.md",
			Content: "---\ntype: agent\nversion: 1.0.0\n---\nbody\n",
		},
	)
	reg, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if reg.Mode != ModeMultiLayer {
		t.Errorf("Mode = %s, want multi-layer", reg.Mode)
	}
	want := []string{"personal", "team-shared"}
	if len(reg.Layers) != len(want) {
		t.Fatalf("got %d layers, want %d", len(reg.Layers), len(want))
	}
	for i, w := range want {
		if reg.Layers[i].ID != w {
			t.Errorf("Layers[%d].ID = %q, want %q", i, reg.Layers[i].ID, w)
		}
	}
}

// Spec: §13.11.1 — layer_order: in .registry-config overrides alphabetical
// order; layers listed in layer_order: come first in declared order.
func TestOpen_MultiLayer_LayerOrderRespected(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{
			Path: ".registry-config",
			Content: `multi_layer: true
layer_order:
  - team-shared
  - personal
`,
		},
		testharness.WriteTreeOption{
			Path:    "team-shared/x/ARTIFACT.md",
			Content: "---\ntype: skill\nversion: 1.0.0\n---\nbody\n",
		},
		testharness.WriteTreeOption{
			Path:    "personal/y/ARTIFACT.md",
			Content: "---\ntype: skill\nversion: 1.0.0\n---\nbody\n",
		},
		testharness.WriteTreeOption{
			Path:    "extras/z/ARTIFACT.md",
			Content: "---\ntype: skill\nversion: 1.0.0\n---\nbody\n",
		},
	)
	reg, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	want := []string{"team-shared", "personal", "extras"}
	if len(reg.Layers) != len(want) {
		t.Fatalf("got %d layers, want %d", len(reg.Layers), len(want))
	}
	for i, w := range want {
		if reg.Layers[i].ID != w {
			t.Errorf("Layers[%d].ID = %q, want %q", i, reg.Layers[i].ID, w)
		}
	}
}

// Spec: §13.10 --layer-path modes — multi_layer: true with manifest files
// at the top level of <path> fails with config.layer_path_ambiguous.
// Matrix: §6.10 (config.layer_path_ambiguous)
func TestOpen_MultiLayer_AmbiguousFails(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{
			Path:    ".registry-config",
			Content: "multi_layer: true\n",
		},
		testharness.WriteTreeOption{
			Path:    "ARTIFACT.md",
			Content: "---\ntype: skill\nversion: 1.0.0\n---\nbody\n",
		},
	)
	_, err := Open(root)
	if !errors.Is(err, ErrLayerPathAmbiguous) {
		t.Fatalf("got %v, want ErrLayerPathAmbiguous", err)
	}
	// spec: §13.10 — the surfaced error names the documented
	// config.layer_path_ambiguous code and the conflicting manifest path.
	if got := err.Error(); !strings.Contains(got, "config.layer_path_ambiguous") {
		t.Errorf("error %q missing config.layer_path_ambiguous code", got)
	}
	if got := err.Error(); !strings.Contains(got, "ARTIFACT.md") {
		t.Errorf("error %q does not name the conflicting manifest", got)
	}
}

// Spec: §13.11.1 — invalid YAML in .registry-config fails with
// ErrConfigInvalid (config.invalid namespace from §6.10).
// Matrix: §6.10 (config.invalid)
func TestOpen_InvalidConfig(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{
			Path:    ".registry-config",
			Content: "multi_layer: [not a bool",
		},
	)
	_, err := Open(root)
	if !errors.Is(err, ErrConfigInvalid) {
		t.Fatalf("got %v, want ErrConfigInvalid", err)
	}
}

// Spec: §13.11 — a missing path returns ErrConfigMissing rather than a raw
// os error, so callers can map it to the structured error envelope.
func TestOpen_MissingPath(t *testing.T) {
	t.Parallel()
	_, err := Open(filepath.Join(t.TempDir(), "does-not-exist"))
	if !errors.Is(err, ErrConfigMissing) {
		t.Fatalf("got %v, want ErrConfigMissing", err)
	}
}

// Spec: §13.11.1 — dot-directories (.git, .ci) are not treated as layers
// in multi-layer mode.
func TestOpen_MultiLayer_SkipsDotDirs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{
			Path:    ".registry-config",
			Content: "multi_layer: true\n",
		},
		testharness.WriteTreeOption{
			Path:    ".git/HEAD",
			Content: "ref: refs/heads/main\n",
		},
		testharness.WriteTreeOption{
			Path:    "team-shared/x/ARTIFACT.md",
			Content: "---\ntype: skill\nversion: 1.0.0\n---\nbody\n",
		},
	)
	reg, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if len(reg.Layers) != 1 || reg.Layers[0].ID != "team-shared" {
		t.Errorf("got layers %+v, want one (team-shared)", reg.Layers)
	}
}

// Spec: §13.10 (--layer-path modes), §13.12 — CheckRoot refuses a path that
// does not exist and one that is not a directory with Open's error, and
// accepts a directory.
func TestCheckRoot_MatchesOpen(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(dir, "absent"), file} {
		_, openErr := Open(path)
		err := CheckRoot(path)
		if !errors.Is(err, ErrConfigMissing) || openErr == nil || err.Error() != openErr.Error() {
			t.Errorf("CheckRoot(%q) = %v, want Open's error %v", path, err, openErr)
		}
	}
	if err := CheckRoot(dir); err != nil {
		t.Errorf("CheckRoot(directory) = %v, want nil", err)
	}
	// A stat that fails for another reason than absence is returned as the
	// stat reported it, not as ErrConfigMissing.
	locked := filepath.Join(dir, "locked")
	if err := os.Mkdir(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	if _, err := os.Stat(filepath.Join(locked, "x")); err == nil || os.IsNotExist(err) {
		t.Skip("the process can traverse a mode-000 directory, as root can")
	}
	if err := CheckRoot(filepath.Join(locked, "x")); err == nil || errors.Is(err, ErrConfigMissing) {
		t.Errorf("CheckRoot(path under an untraversable directory) = %v, want the stat error", err)
	}
}
