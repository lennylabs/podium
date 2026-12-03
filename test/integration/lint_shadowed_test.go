package integration

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/internal/testharness/cmdharness"
)

// Spec: §4.6 (Same-ID copies), §7.3.1 (podium lint output) — two layers of a
// filesystem registry that contribute one canonical ID do not fail
// `podium lint`: the command reports the warning lint.shadowed_artifact,
// naming the ID, the higher-precedence layer whose copy a filesystem-source
// sync keeps, and the overridden layer, exits 0 under the default --fail-on,
// exits 1 under --fail-on warning, and lists the warning under --json.
// Drives the real binary through filesystem.Walk.
func TestPodiumLint_ShadowedArtifactWarns(t *testing.T) {
	t.Parallel()
	registry := t.TempDir()
	testharness.WriteTree(t, registry,
		testharness.WriteTreeOption{
			Path: ".registry-config", Content: "multi_layer: true\nlayer_order:\n  - org\n  - team\n",
		},
		testharness.WriteTreeOption{
			Path: "org/shared/note/ARTIFACT.md", Content: agentArtifact,
		},
		testharness.WriteTreeOption{
			Path: "team/shared/note/ARTIFACT.md", Content: agentArtifact,
		},
	)
	res := cmdharness.Run(t, "podium", "", "lint", "--registry", registry)
	want := `shared/note: layer "org" holds a copy of "shared/note" that layer "team" overrides; a filesystem-source sync keeps the copy of layer "team" (lint.shadowed_artifact)`
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, want) {
		t.Errorf("podium lint exit=%d, want 0 with the warning %q\nstdout:\n%s\nstderr:\n%s", res.ExitCode, want, res.Stdout, res.Stderr)
	}
	strict := cmdharness.Run(t, "podium", "", "lint", "--registry", registry, "--fail-on", "warning")
	if strict.ExitCode != 1 {
		t.Errorf("podium lint --fail-on warning exit=%d, want 1", strict.ExitCode)
	}
	asJSON := cmdharness.Run(t, "podium", "", "lint", "--registry", registry, "--json")
	var env struct {
		Diagnostics []struct {
			ArtifactID string `json:"artifact_id"`
			Code       string `json:"code"`
			Severity   string `json:"severity"`
		} `json:"diagnostics"`
		Rejected []any `json:"rejected"`
	}
	if err := json.Unmarshal([]byte(asJSON.Stdout), &env); err != nil {
		t.Fatalf("decode %q: %v", asJSON.Stdout, err)
	}
	found := false
	for _, d := range env.Diagnostics {
		found = found || d.ArtifactID == "shared/note" && d.Code == "lint.shadowed_artifact" && d.Severity == "warning"
	}
	if asJSON.ExitCode != 0 || !found || len(env.Rejected) != 0 {
		t.Errorf("podium lint --json exit=%d envelope=%s, want the warning and no rejection", asJSON.ExitCode, asJSON.Stdout)
	}
}
