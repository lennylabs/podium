package storetest

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// deleteArtifactRowsOfLayers covers the §4.6 deletion an admin-defined
// layer's cycle makes when it takes an ID from user-defined layers: every row
// of the ID that a named layer holds goes, served or soft-deleted, with the
// attestation links of the deleted versions and each bundle no version links
// afterwards. Rows of other layers, of other IDs, and of other tenants stay,
// and an empty layer list deletes nothing.
//
// Spec: §4.6 (Collisions), §4.7.11 (Attestation storage)
func deleteArtifactRowsOfLayers(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	mustCreateTenant(t, s, "u")
	at := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	row := func(tenant, id, version, layer string) store.ManifestRecord {
		return store.ManifestRecord{TenantID: tenant, ArtifactID: id, Version: version, Layer: layer,
			ContentHash: "sha256:" + tenant + id + version, Type: "skill", IngestedAt: at}
	}
	must(t, s.PutManifest(ctx, row("t", "x", "0.9.0", "bob")))
	must(t, s.SoftDeleteArtifacts(ctx, "t", "bob", []string{"x"}, at, ""))
	for _, r := range []store.ManifestRecord{
		row("t", "x", "1.0.0", "bob"), row("t", "x", "2.0.0", "carol"), row("t", "x", "3.0.0", "org"),
		row("t", "y", "1.0.0", "bob"), row("u", "x", "1.0.0", "bob"),
	} {
		must(t, s.PutManifest(ctx, r))
	}
	bundle := func(digest string) store.StoredAttestation {
		return store.StoredAttestation{Digest: digest, Bundle: []byte(digest), LayerID: "L", PredicateType: "p",
			Instance: "public-good", SignerIssuer: "iss", SignerIdentity: "id", AttestedAt: at, StoredAt: at}
	}
	link := func(digest string) []store.AttestationLink {
		return []store.AttestationLink{{PredicateType: "p", Instance: "public-good", SignerIssuer: "iss",
			SignerIdentity: "id", Digest: digest, Verdict: "verified", VerifiedUnder: "k", LinkedAt: at}}
	}
	_, err := s.WriteAttestations(ctx, "t", "", "", store.AttestationWrites{
		Bundles: []store.StoredAttestation{bundle("d-bob"), bundle("d-org")},
		Versions: []store.VersionAttestations{
			{ArtifactID: "x", Version: "1.0.0", Links: link("d-bob")},
			{ArtifactID: "x", Version: "3.0.0", Links: link("d-org")},
		},
	})
	must(t, err)

	must(t, s.DeleteArtifactRowsOfLayers(ctx, "t", "x", nil))
	must(t, s.DeleteArtifactRowsOfLayers(ctx, "t", "x", []string{"bob", "carol"}))

	view := func(tenant string) string {
		rows, err := s.ListManifestsIncludingDeleted(ctx, tenant)
		must(t, err)
		var out []string
		for _, r := range rows {
			out = append(out, r.ArtifactID+"@"+r.Version+" "+r.Layer)
		}
		sort.Strings(out)
		return strings.Join(out, ", ")
	}
	bundles, err := s.ListAttestations(ctx, "t")
	must(t, err)
	var digests []string
	for _, b := range bundles {
		digests = append(digests, b.Digest)
	}
	links, err := s.ListAttestationLinks(ctx, "t", store.LinkFilter{})
	must(t, err)
	got := strings.Join([]string{view("t"), view("u"), strings.Join(digests, ","), linksView(links)}, "\n")
	want := strings.Join([]string{
		"x@3.0.0 org, y@1.0.0 bob",
		"x@1.0.0 bob",
		"d-org",
		"[x@3.0.0 p/public-good/iss/id=d-org:verified:k]",
	}, "\n")
	if got != want {
		t.Errorf("after the takeover deletion:\n%s\nwant:\n%s", got, want)
	}
}
