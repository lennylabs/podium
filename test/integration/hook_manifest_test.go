package integration

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

// Spec: §4.1 (Unparseable manifests), §6.6, §7.3.1 — a reingest whose source
// holds an ARTIFACT.md that does not decode as the hook manifest, under a key
// no field defines, answers 200, accepts the valid sibling, and names the
// artifact among the rejections with ingest.invalid_artifact and exactly the
// manifest_unparseable constraint.
func TestReingestPipeline_UndecodableHookManifestRefusedPerArtifact(t *testing.T) {
	t.Parallel()
	layerDir := t.TempDir()
	writeFile(t, filepath.Join(layerDir, "x", "bad", "ARTIFACT.md"),
		"---\ntype: agent\nversion: 1.0.0\ndescription: d\nsensitivity: low\nx: {? [k]: v}\n---\n\nbody\n")
	writeArtifact(t, filepath.Join(layerDir, "x", "good"), "good artifact")
	_, reingest := localReingest(t, layerDir)
	status, m := reingest()
	if status != http.StatusOK || m["accepted"] != float64(1) {
		t.Fatalf("reingest = %d %v, want 200 with the sibling accepted", status, m)
	}
	rejected, _ := m["rejected"].([]any)
	if len(rejected) != 1 {
		t.Fatalf("rejected = %v, want the one artifact", m["rejected"])
	}
	r, _ := rejected[0].(map[string]any)
	details, _ := r["details"].(map[string]any)
	reason, _ := r["reason"].(string)
	if r["artifact_id"] != "x/bad" || r["code"] != "ingest.invalid_artifact" ||
		len(details) != 1 || details["constraint"] != "manifest_unparseable" ||
		!strings.HasPrefix(reason, "x/bad/ARTIFACT.md: manifest: invalid YAML frontmatter") {
		t.Errorf("rejected[0] = %v, want x/bad refused with manifest_unparseable", r)
	}
}
