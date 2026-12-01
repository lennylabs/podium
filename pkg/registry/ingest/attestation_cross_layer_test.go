package ingest_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/layer/source"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §4.7.11 (Verified links, Unverified links), §7.3.5 (Serving bundles)
// — a cycle links a version only to bundles of its own layer's snapshot, so a
// bundle is served only to a caller who sees a layer whose source held it. A
// bundle that a hidden layer holds and that lists a subject of a visible
// layer, with that subject's digest, links no version of the visible layer and
// is not served to a caller who sees only that layer; the caller cannot tell it
// from a digest the registry does not store. When the visible layer's own
// snapshot holds the same bundle, its version links it, and the bundle is
// still withheld from a caller who sees only that layer, because its statement
// names the hidden layer's served secret/plan; a caller who sees both layers is
// served it.
func TestAttestationLinks_BundleOfAnotherLayerLinksNoVersion(t *testing.T) {
	f := newAttestFixture(t, "none")
	ctx := context.Background()
	f.mustCycle()
	// The registry reads visibility from the stored layer rows: the fixture's
	// team layer is public.
	team := f.config()
	team.Public = true
	if err := f.st.PutLayerConfig(ctx, team); err != nil {
		t.Fatal(err)
	}

	// The hidden layer holds one artifact and a bundle whose statement lists
	// its own subjects and every subject of the fixture's visible layer.
	otherDir := t.TempDir()
	writeTree(t, otherDir, map[string]string{"secret/plan/ARTIFACT.md": agentArtifact("Acquisition plan")})
	content, err := ingest.LayerContent(os.DirFS(otherDir))
	if err != nil {
		t.Fatal(err)
	}
	subjects := f.subjects()
	for _, s := range content.Subjects {
		subjects = append(subjects, sh.Subject{Name: s.Name, SHA256: strings.TrimPrefix(s.Digest, "sha256:")})
	}
	bundle := f.sign(subjects, time.Minute)
	digest := attest.AttestationDigest(bundle)
	writeTree(t, otherDir, map[string]string{".podium/attestations/" + attest.BundleFileName(bundle): string(bundle)})
	if err := f.st.PutLayerConfig(ctx, store.LayerConfig{
		TenantID: "tenant-1", ID: "hidden", SourceType: "local", LocalPath: otherDir, TrustMode: "none",
		Groups: []string{"m-and-a"},
	}); err != nil {
		t.Fatal(err)
	}
	cycleLayer(t, f, "hidden", otherDir)

	linkedFrom := func() map[string]bool {
		t.Helper()
		ls, err := f.st.ListAttestationLinks(ctx, "tenant-1", store.LinkFilter{Digest: digest})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, l := range ls {
			out[l.ArtifactID] = true
		}
		return out
	}
	if got := linkedFrom(); !got["secret/plan"] || got["finance/pay"] || got["finance/close"] {
		t.Fatalf("versions linking the hidden layer's bundle = %v, want secret/plan alone", got)
	}

	reg := core.New(f.st, "tenant-1", nil)
	bob := layer.Identity{Sub: "bob", IsAuthenticated: true}
	alice := layer.Identity{Sub: "alice", IsAuthenticated: true, Groups: []string{"m-and-a"}}
	missing := "sha256:" + strings.Repeat("0", 64)
	if _, err := reg.LoadAttestation(ctx, bob, digest); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("bob, who sees only the team layer, read the hidden layer's bundle: %v", err)
	}
	if _, err := reg.LoadAttestation(ctx, bob, missing); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("control: a digest the registry does not store: %v", err)
	}
	if raw, err := reg.LoadAttestation(ctx, alice, digest); err != nil || string(raw) != string(bundle) {
		t.Errorf("alice, who sees the hidden layer, was not served its bundle: %v", err)
	}

	// The team layer's own snapshot now holds the same bytes, so its versions
	// link them, but the statement names the hidden secret/plan.
	f.place(bundle)
	f.mustCycle()
	if got := linkedFrom(); !got["finance/pay"] || !got["secret/plan"] {
		t.Fatalf("versions linking the bundle once both layers hold it = %v", got)
	}
	if _, err := reg.LoadAttestation(ctx, bob, digest); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("bob read a bundle that names the hidden secret/plan: %v", err)
	}
	if _, err := reg.LoadAttestation(ctx, alice, digest); err != nil {
		t.Errorf("alice, who sees both layers, was not served the bundle: %v", err)
	}
}

// writeTree writes files under dir.
func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, body := range files {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// cycleLayer claims layerID and runs one cycle over dir with the fixture's
// attestation configuration.
func cycleLayer(t *testing.T, f *attestFixture, layerID, dir string) {
	t.Helper()
	ctx := context.Background()
	claim, _, claimed, err := ingest.ClaimLayer(ctx, f.st, "tenant-1", layerID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ingest.Ingest(ctx, f.st, ingest.Request{
		TenantID: "tenant-1", LayerID: layerID, IngestClaim: claim,
		Files: source.ConfinedFS(dir), Clock: f.clock, Attestation: f.cfg.Cycle(claimed, claim),
	}); err != nil {
		t.Fatalf("ingest %s: %v", layerID, err)
	}
}
