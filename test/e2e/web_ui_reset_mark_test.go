package e2e

import (
	"encoding/json"
	"strings"
	"testing"
)

// markResetMembers are the reingest body members the layer panel's mark
// reset confirmation sends.
var markResetMembers = []string{"reset_attestation_mark", "to_commit"}

// Spec: §13.10, §7.3.1, §4.7.11 (Mark reset) — the served bundle sends the
// mark reset under the reingest body members the running binary decodes. A
// member sent under any other name is dropped by the decoder, and the request
// runs as a plain reingest that applies no reset, so the names are compared
// where only the binary answers them. The binary's refusal of a commit for a
// layer whose source answers no lineage query names that source, which it
// can only do once it has read both members.
func TestWebUI_ServedBundleSendsTheMarkResetMembers(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"my-skill/ARTIFACT.md": smallteamLowArtifact("ui artifact"),
	})
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_WEB_UI=true"},
		"serve", "--standalone", "--web-ui", "--layer-path", reg)

	var listed struct {
		Layers []struct {
			ID         string `json:"id"`
			SourceType string `json:"source_type"`
		} `json:"layers"`
	}
	st, body := getRaw(t, srv.BaseURL+"/v1/layers")
	if st != 200 {
		t.Fatalf("GET /v1/layers = %d, want 200\nbody: %s\nlog:\n%s", st, body, srv.log())
	}
	if err := json.Unmarshal(body, &listed); err != nil || len(listed.Layers) == 0 {
		t.Fatalf("decode the layer list: %v (%s)", err, body)
	}
	layer := listed.Layers[0]
	if layer.SourceType == "git" {
		t.Fatalf("layer %s is a git layer; the case needs a source that answers no lineage query", layer.ID)
	}

	st, body = postJSON(t, srv.BaseURL+"/v1/layers/reingest?id="+layer.ID, map[string]any{
		"reset_attestation_mark": true,
		"to_commit":              strings.Repeat("a", 40),
	})
	var envelope struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("decode the refusal: %v (%s)", err, body)
	}
	if st != 400 || envelope.Code != "registry.invalid_argument" {
		t.Fatalf("reset with a commit on a %s layer = %d %s, want 400 registry.invalid_argument\nbody: %s",
			layer.SourceType, st, envelope.Code, body)
	}
	if !strings.Contains(envelope.Message, "answers none") {
		t.Errorf("the refusal does not name the source that answers no lineage query, so the binary did not read both members: %q", envelope.Message)
	}

	st, index := getRaw(t, srv.BaseURL+"/app/")
	if st != 200 {
		t.Fatalf("GET /app/ status = %d, want 200\nlog:\n%s", st, srv.log())
	}
	scripts := strings.Join(bundleScripts(t, srv, string(index)), "\n")
	for _, member := range markResetMembers {
		if !strings.Contains(scripts, `"`+member+`"`) && !strings.Contains(scripts, "."+member) {
			t.Errorf("the served bundle references no %q reingest member; the reset confirmation sends it under some other name", member)
		}
	}
}
