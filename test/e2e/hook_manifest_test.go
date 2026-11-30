package e2e

import (
	"path/filepath"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/manifest"
)

// undecodableHookArtifact is an ARTIFACT.md whose typed fields parse and
// whose frontmatter does not decode as the manifest a MaterializationHook
// receives, because the key x, which no field defines, holds a mapping whose
// key is a sequence.
const undecodableHookArtifact = "---\ntype: agent\nversion: 1.0.0\ndescription: The bad agent for tests.\nsensitivity: low\nx: {? [k]: v}\n---\n\nbad body.\n"

// A standalone server, podium lint, and a filesystem-source podium sync
// refuse an artifact whose frontmatter does not decode as the hook manifest:
// the server does not serve it and serves the rest, and lint and sync name it
// on standard error with ingest.invalid_artifact and exit 1.
//
// Spec: §4.1 (Unparseable manifests), §6.6, §7.3.1, §13.11.3
func TestUndecodableHookManifestRefused(t *testing.T) {
	t.Parallel()
	_, ctxErr := manifest.HookContext([]byte(undecodableHookArtifact))
	if ctxErr == nil {
		t.Fatal("fixture decodes as the hook manifest")
	}
	bad := "rejected: tools/bad (" + layer.InvalidArtifactCode + "): " + layer.UnparseableReason("tools/bad/ARTIFACT.md", ctxErr)
	reg := writeRegistry(t, map[string]string{
		"tools/bad/ARTIFACT.md": undecodableHookArtifact,
		"tools/good/SKILL.md":   skillBody("good"),
	})

	t.Run("server", func(t *testing.T) {
		t.Parallel()
		srv := startServer(t, reg)
		if st := getStatus(t, srv.BaseURL+"/v1/load_artifact?id=tools/good"); st != 200 {
			t.Errorf("load tools/good = HTTP %d, want 200", st)
		}
		if st := getStatus(t, srv.BaseURL+"/v1/load_artifact?id=tools/bad"); st != 404 {
			t.Errorf("load the refused tools/bad = HTTP %d, want 404", st)
		}
	})
	t.Run("lint", func(t *testing.T) {
		t.Parallel()
		res := runPodium(t, "", []string{"HOME=" + t.TempDir()}, "lint", "--registry", reg)
		cliWantExit(t, res, 1, "lint over an undecodable hook manifest")
		assertRejectedLines(t, res.Stderr, bad)
	})
	t.Run("filesystem sync", func(t *testing.T) {
		t.Parallel()
		target := t.TempDir()
		res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "claude-code")
		cliWantExit(t, res, 1, "sync over an undecodable hook manifest")
		assertRejectedLines(t, res.Stderr, bad)
		mustExist(t, filepath.Join(target, ".claude", "skills", "good", "SKILL.md"))
		mustNotExist(t, filepath.Join(target, ".claude", "agents", "bad.md"))
	})
}
