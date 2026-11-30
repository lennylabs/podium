package integration

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/internal/yamlsafe"
)

// Spec: §4.1 (Unparseable manifests), §7.3.1 — a reingest whose source holds
// an ARTIFACT.md whose frontmatter makes the YAML decoder panic completes:
// the response answers 200, accepts the valid sibling, and names the
// artifact among the rejections with ingest.invalid_artifact, the
// manifest_unparseable constraint, and a reason that names the decoder
// failure. A second reingest of the same source answers the same way, so the
// cycle left no claim or state behind.
func TestReingestPipeline_DecoderPanicFrontmatterRefusedPerArtifact(t *testing.T) {
	t.Parallel()
	layerDir := t.TempDir()
	writeFile(t, filepath.Join(layerDir, "x", "bad", "ARTIFACT.md"),
		"---\ntype: agent\nversion: 1.0.0\ndescription: d\n<<: {license: x}\n? [k]\n: v\n---\n\nbody\n")
	writeArtifact(t, filepath.Join(layerDir, "x", "good"), "good artifact")
	_, reingest := localReingest(t, layerDir)
	for i, wantAccepted := range []float64{1, 0} {
		status, m := reingest()
		if status != http.StatusOK || m["accepted"] != wantAccepted {
			t.Fatalf("reingest %d = %d %v, want 200 with %v accepted", i, status, m, wantAccepted)
		}
		rejected, _ := m["rejected"].([]any)
		if len(rejected) != 1 {
			t.Fatalf("reingest %d rejected = %v, want the one artifact", i, m["rejected"])
		}
		r, _ := rejected[0].(map[string]any)
		details, _ := r["details"].(map[string]any)
		reason, _ := r["reason"].(string)
		if r["artifact_id"] != "x/bad" || r["code"] != "ingest.invalid_artifact" ||
			len(details) != 1 || details["constraint"] != "manifest_unparseable" ||
			!strings.HasPrefix(reason, "x/bad/ARTIFACT.md: manifest: invalid YAML frontmatter") ||
			!strings.Contains(reason, yamlsafe.ErrUnprocessable.Error()) {
			t.Errorf("reingest %d rejected[0] = %v, want x/bad refused with manifest_unparseable for the decoder failure", i, r)
		}
	}
}
