package e2e

// End-to-end coverage for the label of the workspace overlay in podium sync:
// the binary lists and records an overlay-served artifact under `overlay`
// whatever the overlay directory is called, and the layer-change line names
// `overlay` in both directions.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
)

// overlayLabelSteps runs podium sync against registry with an overlay
// directory whose name, layerName, is the ID of the registry layer that
// serves id, and checks the listing, the lock, and the layer-change line of
// each step. env completes each podium sync invocation.
func overlayLabelSteps(t *testing.T, env []string, registry, id, layerName string) {
	t.Helper()
	ovl := filepath.Join(t.TempDir(), layerName)
	testharness.WriteTree(t, ovl, testharness.WriteTreeOption{Path: id + "/ARTIFACT.md",
		Content: "---\ntype: agent\nversion: 9.0.0\ndescription: from-overlay\n---\n\nfrom-overlay\n"})
	target := t.TempDir()
	sync := func(step string, overlayArgs ...string) cliResult {
		t.Helper()
		args := append([]string{"sync", "--registry", registry, "--target", target, "--harness", "none"}, overlayArgs...)
		res := runPodium(t, "", env, args...)
		if res.Exit != 0 {
			t.Fatalf("%s: sync exit=%d stdout=%s stderr=%s", step, res.Exit, res.Stdout, res.Stderr)
		}
		return res
	}
	lockPath := filepath.Join(target, ".podium", "sync.lock")

	sync("registry alone")

	res := sync("overlay replaces", "--overlay", ovl)
	if want := "  - " + id + "  [overlay]\n"; !strings.Contains(res.Stdout, want) {
		t.Errorf("overlay replaces: stdout lacks %q:\n%s", want, res.Stdout)
	}
	if want := id + ": served from overlay (was " + layerName + ")\n"; res.Stderr != want {
		t.Errorf("overlay replaces: stderr = %q, want %q", res.Stderr, want)
	}
	if lock := readFile(t, lockPath); !strings.Contains(lock, "layer: overlay") || strings.Contains(lock, "layer: "+layerName) {
		t.Errorf("overlay replaces: lock does not record the overlay alone:\n%s", lock)
	}

	if res := sync("overlay again", "--overlay", ovl); strings.Contains(res.Stderr, "served from") {
		t.Errorf("overlay again: stderr = %q, want no layer-change line", res.Stderr)
	}

	if err := os.RemoveAll(filepath.Join(ovl, filepath.FromSlash(id))); err != nil {
		t.Fatal(err)
	}
	res = sync("overlay package removed", "--overlay", ovl)
	if want := id + ": served from " + layerName + " (was overlay)\n"; res.Stderr != want {
		t.Errorf("overlay package removed: stderr = %q, want %q", res.Stderr, want)
	}
	if want := "  - " + id + "  [" + layerName + "]\n"; !strings.Contains(res.Stdout, want) {
		t.Errorf("overlay package removed: stdout lacks %q:\n%s", want, res.Stdout)
	}
}

// Spec: §6.4 (Overlay layer label), §7.5, §7.5.3, §13.11.3 — a
// filesystem-source podium sync with an overlay directory named team, the
// ID of the registry layer that serves the artifact, lists and records the
// overlay's copy under `overlay` and reports the move in both directions.
func TestSyncOverlayLabel_FilesystemSource_E2E(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config":               "multi_layer: true\nlayer_order:\n  - org-defaults\n  - team\n",
		"org-defaults/.layer-config":     "visibility:\n  public: true\n",
		"team/.layer-config":             "visibility:\n  public: true\n",
		"team/ops/x/ARTIFACT.md":         "---\ntype: agent\nversion: 1.0.0\ndescription: from-team\n---\n\nfrom-team\n",
		"org-defaults/ops/y/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: other\n---\n\nother\n",
	})
	overlayLabelSteps(t, []string{"HOME=" + t.TempDir()}, reg, "ops/x", "team")
}

// Spec: §6.4 (Overlay layer label), §7.5, §7.5.3 — a server-source podium
// sync with an overlay directory named shared, the ID of the registry layer
// that serves the artifact, lists and records the overlay's copy under
// `overlay` and reports the move in both directions.
func TestSyncOverlayLabel_ServerSource_E2E(t *testing.T) {
	t.Parallel()
	base, home, bob := lcE2EServer(t)
	overlayLabelSteps(t, lcClientEnv(t, home, bob), base, "finance/ap/pay-invoice", "shared")
}
