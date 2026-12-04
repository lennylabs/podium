package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Spec: §7.8 (Plugin composition), §7.5.1 (Layer-qualified includes),
// §13.11.3 — a marketplace render resolves each plugin's includes on their
// own: a plugin with an unqualified include declared before a plugin whose
// qualified include names the overridden layer renders the serving copy of
// the ID, and with the order reversed the qualified plugin renders the named
// layer's copy.
func TestMarketplaceRender_PluginIncludesResolveIndependently(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config":                 "multi_layer: true\nlayer_order: [layer-a, layer-b]\n",
		"layer-a/shared/thing/ARTIFACT.md": agentArtifact("from-layer-a"),
		"layer-b/shared/thing/ARTIFACT.md": agentArtifact("from-layer-b"),
	})
	for _, c := range []struct {
		name, plugins, plugin, want string
	}{
		{"unqualified plugin first",
			"      - name: wide\n        include: [\"shared/**\"]\n      - name: pinned\n        include: [\"shared/thing@layer:layer-a\"]\n",
			"wide", "from-layer-b"},
		{"qualified plugin first",
			"      - name: pinned\n        include: [\"shared/thing@layer:layer-a\"]\n      - name: wide\n        include: [\"shared/**\"]\n",
			"pinned", "from-layer-a"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ws := t.TempDir()
			workdir := filepath.Join(ws, "out")
			podiumDir := filepath.Join(ws, ".podium")
			if err := os.MkdirAll(podiumDir, 0o755); err != nil {
				t.Fatal(err)
			}
			cfg := "defaults:\n  registry: " + reg + "\n" +
				"targets:\n  - id: m\n    kind: marketplace\n    target: " + workdir + "\n    harnesses: [claude-code]\n" +
				"    git:\n      remote: git@example.com:acme/agents.git\n      branch: main\n" +
				"    plugins:\n" + c.plugins
			path := filepath.Join(podiumDir, "sync.yaml")
			if err := os.WriteFile(path, []byte(cfg), 0o644); err != nil {
				t.Fatal(err)
			}
			res := runPodium(t, ws, []string{"HOME=" + t.TempDir()}, "sync", "--config", path)
			if res.Exit != 0 {
				t.Fatalf("render exit=%d stderr=%s", res.Exit, res.Stderr)
			}
			files := readTreeFiltered(t, workdir)
			var found []string
			for p, content := range files {
				if strings.Contains(p, "thing") {
					found = append(found, p)
					if !strings.Contains(p, "/"+c.plugin+"/") || !strings.Contains(content, "description: "+c.want) {
						t.Errorf("%s holds %q, want the %s copy under plugin %s", p, content, c.want, c.plugin)
					}
				}
			}
			if len(found) == 0 {
				t.Fatalf("the render wrote no file of shared/thing: %v", keysOf(files))
			}
		})
	}
}
