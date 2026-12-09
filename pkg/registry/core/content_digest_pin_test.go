package core_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/version"
)

// digestPin returns the sha384: pin of a stored row: the §4.7.10 content
// digest of its bytes.
func digestPin(rec store.ManifestRecord) string {
	_, digest := version.CanonicalDigests(rec.Frontmatter, rec.SkillRaw, nil)
	return digest
}

// Spec: §4.7.6 (Resolution within one layer) — a sha384: pin selects the
// serving layer's version whose content digest matches, in either case of its
// digits; a digest that only an overridden copy carries is not found, and a
// load that names that copy's layer serves it.
func TestResolution_ContentDigestPinWithinTheServingLayer(t *testing.T) {
	t.Parallel()
	reg, st := newResRegistry(t, resWorld{})
	team, _ := st.GetManifest(context.Background(), resTenant, "team-finance", resID, "1.2.0")
	org, _ := st.GetManifest(context.Background(), resTenant, "org-defaults", resID, "1.0.0")
	upper := "sha384:" + strings.ToUpper(strings.TrimPrefix(digestPin(team), "sha384:"))
	for _, pin := range []string{digestPin(team), upper} {
		if got := resServed(t, reg, "bob", core.LoadArtifactOptions{Version: pin}); got != "team-finance 1.2.0 [org-defaults]" {
			t.Errorf("bob pinned to the serving copy's digest %s: %q", pin[:12], got)
		}
	}
	if got := resServed(t, reg, "bob", core.LoadArtifactOptions{Version: digestPin(org)}); got != "-" {
		t.Errorf("bob pinned to the overridden copy's digest: %q, want registry.not_found", got)
	}
	if got := resServed(t, reg, "bob", core.LoadArtifactOptions{Layer: "org-defaults", Version: digestPin(org)}); got != "org-defaults 1.0.0 []" {
		t.Errorf("bob pinned to org-defaults' digest in its layer: %q", got)
	}
	res, err := reg.LoadArtifact(context.Background(), resCallers["bob"], resID, core.LoadArtifactOptions{Version: upper})
	if err != nil || res.ContentDigest != digestPin(team) {
		t.Errorf("served content digest = %q, err %v; want %s", res.ContentDigest, err, digestPin(team))
	}
}

// Spec: §4.7.6 — a candidate that fails admission is skipped while another
// candidate matches, and when no candidate matches, the pin is refused with
// the admission error of the most recently ingested candidate that failed
// rather than reported as not found.
func TestResolution_ContentDigestPinSkipsAndReportsAFailingCandidate(t *testing.T) {
	t.Parallel()
	reg, st := newResRegistry(t, resWorld{})
	team, _ := st.GetManifest(context.Background(), resTenant, "team-finance", resID, "1.2.0")
	// The newest row stores a content hash its bytes do not reproduce, as a
	// row altered in the store after ingest does.
	tampered := resRow(t, st, "team-finance", resID, "1.2.1", 5, func(m *store.ManifestRecord) {
		m.Description = "Pay an invoice, altered."
	})
	tampered.Frontmatter = []byte(strings.Replace(string(tampered.Frontmatter), "altered", "changed", 1))
	tampered.Version, tampered.IngestedAt = "1.2.2", tampered.IngestedAt.Add(1)
	if err := st.PutManifest(context.Background(), tampered); err != nil {
		t.Fatalf("PutManifest: %v", err)
	}
	reg, err := reg.WithLayerRows(context.Background(), resTenant)
	if err != nil {
		t.Fatal(err)
	}
	if got := resServed(t, reg, "bob", core.LoadArtifactOptions{Version: digestPin(team)}); got != "team-finance 1.2.0 [org-defaults]" {
		t.Errorf("a pin a good candidate matches beside a failing one: %q", got)
	}
	for name, pin := range map[string]string{
		"a digest no candidate carries":         "sha384:" + strings.Repeat("e", 96),
		"the digest of the failing row's bytes": digestPin(tampered),
	} {
		_, err := reg.LoadArtifact(context.Background(), resCallers["bob"], resID, core.LoadArtifactOptions{Version: pin})
		if !errors.Is(err, core.ErrContentHashMismatch) || errors.Is(err, core.ErrNotFound) {
			t.Errorf("%s: err = %v, want the admission error of the failing candidate", name, err)
		}
	}
	if got := resServed(t, reg, "alice", core.LoadArtifactOptions{Version: "sha384:" + strings.Repeat("e", 96)}); got != "-" {
		t.Errorf("a pin no candidate of alice's serving layer matches, with none failing: %q, want registry.not_found", got)
	}
}

// Spec: §4.7.6 — the search orders candidates by ingest time and then by
// version, so a candidate ingested at the same time as another resolves by
// its own content digest whichever the store lists first.
func TestResolution_ContentDigestPinAmongCandidatesOfOneIngestTime(t *testing.T) {
	t.Parallel()
	reg, st := newResRegistry(t, resWorld{})
	twin := resRow(t, st, "team-finance", resID, "1.2.5", 1)
	reg, err := reg.WithLayerRows(context.Background(), resTenant)
	if err != nil {
		t.Fatal(err)
	}
	team, _ := st.GetManifest(context.Background(), resTenant, "team-finance", resID, "1.2.0")
	for want, rec := range map[string]store.ManifestRecord{"1.2.0": team, "1.2.5": twin} {
		if got := resServed(t, reg, "bob", core.LoadArtifactOptions{Version: digestPin(rec)}); got != "team-finance "+want+" [org-defaults]" {
			t.Errorf("pin to %s's digest served %q", want, got)
		}
	}
}
