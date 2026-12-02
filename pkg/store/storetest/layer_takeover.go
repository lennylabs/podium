package storetest

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// takeArtifact covers the §4.6 takeover an admin-defined layer's cycle runs
// in one transaction. A put the store refuses changes nothing. Otherwise every
// row of the ID that a user-defined layer holds goes, served or soft-deleted,
// with the outbox entries and the peer overlap records of the deleted
// versions, the overlap records and computation of the ID, the dependency
// edges from the ID, and the attestation links and bundles no version holds,
// and the put is stored with its outbox entry. Rows of admin-defined layers,
// other IDs, and other tenants stay.
//
// Spec: §4.6 (Collisions), §4.7.11 (Attestation storage)
func takeArtifact(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	mustCreateTenant(t, s, "u")
	// Every backend keeps the §4.7 vector outbox the takeover clears.
	ob := s.(store.VectorOutbox)
	at := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	for _, cfg := range []store.LayerConfig{
		{TenantID: "t", ID: "org", SourceType: "local"},
		{TenantID: "t", ID: "bob", SourceType: "git", UserDefined: true, Owner: "bob", Users: []string{"bob"}},
		{TenantID: "t", ID: "carol", SourceType: "git", UserDefined: true, Owner: "carol", Users: []string{"carol"}},
		{TenantID: "u", ID: "bob", SourceType: "git", UserDefined: true, Owner: "bob", Users: []string{"bob"}},
	} {
		must(t, s.PutLayerConfig(ctx, cfg))
	}
	row := func(tenant, id, version, layer string) store.ManifestRecord {
		return store.ManifestRecord{TenantID: tenant, ArtifactID: id, Version: version, Layer: layer,
			ContentHash: "sha256:" + tenant + id + version + layer, Type: "skill", IngestedAt: at}
	}
	pending := func(r store.ManifestRecord) store.VectorPending {
		return store.VectorPending{TenantID: r.TenantID, ArtifactID: r.ArtifactID, Version: r.Version, Text: r.Layer,
			EnqueuedAt: at, NextRetryAt: at}
	}
	must(t, ob.PutManifestWithVectorPending(ctx, row("t", "x", "0.9.0", "bob"), pending(row("t", "x", "0.9.0", "bob")), ""))
	must(t, s.SoftDeleteArtifacts(ctx, "t", "bob", []string{"x"}, at, ""))
	must(t, ob.PutManifestWithVectorPending(ctx, row("t", "x", "1.0.0", "bob"), pending(row("t", "x", "1.0.0", "bob")), ""))
	for _, r := range []store.ManifestRecord{
		row("t", "x", "2.0.0", "carol"), row("t", "x", "3.0.0", "org"),
		row("t", "y", "1.0.0", "bob"), row("u", "x", "1.0.0", "bob"),
	} {
		must(t, s.PutManifest(ctx, r))
	}
	// Spec: §4.6 — the takeover deletes the edges the user-defined layers'
	// versions of x recorded and keeps the admin-defined layer's own.
	must(t, s.PutDependency(ctx, "t", store.DependencyEdge{From: "x", To: "y", Kind: "delegates_to", Layer: "bob"}, ""))
	must(t, s.PutDependency(ctx, "t", store.DependencyEdge{From: "x", To: "y", Kind: "mcpServers", Layer: "org"}, ""))
	must(t, s.PutDependency(ctx, "t", store.DependencyEdge{From: "y", To: "x", Kind: "delegates_to", Layer: "bob"}, ""))
	must(t, s.ReplaceOverlapRecords(ctx, "t", store.OverlapComputation{ArtifactID: "x", Version: "1.0.0", ComputedAt: at},
		[]store.OverlapRecord{{Owner: "x", OwnerVersion: "1.0.0", Peer: "y", PeerVersion: "1.0.0", Similarity: 0.9, ComputedAt: at}}))
	must(t, s.ReplaceOverlapRecords(ctx, "t", store.OverlapComputation{ArtifactID: "y", Version: "1.0.0", ComputedAt: at},
		[]store.OverlapRecord{{Owner: "y", OwnerVersion: "1.0.0", Peer: "x", PeerVersion: "1.0.0", Similarity: 0.9, ComputedAt: at}}))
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
			{Layer: "bob", ArtifactID: "x", Version: "1.0.0", Links: link("d-bob")},
			{Layer: "org", ArtifactID: "x", Version: "3.0.0", Links: link("d-org")},
		},
	})
	must(t, err)

	view := func() string {
		var parts []string
		for _, tenant := range []string{"t", "u"} {
			rows, err := s.ListManifestsIncludingDeleted(ctx, tenant)
			must(t, err)
			var out []string
			for _, r := range rows {
				out = append(out, r.ArtifactID+"@"+r.Version+" "+r.Layer)
			}
			sort.Strings(out)
			parts = append(parts, tenant+": "+strings.Join(out, ", "))
		}
		keys, err := ob.ListVectorPendingKeys(ctx, "t")
		must(t, err)
		var pk []string
		for _, k := range keys {
			pk = append(pk, k.ArtifactID+"@"+k.Version)
		}
		sort.Strings(pk)
		edges, err := s.DependentsOf(ctx, "t", "y")
		must(t, err)
		into, err := s.DependentsOf(ctx, "t", "x")
		must(t, err)
		recs, err := s.ListOverlapRecords(ctx, "t")
		must(t, err)
		var ov []string
		for _, r := range recs {
			ov = append(ov, r.Owner+">"+r.Peer+"@"+r.PeerVersion)
		}
		comps, err := s.ListOverlapComputations(ctx, "t")
		must(t, err)
		var cs []string
		for _, c := range comps {
			cs = append(cs, c.ArtifactID)
		}
		sort.Strings(cs)
		bundles, err := s.ListAttestations(ctx, "t")
		must(t, err)
		var digests []string
		for _, b := range bundles {
			digests = append(digests, b.Digest)
		}
		links, err := s.ListAttestationLinks(ctx, "t", store.LinkFilter{})
		must(t, err)
		return strings.Join(append(parts,
			"pending: "+strings.Join(pk, ","),
			fmt.Sprintf("edges into y: %d, into x: %d", len(edges), len(into)),
			"overlaps: "+strings.Join(ov, ","), "computations: "+strings.Join(cs, ","),
			"bundles: "+strings.Join(digests, ","), "links: "+linksView(links)), "\n")
	}
	before := view()

	// A put that a row of an admin-defined layer refuses changes nothing, and
	// an ID no user-defined layer holds takes nothing. The checks render into
	// one comparison with the takeover below.
	clash := row("t", "x", "3.0.0", "org")
	clash.ContentHash = "sha256:other"
	_, clashErr := s.TakeArtifact(ctx, "t", "x", &clash, nil, store.LayerClaim{})
	takenZ, errZ := s.TakeArtifact(ctx, "t", "z", nil, nil, store.LayerClaim{})
	got := fmt.Sprintf("refused: %v, unchanged: %v, take of z: %d %v",
		errors.Is(clashErr, store.ErrImmutableViolation), view() == before, len(takenZ), errZ)

	put := row("t", "x", "1.0.0", "org")
	putPending := pending(put)
	taken, err := s.TakeArtifact(ctx, "t", "x", &put, &putPending, store.LayerClaim{})
	must(t, err)
	var tv []string
	for _, r := range taken {
		tv = append(tv, r.Layer+"@"+r.Version)
	}
	sort.Strings(tv)
	rec, err := s.GetManifest(ctx, "t", "org", "x", "1.0.0")
	must(t, err)
	got += "\n" + strings.Join(tv, ",") + "\n" + view() + "\nx@1.0.0 is the put: " + fmt.Sprint(rec.ContentHash == put.ContentHash)
	want := strings.Join([]string{
		"refused: true, unchanged: true, take of z: 0 <nil>",
		"bob@0.9.0,bob@1.0.0,carol@2.0.0",
		"t: x@1.0.0 org, x@3.0.0 org, y@1.0.0 bob",
		"u: x@1.0.0 bob",
		"pending: x@1.0.0",
		"edges into y: 1, into x: 1",
		"overlaps: ", "computations: y",
		"bundles: d-org",
		"links: [x@3.0.0 p/public-good/iss/id=d-org:verified:k]",
		"x@1.0.0 is the put: true",
	}, "\n")
	if got != want {
		t.Errorf("takeover:\n%s\nwant:\n%s", got, want)
	}
}
