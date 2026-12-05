package sync

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// overlayLabelSource is one registry source of the overlay label tests: a
// registry in which the layers alice-personal and team both hold ops/x, and
// alice-personal serves it.
type overlayLabelSource struct {
	path     string
	delivery DeliveryCheckFunc
}

// overlayLabelFilesystem writes a filesystem registry whose layer order puts
// alice-personal above team.
func overlayLabelFilesystem(t *testing.T) overlayLabelSource {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		".registry-config":                 "multi_layer: true\nlayer_order:\n  - team\n  - alice-personal\n",
		"team/.layer-config":               "visibility:\n  public: true\n",
		"alice-personal/.layer-config":     "visibility:\n  public: true\n",
		"team/ops/x/ARTIFACT.md":           strings.Replace(agentArtifactSrc, "Glossary body.", "Body of team.", 1),
		"alice-personal/ops/x/ARTIFACT.md": strings.Replace(agentArtifactSrc, "Glossary body.", "Body of alice-personal.", 1),
		"alice-personal/ops/y/ARTIFACT.md": agentArtifactSrc,
	}
	for rel, body := range files {
		writeOverlayLabelFile(t, filepath.Join(root, rel), body)
	}
	return overlayLabelSource{path: root}
}

// overlayLabelServer starts a 0.8.0 registry stub that serves the same
// copies as overlayLabelFilesystem.
func overlayLabelServer(t *testing.T) overlayLabelSource {
	t.Helper()
	stub := &copiesStub{
		serving: map[string]string{"ops/x": "alice-personal", "ops/y": "alice-personal"},
		copies: map[string]map[string]stubArtifact{
			"alice-personal": {"ops/x": agentCopy("alice-personal"), "ops/y": agentCopy("alice-personal")},
			"team":           {"ops/x": agentCopy("team")},
		},
		overrides: map[string][]string{"ops/x": {"team"}},
	}
	return overlayLabelSource{path: stub.start(t), delivery: neverDelivery}
}

func writeOverlayLabelFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Spec: §6.4 (Overlay layer label), §7.5, §7.5.3, §13.11.3 — podium sync
// labels the workspace overlay `overlay` whatever the overlay directory is
// called, for a server source and a filesystem source alike. An overlay
// directory named team, beside a registry layer team, is listed and recorded
// in the lock as `overlay`; the layer-change line reports the overlay
// replacing the previous copy, nothing when the overlay serves the same IDs
// again, the registry's team copy replacing the overlay when a qualified
// include selects it, and the serving layer returning when the overlay
// package goes away.
func TestRun_OverlayLabelWhateverTheDirectoryName(t *testing.T) {
	t.Parallel()
	for name, source := range map[string]func(*testing.T) overlayLabelSource{
		"filesystem source": overlayLabelFilesystem,
		"server source":     overlayLabelServer,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := source(t)
			ovl := filepath.Join(t.TempDir(), "team")
			writeOverlayLabelFile(t, filepath.Join(ovl, "ops", "x", "ARTIFACT.md"),
				strings.Replace(agentArtifactSrc, "Glossary body.", "Body of the overlay.", 1))
			target := t.TempDir()
			run := func(step string, overlayPath string, include ...string) *Result {
				t.Helper()
				res, err := Run(Options{RegistryPath: src.path, Delivery: src.delivery, Target: target,
					AdapterID: "none", OverlayPath: overlayPath, Scope: ScopeFilter{Include: include}})
				if err != nil {
					t.Fatalf("%s: Run: %v", step, err)
				}
				return res
			}
			changes := func(step string, res *Result, want []LayerChange) {
				t.Helper()
				if !reflect.DeepEqual(res.LayerChanges, want) {
					t.Errorf("%s: layer changes = %+v, want %+v", step, res.LayerChanges, want)
				}
			}

			run("registry alone", "")

			res := run("overlay replaces", ovl)
			if got := layersOf(res)["ops/x"]; got != "overlay" {
				t.Errorf("listing labels ops/x %q, want overlay", got)
			}
			if got := lockLayers(t, target)["ops/x"]; got != "overlay" {
				t.Errorf("lock records ops/x under %q, want overlay", got)
			}
			if got := layersOf(res)["ops/y"]; got != "alice-personal" {
				t.Errorf("listing labels ops/y %q, want alice-personal", got)
			}
			changes("overlay replaces", res, []LayerChange{{ID: "ops/x", Layer: "overlay", Previous: "alice-personal"}})

			changes("overlay again", run("overlay again", ovl), nil)

			// The override checklist and its re-materialization read the
			// same view, so they label the overlay the same way.
			view, err := ResolveEffectiveView(Options{RegistryPath: src.path, Delivery: src.delivery, Target: target, OverlayPath: ovl})
			if err != nil {
				t.Fatalf("ResolveEffectiveView: %v", err)
			}
			for _, a := range view {
				if a.ID == "ops/x" && a.Layer != "overlay" {
					t.Errorf("effective view labels ops/x %q, want overlay", a.Layer)
				}
			}
			ov, err := Override(OverrideOptions{Target: target, Remove: []string{"ops/y"}, RegistryPath: src.path,
				AdapterID: "none", Delivery: src.delivery, OverlayPath: ovl})
			if err != nil {
				t.Fatalf("Override: %v", err)
			}
			changes("override", ov.Materialized, nil)
			if got := lockLayers(t, target)["ops/x"]; got != "overlay" {
				t.Errorf("override: lock records ops/x under %q, want overlay", got)
			}

			res = run("qualified team copy", ovl, "ops/x@layer:team", "ops/y")
			if got := lockLayers(t, target)["ops/x"]; got != "team" {
				t.Errorf("qualified include: lock records ops/x under %q, want team", got)
			}
			changes("qualified team copy", res, []LayerChange{{ID: "ops/x", Layer: "team", Previous: "overlay"}})

			run("overlay back", ovl)
			if err := os.RemoveAll(filepath.Join(ovl, "ops", "x")); err != nil {
				t.Fatal(err)
			}
			res = run("overlay package removed", ovl)
			changes("overlay package removed", res, []LayerChange{{ID: "ops/x", Layer: "alice-personal", Previous: "overlay"}})
			if got := lockLayers(t, target)["ops/x"]; got != "alice-personal" {
				t.Errorf("after removal: lock records ops/x under %q, want alice-personal", got)
			}
		})
	}
}
