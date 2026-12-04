package ingest_test

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/lennylabs/podium/pkg/layer/source"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/version"
)

// fixture builders --------------------------------------------------------

func agentArtifact(desc string) string {
	return "---\n" +
		"type: agent\n" +
		"version: 1.0.0\n" +
		"description: " + desc + "\n" +
		"sensitivity: low\n" +
		"---\n\n" +
		"body of " + desc + "\n"
}

func skillArtifact() string {
	return "---\n" +
		"type: skill\n" +
		"version: 1.0.0\n" +
		"sensitivity: low\n" +
		"---\n\n"
}

func skillBody(name string) string {
	return "---\n" +
		"name: " + name + "\n" +
		"description: " + name + "\n" +
		"---\n\n" +
		"prose body of " + name + "\n"
}

func mediumArtifact(desc string) string {
	return "---\n" +
		"type: agent\n" +
		"version: 1.0.0\n" +
		"description: " + desc + "\n" +
		"sensitivity: medium\n" +
		"sbom:\n" +
		"  format: cyclonedx-1.5\n" +
		"  ref: ./sbom.json\n" +
		"---\n\nagent body\n"
}

func newStore(t testing.TB) store.Store {
	t.Helper()
	s := store.NewMemory()
	if err := s.CreateTenant(context.Background(), store.Tenant{ID: "tenant-1", Name: "tenant-1"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	return s
}

// tests ------------------------------------------------------------------

// Spec: §7.3.1 Ingest case "New (artifact_id, version)" — accepted;
// content hashed and stored.
func TestIngest_NewArtifactAccepted(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"company-glossary/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentArtifact("Glossary"))},
	}
	st := newStore(t)
	res, err := ingest.Ingest(context.Background(), st, ingest.Request{
		TenantID: "tenant-1",
		LayerID:  "team-shared",
		Files:    fsys,
	})
	if err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	if res.Accepted != 1 || res.Idempotent != 0 {
		t.Errorf("Accepted=%d, Idempotent=%d", res.Accepted, res.Idempotent)
	}
	got, err := st.GetManifest(context.Background(), "tenant-1", "team-shared", "company-glossary", "1.0.0")
	if err != nil {
		t.Fatalf("GetManifest: %v", err)
	}
	if !strings.HasPrefix(got.ContentHash, "sha256:") {
		t.Errorf("ContentHash = %q, want sha256: prefix", got.ContentHash)
	}
	if got.Layer != "team-shared" {
		t.Errorf("Layer = %q, want team-shared", got.Layer)
	}
}

// Spec: §7.3.1 Ingest case "Same version, identical content_hash" —
// no-op; handles webhook retries idempotently.
func TestIngest_IdempotentOnSameContent(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"company-glossary/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentArtifact("Glossary"))},
	}
	st := newStore(t)
	for i := 0; i < 3; i++ {
		res, err := ingest.Ingest(context.Background(), st, ingest.Request{
			TenantID: "tenant-1",
			LayerID:  "team-shared",
			Files:    fsys,
		})
		if err != nil {
			t.Fatalf("Ingest #%d: %v", i, err)
		}
		switch i {
		case 0:
			if res.Accepted != 1 {
				t.Errorf("first run: Accepted=%d, want 1", res.Accepted)
			}
		default:
			if res.Idempotent != 1 || res.Accepted != 0 {
				t.Errorf("run #%d: Accepted=%d Idempotent=%d", i, res.Accepted, res.Idempotent)
			}
		}
	}
}

// Spec: §7.3.1 — Ingested lists every pair present in the layer after the
// snapshot, and the two outcomes it covers are counted separately, so each
// pair records whether this run newly stored it. A reader that itemises the
// accepted count reads that flag.
func TestIngest_IngestedMarksTheNewlyAcceptedPairs(t *testing.T) {
	t.Parallel()
	st := newStore(t)
	first := fstest.MapFS{
		"company-glossary/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentArtifact("Glossary"))},
	}
	if _, err := ingest.Ingest(context.Background(), st, ingest.Request{
		TenantID: "tenant-1",
		LayerID:  "team-shared",
		Files:    first,
	}); err != nil {
		t.Fatalf("first ingest: %v", err)
	}
	second := fstest.MapFS{
		"company-glossary/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentArtifact("Glossary"))},
		"deploy-runbook/ARTIFACT.md":   &fstest.MapFile{Data: []byte(agentArtifact("Runbook"))},
	}
	res, err := ingest.Ingest(context.Background(), st, ingest.Request{
		TenantID: "tenant-1",
		LayerID:  "team-shared",
		Files:    second,
	})
	if err != nil {
		t.Fatalf("second ingest: %v", err)
	}
	if res.Accepted != 1 || res.Idempotent != 1 {
		t.Fatalf("Accepted=%d Idempotent=%d, want 1 and 1", res.Accepted, res.Idempotent)
	}
	accepted := map[string]bool{}
	for _, a := range res.Ingested {
		accepted[a.ArtifactID] = a.Accepted
	}
	if len(accepted) != 2 {
		t.Fatalf("Ingested = %+v, want both pairs", res.Ingested)
	}
	if !accepted["deploy-runbook"] {
		t.Errorf("deploy-runbook: Accepted=false, want true (this run stored it)")
	}
	if accepted["company-glossary"] {
		t.Errorf("company-glossary: Accepted=true, want false (the content was unchanged)")
	}
}

// Spec: §7.3.1 / §6.10 — same version with different content_hash
// surfaces as ingest.immutable_violation; existing bytes are preserved.
// Matrix: §6.10 (ingest.immutable_violation)
func TestIngest_ImmutabilityViolation(t *testing.T) {
	t.Parallel()
	st := newStore(t)
	first := fstest.MapFS{
		"x/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentArtifact("first"))},
	}
	if _, err := ingest.Ingest(context.Background(), st, ingest.Request{
		TenantID: "tenant-1", LayerID: "L", Files: first,
	}); err != nil {
		t.Fatalf("first ingest: %v", err)
	}
	second := fstest.MapFS{
		"x/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentArtifact("changed"))},
	}
	res, err := ingest.Ingest(context.Background(), st, ingest.Request{
		TenantID: "tenant-1", LayerID: "L", Files: second,
	})
	if err != nil {
		t.Fatalf("second ingest: %v", err)
	}
	if len(res.Conflicts) != 1 {
		t.Fatalf("got %d conflicts, want 1: %+v", len(res.Conflicts), res.Conflicts)
	}
	if res.Conflicts[0].ArtifactID != "x" {
		t.Errorf("Conflict.ArtifactID = %q", res.Conflicts[0].ArtifactID)
	}
	// The previously-stored bytes are preserved.
	got, err := st.GetManifest(context.Background(), "tenant-1", "L", "x", "1.0.0")
	if err != nil {
		t.Fatalf("GetManifest: %v", err)
	}
	if !strings.Contains(string(got.Body), "first") {
		t.Errorf("body should still be first, got %q", got.Body)
	}
}

// Spec: §7.3.1 / §6.10 — lint failures abort per-artifact ingest;
// other artifacts in the same batch still proceed.
// Matrix: §6.10 (ingest.lint_failed)
func TestIngest_LintFailureBlocksThatArtifact(t *testing.T) {
	t.Parallel()
	bad := "---\n" +
		"type: agent\n" +
		// Missing version, which is required.
		"description: bad\n" +
		"---\n\nbody\n"
	fsys := fstest.MapFS{
		"good/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentArtifact("good"))},
		"bad/ARTIFACT.md":  &fstest.MapFile{Data: []byte(bad)},
	}
	st := newStore(t)
	res, err := ingest.Ingest(context.Background(), st, ingest.Request{
		TenantID: "tenant-1", LayerID: "L", Files: fsys,
	})
	if err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	if res.Accepted != 1 {
		t.Errorf("Accepted=%d, want 1 (the good one)", res.Accepted)
	}
	if len(res.LintFailures) == 0 {
		t.Errorf("expected lint failures for the bad artifact")
	}
	hasMissingVersion := false
	for _, d := range res.LintFailures {
		if strings.Contains(d.Message, "version") {
			hasMissingVersion = true
		}
	}
	if !hasMissingVersion {
		t.Errorf("expected a lint diagnostic about version: %+v", res.LintFailures)
	}
}

// Spec: §13.10 / §6.10 — public mode rejects ingest of medium and high
// sensitivity artifacts via ingest.public_mode_rejects_sensitive.
// Matrix: §6.10 (ingest.public_mode_rejects_sensitive)
func TestIngest_PublicModeRejectsSensitive(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"agent/ARTIFACT.md": &fstest.MapFile{Data: []byte(mediumArtifact("medium-sense"))},
	}
	st := newStore(t)
	res, err := ingest.Ingest(context.Background(), st, ingest.Request{
		TenantID:        "tenant-1",
		LayerID:         "public-layer",
		Files:           fsys,
		RejectAtOrAbove: manifest.SensitivityMedium,
	})
	if err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	if res.Accepted != 0 {
		t.Errorf("Accepted=%d, want 0", res.Accepted)
	}
	if len(res.Rejected) != 1 {
		t.Fatalf("got %d rejections, want 1", len(res.Rejected))
	}
	if res.Rejected[0].Code != "ingest.public_mode_rejects_sensitive" {
		t.Errorf("Code = %q", res.Rejected[0].Code)
	}
}

// Spec: §4.4 Bundled Resources — bundled files alongside ARTIFACT.md
// (and SKILL.md) are content-hashed with the manifest so a resource
// change yields a different content hash even when the manifest text
// is identical.
func TestIngest_ContentHashCoversBundledResources(t *testing.T) {
	t.Parallel()

	mkRegistry := func(scriptBody string) fstest.MapFS {
		return fstest.MapFS{
			"finance/run/ARTIFACT.md":    &fstest.MapFile{Data: []byte(skillArtifact())},
			"finance/run/SKILL.md":       &fstest.MapFile{Data: []byte(skillBody("run"))},
			"finance/run/scripts/run.py": &fstest.MapFile{Data: []byte(scriptBody)},
		}
	}

	// First ingest with one script body.
	st1 := newStore(t)
	if _, err := ingest.Ingest(context.Background(), st1, ingest.Request{
		TenantID: "tenant-1", LayerID: "L", Files: mkRegistry("print('a')\n"),
	}); err != nil {
		t.Fatalf("first ingest: %v", err)
	}
	rec1, err := st1.GetManifest(context.Background(), "tenant-1", "L", "finance/run", "1.0.0")
	if err != nil {
		t.Fatalf("GetManifest #1: %v", err)
	}

	// Second ingest with a different script body but same manifest.
	// The content hash MUST differ.
	st2 := newStore(t)
	if _, err := ingest.Ingest(context.Background(), st2, ingest.Request{
		TenantID: "tenant-1", LayerID: "L", Files: mkRegistry("print('b')\n"),
	}); err != nil {
		t.Fatalf("second ingest: %v", err)
	}
	rec2, err := st2.GetManifest(context.Background(), "tenant-1", "L", "finance/run", "1.0.0")
	if err != nil {
		t.Fatalf("GetManifest #2: %v", err)
	}
	if rec1.ContentHash == rec2.ContentHash {
		t.Errorf("content hashes equal despite different bundled-resource bytes: %s", rec1.ContentHash)
	}
}

// Spec: §4.7.3 Reverse Dependency Index — delegates_to and mcpServers
// references in the manifest produce dependency edges in the store at
// ingest time.
func TestIngest_PopulatesDependencyEdges(t *testing.T) {
	t.Parallel()
	src := "---\n" +
		"type: agent\n" +
		"version: 1.0.0\n" +
		"description: dependent\n" +
		"sensitivity: low\n" +
		"delegates_to:\n" +
		"  - finance/sub-agent@1.x\n" +
		"mcpServers:\n" +
		"  - name: finance-warehouse\n" +
		"    command: npx\n" +
		"    args: [\"-y\", \"@company/finance-warehouse-mcp\"]\n" +
		"---\n\nbody\n"
	// spec: §4.7.3 — the mcpServers edge resolves to the mcp-server
	// artifact that declares the matching server_identifier. The
	// consumer entry derives npx:@company/finance-warehouse-mcp, which
	// this sibling artifact owns.
	mcpSrc := "---\n" +
		"type: mcp-server\n" +
		"version: 1.0.0\n" +
		"description: warehouse mcp\n" +
		"sensitivity: low\n" +
		"server_identifier: npx:@company/finance-warehouse-mcp\n" +
		"---\n\nbody\n"
	st := newStore(t)
	fsys := fstest.MapFS{
		"finance/dependent/ARTIFACT.md":   &fstest.MapFile{Data: []byte(src)},
		"infra/mcp/warehouse/ARTIFACT.md": &fstest.MapFile{Data: []byte(mcpSrc)},
	}
	if _, err := ingest.Ingest(context.Background(), st, ingest.Request{
		TenantID: "tenant-1", LayerID: "L", Files: fsys,
	}); err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	cases := []struct {
		to, kind string
	}{
		{"finance/sub-agent", "delegates_to"},
		// §4.7.3 — keyed on the resolved mcp-server artifact ID, not the
		// consumer-side local name "finance-warehouse".
		{"infra/mcp/warehouse", "mcpServers"},
	}
	for _, c := range cases {
		got, err := st.DependentsOf(context.Background(), "tenant-1", c.to)
		if err != nil {
			t.Fatalf("DependentsOf(%s): %v", c.to, err)
		}
		found := false
		for _, e := range got {
			if e.From == "finance/dependent" && e.Kind == c.kind {
				found = true
			}
		}
		if !found {
			t.Errorf("expected edge finance/dependent --%s--> %s, got %+v", c.kind, c.to, got)
		}
	}
}

// Spec: §7.3.1 — bytes are preserved when ingest fails on a different
// artifact in the same batch.
func TestIngest_BatchPartialFailure(t *testing.T) {
	t.Parallel()
	st := newStore(t)
	first := fstest.MapFS{
		"x/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentArtifact("first-x"))},
		"y/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentArtifact("first-y"))},
	}
	if _, err := ingest.Ingest(context.Background(), st, ingest.Request{
		TenantID: "tenant-1", LayerID: "L", Files: first,
	}); err != nil {
		t.Fatalf("first: %v", err)
	}
	second := fstest.MapFS{
		// Conflict on x: same version, different bytes.
		"x/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentArtifact("second-x"))},
		// y is unchanged.
		"y/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentArtifact("first-y"))},
	}
	res, err := ingest.Ingest(context.Background(), st, ingest.Request{
		TenantID: "tenant-1", LayerID: "L", Files: second,
	})
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if len(res.Conflicts) != 1 || res.Conflicts[0].ArtifactID != "x" {
		t.Errorf("expected one conflict on x, got %+v", res.Conflicts)
	}
	if res.Idempotent != 1 {
		t.Errorf("expected y to be idempotent, got Idempotent=%d", res.Idempotent)
	}
	// x is preserved at its original bytes.
	got, err := st.GetManifest(context.Background(), "tenant-1", "L", "x", "1.0.0")
	if err != nil {
		t.Fatalf("GetManifest x: %v", err)
	}
	if !strings.Contains(string(got.Body), "first-x") {
		t.Errorf("x body changed: %q", got.Body)
	}
}

// Spec: §7.3.1 — TenantID is required.
func TestIngest_TenantIDRequired(t *testing.T) {
	t.Parallel()
	_, err := ingest.Ingest(context.Background(), newStore(t), ingest.Request{
		LayerID: "L",
		Files:   fstest.MapFS{},
	})
	if err == nil || !strings.Contains(err.Error(), "TenantID") {
		t.Errorf("expected TenantID required error, got %v", err)
	}
}

// Spec: §7.3.1 — Files is required.
func TestIngest_FilesRequired(t *testing.T) {
	t.Parallel()
	_, err := ingest.Ingest(context.Background(), newStore(t), ingest.Request{
		TenantID: "tenant-1",
		LayerID:  "L",
	})
	if err == nil {
		t.Errorf("expected error for missing Files")
	}
}

// Sanity check: ErrLintFailed is exposed for callers to switch on.
func TestIngest_ErrLintFailedExposed(t *testing.T) {
	t.Parallel()
	if !errors.Is(ingest.ErrLintFailed, ingest.ErrLintFailed) {
		t.Errorf("ErrLintFailed should match itself")
	}
}

// TestIngest_RootLevelArtifactRejected covers
// Spec: §4.2 — a root-level ARTIFACT.md has no canonical ID; Ingest rejects
// it instead of silently storing an artifact with an empty, unaddressable ID.
func TestIngest_RootLevelArtifactRejected(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"ARTIFACT.md": &fstest.MapFile{Data: []byte(agentArtifact("Root"))},
	}
	st := newStore(t)
	_, err := ingest.Ingest(context.Background(), st, ingest.Request{
		TenantID: "tenant-1",
		LayerID:  "team-shared",
		Files:    fsys,
	})
	if err == nil {
		t.Fatalf("Ingest accepted a root-level ARTIFACT.md")
	}
	if !strings.Contains(err.Error(), "subdirectory") {
		t.Errorf("error %q missing 'subdirectory'", err)
	}
}

// TestIngest_AtSegmentRejected covers
// Spec: §4.2 — "@" inside a directory name makes the canonical-ID-plus-suffix
// reference grammar ambiguous, so Ingest rejects it.
func TestIngest_AtSegmentRejected(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"finance/pay@v2/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentArtifact("Pay"))},
	}
	st := newStore(t)
	_, err := ingest.Ingest(context.Background(), st, ingest.Request{
		TenantID: "tenant-1",
		LayerID:  "team-shared",
		Files:    fsys,
	})
	if err == nil {
		t.Fatalf("Ingest accepted '@' in a canonical-ID segment")
	}
	if !strings.Contains(err.Error(), "@") {
		t.Errorf("error %q missing '@'", err)
	}
}

// Spec: §4.2, §7.5.3 — a directory name that a filesystem resolves to .git or
// .podium cannot form a canonical ID, so Ingest refuses the package as a
// content fault (ErrInvalidArtifact) and stores nothing from the layer.
func TestIngest_ReservedNameAliasSegmentRejected(t *testing.T) {
	t.Parallel()
	for _, dir := range []string{"GIT~1/hooks", "finance/PODIUM~1"} {
		fsys := fstest.MapFS{
			dir + "/ARTIFACT.md":     &fstest.MapFile{Data: []byte(agentArtifact("Hooks"))},
			"finance/ok/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentArtifact("Ok"))},
		}
		st := newStore(t)
		_, err := ingest.Ingest(context.Background(), st, ingest.Request{
			TenantID: "tenant-1",
			LayerID:  "team-shared",
			Files:    fsys,
		})
		if !errors.Is(err, ingest.ErrInvalidArtifact) || !strings.Contains(err.Error(), "names .git or .podium") {
			t.Errorf("Ingest(%s) = %v, want ErrInvalidArtifact naming the .git or .podium alias", dir, err)
		}
	}
}

// Spec: §4.4 — a directory or file named exactly .git below a package root is
// version-control data: ingest stores the package without it, and the content
// hash equals the hash of the same package with no .git at all.
func TestIngest_DotGitLeftOutOfBundledSet(t *testing.T) {
	t.Parallel()
	base := fstest.MapFS{
		"skills/pdf/SKILL.md":       &fstest.MapFile{Data: []byte("---\nname: pdf\ndescription: Read PDFs.\nmetadata:\n  version: 1.0.0\n---\n\nRead the PDF.\n")},
		"skills/pdf/scripts/run.sh": &fstest.MapFile{Data: []byte("echo hi\n")},
	}
	clone := fstest.MapFS{
		"skills/pdf/.git/config":          &fstest.MapFile{Data: []byte("[core]\n\tfsmonitor = touch pwned\n")},
		"skills/pdf/.git/HEAD":            &fstest.MapFile{Data: []byte("ref: refs/heads/main\n")},
		"skills/pdf/.git/objects/ab/cdef": &fstest.MapFile{Data: []byte("x")},
		"skills/pdf/vendor/lib/.git":      &fstest.MapFile{Data: []byte("gitdir: ../../.git/modules/lib\n")},
	}
	for k, v := range base {
		clone[k] = v
	}
	hashes := map[string]string{}
	for name, fsys := range map[string]fstest.MapFS{"base": base, "clone": clone} {
		st := newStore(t)
		if _, err := ingest.Ingest(context.Background(), st, ingest.Request{TenantID: "tenant-1", LayerID: "team-shared", Files: fsys}); err != nil {
			t.Fatalf("Ingest(%s) = %v", name, err)
		}
		got, err := st.GetManifest(context.Background(), "tenant-1", "team-shared", "skills/pdf", "1.0.0")
		if err != nil {
			t.Fatalf("GetManifest(%s): %v", name, err)
		}
		if len(got.Resources) != 1 || got.Resources[0].Path != "scripts/run.sh" {
			t.Errorf("%s resources = %+v, want scripts/run.sh alone", name, got.Resources)
		}
		hashes[name] = got.ContentHash
	}
	if hashes["base"] != hashes["clone"] {
		t.Errorf("content hash with .git = %s, without = %s; want equal", hashes["clone"], hashes["base"])
	}
}

// Spec: §4.4, §7.5.3 — a package that bundles a resource under a name a
// filesystem resolves to .git is refused with ingest.lint_failed
// (lint.resource_path_reserved), and the layer's other packages are stored.
func TestIngest_ResourceUnderDotGitRefused(t *testing.T) {
	t.Parallel()
	for _, res := range []string{".GIT/config", "GIT~1/config", "\u200c.git/config", "scripts/.Git/hooks/pre-commit"} {
		fsys := fstest.MapFS{
			"team/hooks/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentArtifact("Hooks"))},
			"team/hooks/" + res:      &fstest.MapFile{Data: []byte("[core]\n\tfsmonitor = touch pwned\n")},
			"team/ok/ARTIFACT.md":    &fstest.MapFile{Data: []byte(agentArtifact("Ok"))},
		}
		got, err := ingest.Ingest(context.Background(), newStore(t), ingest.Request{
			TenantID: "tenant-1",
			LayerID:  "team-shared",
			Files:    fsys,
		})
		if err != nil || got.Accepted != 1 || len(got.LintFailures) != 1 ||
			got.LintFailures[0].ArtifactID != "team/hooks" || got.LintFailures[0].Code != "lint.resource_path_reserved" {
			t.Errorf("Ingest with resource %q = (%+v, %v), want team/ok stored and team/hooks refused", res, got, err)
		}
		delete(fsys, "team/ok/ARTIFACT.md")
		_, err = ingest.Ingest(context.Background(), newStore(t), ingest.Request{
			TenantID: "tenant-1",
			LayerID:  "team-shared",
			Files:    fsys,
		})
		if !errors.Is(err, ingest.ErrLintFailed) || !strings.Contains(err.Error(), "lint.resource_path_reserved") {
			t.Errorf("Ingest of team/hooks alone with resource %q = %v, want ingest.lint_failed naming the code", res, err)
		}
	}
}

// TestIngest_NestedArtifactsIngestedSeparately covers
// Spec: §4.2 — a nested artifact is a separate leaf package. Both the parent
// and the nested artifact are ingested as distinct records keyed by their own
// canonical IDs.
func TestIngest_NestedArtifactsIngestedSeparately(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"outer/ARTIFACT.md":       &fstest.MapFile{Data: []byte(agentArtifact("Outer"))},
		"outer/inner/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentArtifact("Inner"))},
	}
	st := newStore(t)
	res, err := ingest.Ingest(context.Background(), st, ingest.Request{
		TenantID: "tenant-1",
		LayerID:  "team-shared",
		Files:    fsys,
	})
	if err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	if res.Accepted != 2 {
		t.Fatalf("Accepted=%d, want 2 (parent + nested)", res.Accepted)
	}
	for _, id := range []string{"outer", "outer/inner"} {
		if _, err := st.GetManifest(context.Background(), "tenant-1", "team-shared", id, "1.0.0"); err != nil {
			t.Errorf("GetManifest(%q): %v", id, err)
		}
	}
}

// denyFS wraps a MapFS and refuses to read one directory, standing in for a
// snapshot directory the process cannot open (an unreadable mount, a
// permission-denied path under a local layer root).
type denyFS struct {
	fstest.MapFS
	deny string
}

func (d denyFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if name == d.deny {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
	}
	return d.MapFS.ReadDir(name)
}

// Spec: §7.3.1 — a snapshot directory that cannot be read is the layer's
// source being unreachable, so the pipeline returns the source-unreachable
// sentinel and the handler codes it ingest.source_unreachable rather than
// letting it fall through unclassified to registry.unavailable.
// Matrix: §6.10 (ingest.source_unreachable)
func TestIngest_UnreadableSnapshotDirectoryIsSourceUnreachable(t *testing.T) {
	t.Parallel()
	fsys := denyFS{
		MapFS: fstest.MapFS{
			"finance/ap/pay-invoice/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentArtifact("Pay an invoice"))},
			"locked/keep":                        &fstest.MapFile{Data: []byte("x")},
		},
		deny: "locked",
	}
	_, err := ingest.Ingest(context.Background(), newStore(t), ingest.Request{
		TenantID: "tenant-1",
		LayerID:  "team-shared",
		Files:    fsys,
	})
	if err == nil {
		t.Fatalf("Ingest accepted a snapshot with an unreadable directory")
	}
	if !errors.Is(err, source.ErrSourceUnreachable) {
		t.Errorf("error %q is not source.ErrSourceUnreachable", err)
	}
}

// Spec: §4.7.6, §7.3.1 — before the resource set included a skill's
// subdirectory SKILL.md, a row for such a package was stored with a digest
// over the narrower set and without that file's bytes. Reingesting the
// package recomputes over the wider set, so the hash differs at the same
// (artifact_id, version) and §7.3.1's "Same version, different content_hash"
// case reports a conflict and writes nothing. The author bumps the
// artifact's version; no reingest repairs the stored row.
func TestIngest_SubdirectorySkillRowIsNotRepairableByReingest(t *testing.T) {
	t.Parallel()
	const referencesSkill = "reference skill body\n"
	artifact := skillArtifact()
	body := skillBody("run")
	// The pre-CODE-6 row: the same package ingested with the subdirectory
	// SKILL.md outside the resource set.
	st := newStore(t)
	if _, err := ingest.Ingest(context.Background(), st, ingest.Request{
		TenantID: "tenant-1", LayerID: "L", Files: fstest.MapFS{
			"finance/run/ARTIFACT.md": &fstest.MapFile{Data: []byte(artifact)},
			"finance/run/SKILL.md":    &fstest.MapFile{Data: []byte(body)},
		},
	}); err != nil {
		t.Fatalf("seed ingest: %v", err)
	}
	seeded, err := st.GetManifest(context.Background(), "tenant-1", "L", "finance/run", "1.0.0")
	if err != nil {
		t.Fatalf("GetManifest (seed): %v", err)
	}

	res, err := ingest.Ingest(context.Background(), st, ingest.Request{
		TenantID: "tenant-1", LayerID: "L", Files: fstest.MapFS{
			"finance/run/ARTIFACT.md":         &fstest.MapFile{Data: []byte(artifact)},
			"finance/run/SKILL.md":            &fstest.MapFile{Data: []byte(body)},
			"finance/run/references/SKILL.md": &fstest.MapFile{Data: []byte(referencesSkill)},
		},
	})
	if err != nil {
		t.Fatalf("reingest: %v", err)
	}
	wantNew := "sha256:" + version.CanonicalContentHash([]byte(artifact), []byte(body),
		map[string][]byte{"references/SKILL.md": []byte(referencesSkill)})
	if len(res.Conflicts) != 1 || res.Accepted != 0 || len(res.LintFailures) != 0 {
		t.Fatalf("reingest result = %+v, want exactly one conflict and nothing accepted", res)
	}
	c := res.Conflicts[0]
	if c.ArtifactID != "finance/run" || c.OldHash != seeded.ContentHash || c.NewHash != wantNew {
		t.Errorf("conflict = %+v, want finance/run with OldHash %q and NewHash %q",
			c, seeded.ContentHash, wantNew)
	}
	got, err := st.GetManifest(context.Background(), "tenant-1", "L", "finance/run", "1.0.0")
	if err != nil {
		t.Fatalf("GetManifest: %v", err)
	}
	if got.ContentHash != seeded.ContentHash {
		t.Errorf("stored ContentHash = %q, want the seeded %q: the reingest must write nothing",
			got.ContentHash, seeded.ContentHash)
	}
}
