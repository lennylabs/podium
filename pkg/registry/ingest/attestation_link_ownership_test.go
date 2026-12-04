package ingest_test

import (
	"context"
	"errors"
	"os"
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

// raceStore runs hook once, the first time a cycle's pre-check reads its copy
// of shared/tool, which is the moment between that cycle's read of its
// layer's rows and its placement of the version.
type raceStore struct {
	store.Store
	hook func()
}

func (r *raceStore) GetManifest(ctx context.Context, tenantID, layerID, id, version string) (store.ManifestRecord, error) {
	if id == "shared/tool" && r.hook != nil {
		h := r.hook
		r.hook = nil
		h()
	}
	return r.Store.GetManifest(ctx, tenantID, layerID, id, version)
}

// Spec: §4.7.11 (Link ownership), §4.6 (Same-ID copies), §7.3.5 (Serving
// bundles) — another layer that stores the same bytes at the same (id,
// version) while a cycle runs holds its own copy: the cycle stores and links
// its layer's copy, its bundle links only that copy, and a reader who sees
// only the other layer is not served the hidden layer's bundle, also after
// later cycles of both.
func TestAttestationLinks_RacedSameBytesRowOfAnotherLayerIsAnotherCopy(t *testing.T) {
	f := newAttestFixture(t, "none")
	ctx := context.Background()
	shared := agentArtifact("Shared tool")
	f.write(map[string]string{"shared/tool/ARTIFACT.md": shared})
	team := f.config()
	team.Public = true
	if err := f.st.PutLayerConfig(ctx, team); err != nil {
		t.Fatal(err)
	}

	otherDir := t.TempDir()
	writeTree(t, otherDir, map[string]string{
		"secret/plan/ARTIFACT.md": agentArtifact("Acquisition plan"),
		"shared/tool/ARTIFACT.md": shared,
	})
	content, err := ingest.LayerContent(os.DirFS(otherDir))
	if err != nil {
		t.Fatal(err)
	}
	var subjects []sh.Subject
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

	// The team layer's cycle commits shared/tool@1.0.0 after the hidden
	// layer's cycle read the rows and before it places that version.
	rs := &raceStore{Store: f.st, hook: func() { f.mustCycle() }}
	claim, _, claimed, err := ingest.ClaimLayer(ctx, f.st, "tenant-1", "hidden")
	if err != nil {
		t.Fatal(err)
	}
	res, err := ingest.Ingest(ctx, rs, ingest.Request{
		TenantID: "tenant-1", LayerID: "hidden", IngestClaim: claim,
		Files: source.ConfinedFS(otherDir), Clock: f.clock, Attestation: f.cfg.Cycle(claimed, claim),
	})
	if err != nil {
		t.Fatal(err)
	}
	stored := false
	for _, ing := range res.Ingested {
		stored = stored || ing.ArtifactID == "shared/tool" && ing.Accepted
	}
	if !stored || res.Idempotent != 0 || len(res.Conflicts) != 0 {
		t.Errorf("hidden cycle: ingested=%+v idempotent=%d conflicts=%+v, want shared/tool stored as the hidden layer's copy",
			res.Ingested, res.Idempotent, res.Conflicts)
	}

	// Later cycles of both layers link the bundle to the hidden layer's copy
	// of shared/tool alone.
	f.mustCycle()
	cycleLayer(t, f, "hidden", otherDir)
	links, err := f.st.ListAttestationLinks(ctx, "tenant-1", store.LinkFilter{Digest: digest})
	if err != nil {
		t.Fatal(err)
	}
	hiddenLinked := false
	for _, l := range links {
		if l.ArtifactID == "shared/tool" && l.Layer != "hidden" {
			t.Errorf("the hidden layer's bundle is linked to the team layer's shared/tool: %+v", l)
		}
		hiddenLinked = hiddenLinked || l.ArtifactID == "shared/tool" && l.Layer == "hidden"
	}
	if !hiddenLinked {
		t.Errorf("the hidden layer's bundle links no copy of shared/tool: %+v", links)
	}
	teamLinks, err := f.st.ListAttestationLinks(ctx, "tenant-1", store.LinkFilter{LayerID: f.config().ID, ArtifactID: "shared/tool"})
	if err != nil || len(teamLinks) != 0 {
		t.Errorf("the team layer's copy carries links %+v %v, want none", teamLinks, err)
	}
	bob := layer.Identity{Sub: "bob", IsAuthenticated: true}
	if _, err := core.New(f.st, "tenant-1", nil).LoadAttestation(ctx, bob, digest); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("bob, who sees only the public team layer, read the hidden layer's bundle: %v", err)
	}
}

// Spec: §7.3.5 (Serving bundles) — a bundle whose statement lists an
// artifact subject naming a served version of a layer the caller cannot see,
// by ID and package digest, is withheld from that caller with the not-found
// answer, even when a version the caller sees links it. A subject naming no
// served version, such as an artifact removed after signing, withholds
// nothing.
func TestAttestationServing_BundleNamingAHiddenVersionIsWithheld(t *testing.T) {
	f := newAttestFixture(t, "none")
	ctx := context.Background()
	team := f.config()
	team.Public = true
	if err := f.st.PutLayerConfig(ctx, team); err != nil {
		t.Fatal(err)
	}
	otherDir := t.TempDir()
	writeTree(t, otherDir, map[string]string{"secret/plan/ARTIFACT.md": agentArtifact("Acquisition plan")})
	if err := f.st.PutLayerConfig(ctx, store.LayerConfig{
		TenantID: "tenant-1", ID: "hidden", SourceType: "local", LocalPath: otherDir, TrustMode: "none",
		Groups: []string{"m-and-a"},
	}); err != nil {
		t.Fatal(err)
	}
	cycleLayer(t, f, "hidden", otherDir)
	content, err := ingest.LayerContent(os.DirFS(otherDir))
	if err != nil {
		t.Fatal(err)
	}
	hidden := sh.Subject{Name: content.Subjects[0].Name, SHA256: strings.TrimPrefix(content.Subjects[0].Digest, "sha256:")}
	gone := sh.Subject{Name: "finance/gone", SHA256: strings.Repeat("ab", 32)}
	// One link per signer key holds the bundle with the latest attested
	// time, so each bundle is placed on its own.
	naming := f.sign(append(f.subjects(), hidden), time.Minute)
	f.place(naming)
	f.mustCycle()

	reg := core.New(f.st, "tenant-1", nil)
	bob := layer.Identity{Sub: "bob", IsAuthenticated: true}
	alice := layer.Identity{Sub: "alice", IsAuthenticated: true, Groups: []string{"m-and-a"}}
	if _, err := reg.LoadAttestation(ctx, bob, attest.AttestationDigest(naming)); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("bob read a bundle that names the hidden secret/plan: %v", err)
	}
	if _, err := reg.LoadAttestation(ctx, alice, attest.AttestationDigest(naming)); err != nil {
		t.Errorf("alice, who sees both layers, was refused the bundle: %v", err)
	}
	stale := f.sign(append(f.subjects(), gone), 2*time.Minute)
	f.place(stale)
	f.mustCycle()
	if _, err := reg.LoadAttestation(ctx, bob, attest.AttestationDigest(stale)); err != nil {
		t.Errorf("bob was refused a bundle whose extra subject names no served version: %v", err)
	}
}
