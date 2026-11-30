package ingest_test

import (
	"testing"

	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
)

// Spec: §4.1 (Unparseable manifests), §6.6, §7.3.1 — an ARTIFACT.md whose
// typed fields parse and whose frontmatter does not decode as the hook
// manifest, under a key no field defines, is refused on its own with
// ingest.invalid_artifact and the manifest_unparseable constraint, and the
// valid sibling is stored. The package stays resolved, so its record keeps
// the resolved fields and digest.
func TestIngest_UndecodableHookManifestRefusedPerArtifact(t *testing.T) {
	t.Parallel()
	st := newStore(t)
	bad := "---\ntype: agent\nversion: 1.0.0\ndescription: d\nx: {? [k]: v}\n---\n\nbody\n"
	res := erIngest(t, st, "team", map[string]string{
		"ops/bad/ARTIFACT.md":     bad,
		"ops/sibling/ARTIFACT.md": erDoc("agent", "1.0.0", "", "Sibling body."),
	})
	if res.Accepted != 1 || len(res.Rejected) != 1 {
		t.Fatalf("result = %+v, want the sibling accepted and one refusal", res)
	}
	_, ctxErr := manifest.HookContext([]byte(bad))
	if ctxErr == nil {
		t.Fatal("fixture decodes as the hook manifest")
	}
	erAssertUnparseable(t, res, "ops/bad", "ops/bad/ARTIFACT.md", ctxErr)
	erAssertNotIngested(t, res, "ops/bad")
	erAssertNotStored(t, st, "ops/bad", "1.0.0")

	rec := filesystem.NewPackageRecord("ops/bad", filesystem.Layer{ID: "team"}, true, false,
		map[string][]byte{manifest.ArtifactFile: []byte(bad)})
	if rec.Unparseable != "" || rec.Artifact == nil || rec.Fields.Type != manifest.TypeAgent || rec.PackageDigest == "" {
		t.Errorf("record = %+v, want a resolved package", rec)
	}
	if constraint, _, ok := rec.Refusal(); !ok || constraint != "manifest_unparseable" {
		t.Errorf("Refusal = %q, %v, want manifest_unparseable", constraint, ok)
	}
}
