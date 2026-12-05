package e2e

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/pkg/layer"
)

// End-to-end coverage for the §4.2 canonical-ID invariants enforced by the
// filesystem-source walk, driven through the real `podium lint` binary.

// TestCanonicalID_LintRejectsAtSegment covers
// Spec: §4.2 — "@" is reserved for the @version/@sha256 reference suffix, so a
// directory name containing "@" is an invalid canonical-ID segment.
func TestCanonicalID_LintRejectsAtSegment(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"finance/pay@v2/ARTIFACT.md": agentArtifact("Pay"),
	})
	res := runPodium(t, "", nil, "lint", "--registry", reg)
	if res.Exit == 0 {
		t.Fatalf("podium lint accepted '@' segment, stdout:\n%s", res.Stdout)
	}
	if !strings.Contains(res.Stderr, "@") {
		t.Errorf("stderr missing '@': %s", res.Stderr)
	}
}

// TestCanonicalID_LintRejectsRootLevel covers
// Spec: §4.2 — a root-level ARTIFACT.md has no canonical ID and is rejected.
func TestCanonicalID_LintRejectsRootLevel(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"ARTIFACT.md": agentArtifact("Root"),
	})
	res := runPodium(t, "", nil, "lint", "--registry", reg)
	if res.Exit == 0 {
		t.Fatalf("podium lint accepted a root-level ARTIFACT.md, stdout:\n%s", res.Stdout)
	}
	if !strings.Contains(res.Stderr, "subdirectory") {
		t.Errorf("stderr missing 'subdirectory': %s", res.Stderr)
	}
}

// TestCanonicalID_LintNestedArtifactsClean covers
// Spec: §4.2/§4.4 — nested artifacts are separate leaf packages; podium lint
// treats them as two artifacts and reports no error (no resource-drift or
// duplicated-content failure from the nested package).
func TestCanonicalID_LintNestedArtifactsClean(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"outer/ARTIFACT.md":       agentArtifact("Outer"),
		"outer/inner/ARTIFACT.md": agentArtifact("Inner"),
	})
	res := runPodium(t, "", nil, "lint", "--registry", reg)
	if res.Exit != 0 {
		t.Fatalf("podium lint on nested artifacts exit=%d\nstderr:\n%s\nstdout:\n%s", res.Exit, res.Stderr, res.Stdout)
	}
}

// longIDRegistry writes a single-layer registry holding an agent at ops/ok
// and one at id, skipping the test where the file system cannot hold id.
func longIDRegistry(t *testing.T, id string) string {
	t.Helper()
	dir := t.TempDir()
	testharness.SkipWithoutLongPath(t, dir, id)
	testharness.WriteTree(t, dir,
		testharness.WriteTreeOption{Path: "ops/ok/ARTIFACT.md", Content: agentArtifact("Ok")},
		testharness.WriteTreeOption{Path: id + "/ARTIFACT.md", Content: agentArtifact("Long")},
	)
	return dir
}

// A filesystem-source sync drops an artifact whose canonical ID is longer
// than 1024 characters with ingest.invalid_artifact and the length reason,
// writes the other artifact, and exits 1; podium lint reports the same
// artifact as a refused artifact with the id_length constraint.
//
// Spec: §4.2 (Length of canonical IDs), §13.11.3
func TestCanonicalID_LengthLimit(t *testing.T) {
	t.Parallel()
	long := testharness.LongID("a", 1025)
	reg := longIDRegistry(t, long)
	target := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "claude-code")
	cliWantExit(t, res, 1, "sync over an ID longer than 1024 characters")
	assertRejectedLines(t, res.Stderr, "rejected: "+long+" ("+layer.InvalidArtifactCode+"): "+layer.IDLengthReason)
	mustExist(t, filepath.Join(target, ".claude", "agents", "ok.md"))

	lint := runPodium(t, "", nil, "lint", "--registry", reg, "--json")
	cliWantExit(t, lint, 1, "lint over an ID longer than 1024 characters")
	var env struct {
		Rejected []struct {
			ArtifactID string         `json:"artifact_id"`
			Code       string         `json:"code"`
			Details    map[string]any `json:"details"`
		} `json:"rejected"`
	}
	if err := json.Unmarshal([]byte(lint.Stdout), &env); err != nil {
		t.Fatalf("lint --json: %v\n%s", err, lint.Stdout)
	}
	if len(env.Rejected) != 1 || env.Rejected[0].ArtifactID != long || env.Rejected[0].Code != layer.InvalidArtifactCode ||
		!reflect.DeepEqual(env.Rejected[0].Details, map[string]any{"constraint": layer.IDLengthConstraint}) {
		t.Errorf("lint rejected = %+v, want the long ID with id_length", env.Rejected)
	}
}
