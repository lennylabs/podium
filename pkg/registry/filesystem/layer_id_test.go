package filesystem

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mkdirs creates each directory under root.
func mkdirs(t *testing.T, root string, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// multiLayerRoot returns a filesystem-registry root holding dirs.
func multiLayerRoot(t *testing.T, dirs ...string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, configFileName), []byte("multi_layer: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mkdirs(t, root, dirs...)
	return root
}

// Spec: §4.6 (Layer IDs), §13.10, §13.11.1 — a single-layer path and each
// layer directory of a filesystem registry take the derived ID of their
// directory name, and layer_order still names directories.
func TestOpen_DerivesLayerIDs(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	mkdirs(t, parent, "My Skills")
	reg, err := Open(filepath.Join(parent, "My Skills"))
	if err != nil {
		t.Fatalf("Open single layer: %v", err)
	}
	if got := reg.Layers[0].ID; got != "my-skills" {
		t.Errorf("single-layer ID = %q, want my-skills", got)
	}

	root := multiLayerRoot(t, "Personal", ".hidden", "team-shared", "café menu")
	if err := os.WriteFile(filepath.Join(root, configFileName), []byte("multi_layer: true\nlayer_order: [team-shared, Personal]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reg, err = Open(root)
	if err != nil {
		t.Fatalf("Open multi layer: %v", err)
	}
	var ids []string
	for _, l := range reg.Layers {
		ids = append(ids, l.ID)
	}
	if got := strings.Join(ids, ","); got != "team-shared,personal,caf-menu" {
		t.Errorf("layer IDs = %s, want team-shared,personal,caf-menu", got)
	}
}

// Spec: §4.6 (Layer IDs) — a directory name whose derived ID is empty or the
// reserved ID, and two layer directories with one derived ID, are refused
// with config.invalid; the overlay keeps its directory name.
func TestOpen_RefusesUnderivableLayerIDs(t *testing.T) {
	t.Parallel()
	for name, root := range map[string]string{
		"empty":     multiLayerRoot(t, "日本"),
		"reserved":  multiLayerRoot(t, "Overlay"),
		"collision": multiLayerRoot(t, "team a", "team-a"),
	} {
		_, err := Open(root)
		if !errors.Is(err, ErrLayerID) || !strings.HasPrefix(err.Error(), "config.invalid") {
			t.Errorf("%s: Open = %v, want ErrLayerID leading with config.invalid", name, err)
		}
	}
	parent := t.TempDir()
	mkdirs(t, parent, "overlay")
	if _, err := Open(filepath.Join(parent, "overlay")); !errors.Is(err, ErrLayerID) {
		t.Errorf("a single-layer path named overlay = %v, want ErrLayerID", err)
	}
	reg, err := OpenOverlay(filepath.Join(parent, "overlay"))
	if err != nil || reg.Layers[0].ID != "overlay" {
		t.Errorf("OpenOverlay = %+v, %v; want the overlay directory name kept", reg, err)
	}
}

// Spec: §4.6 (Layer IDs) — podium lint refuses no directory name: a layer
// takes its derived ID where one exists and no other directory derives it,
// and keeps its directory name otherwise.
func TestOpenForLint_RefusesNoDirectoryName(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	mkdirs(t, parent, "overlay", "日本")
	for _, name := range []string{"overlay", "日本"} {
		reg, err := OpenForLint(filepath.Join(parent, name))
		if err != nil || reg.Layers[0].ID != name {
			t.Errorf("OpenForLint(%s) = %+v, %v; want the directory name kept", name, reg, err)
		}
	}
	reg, err := OpenForLint(multiLayerRoot(t, "Personal", "team a", "team-a"))
	if err != nil {
		t.Fatalf("OpenForLint: %v", err)
	}
	var ids []string
	for _, l := range reg.Layers {
		ids = append(ids, l.ID)
	}
	if got := strings.Join(ids, ","); got != "personal,team a,team-a" {
		t.Errorf("layer IDs = %s, want personal,team a,team-a", got)
	}
}
