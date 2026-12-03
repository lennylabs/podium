package storetest

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// attestationLinksOfCopies pins the layer filter of the link reads over two
// copies of one artifact version: each layer's cycle writes links on its own
// copy, a read filtered by layer returns that copy's links alone, an
// unfiltered read of the version returns both, and the filter of a layer
// whose copy is removed and purged returns nothing although the other copy
// keeps its links.
//
// Spec: §4.7.11 (Link ownership), §4.6 (Same-ID copies)
func attestationLinksOfCopies(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for _, l := range []string{"A", "B"} {
		must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: l, SourceType: "local", LocalPath: "/x"}))
		must(t, s.PutManifest(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: "x", Version: "1.0.0",
			ContentHash: "sha256:" + l, Type: "skill", Layer: l, IngestedAt: at}))
		claim := "c" + l
		_, _, err := s.ClaimLayerIngest(ctx, "t", l, claim)
		must(t, err)
		link := store.AttestationLink{PredicateType: "p", Instance: "public-good", SignerIssuer: "iss", SignerIdentity: "id-" + l,
			Digest: "d" + l, Verdict: store.VerdictUnverified, LinkedAt: at}
		_, err = s.WriteAttestations(ctx, "t", l, claim, store.AttestationWrites{
			Bundles:  []store.StoredAttestation{{Digest: "d" + l, Bundle: []byte("b" + l), LayerID: l, StoredAt: at}},
			Versions: []store.VersionAttestations{{Layer: l, ArtifactID: "x", Version: "1.0.0", ReplaceLinks: true, Links: []store.AttestationLink{link}}},
		})
		must(t, err)
	}
	view := func(f store.LinkFilter) string {
		links, err := s.ListAttestationLinks(ctx, "t", f)
		must(t, err)
		var out []string
		for _, l := range links {
			out = append(out, l.Layer+":"+l.Digest)
		}
		sort.Strings(out)
		return "[" + strings.Join(out, " ") + "]"
	}
	var got []string
	got = append(got, view(store.LinkFilter{LayerID: "A", ArtifactID: "x", Version: "1.0.0"}),
		view(store.LinkFilter{LayerID: "B"}), view(store.LinkFilter{ArtifactID: "x", Version: "1.0.0"}))
	must(t, s.SoftDeleteArtifacts(ctx, "t", "A", []string{"x"}, at.Add(-60*24*time.Hour), ""))
	_, err := PurgeExpired(ctx, s, at.Add(-30*24*time.Hour))
	must(t, err)
	got = append(got, view(store.LinkFilter{LayerID: "A"}), view(store.LinkFilter{LayerID: "B"}))
	want := []string{"[A:dA]", "[B:dB]", "[A:dA B:dB]", "[]", "[B:dB]"}
	if strings.Join(got, " | ") != strings.Join(want, " | ") {
		t.Errorf("links of two copies:\n got  %v\n want %v", got, want)
	}
}

// concurrentCopiesOfOneVersion pins that puts of one artifact version from
// several layers that race each other each store their layer's copy, through
// PutManifest and through the outbox put, with no error and no outbox row of
// another layer replaced.
//
// Spec: §4.6 (Same-ID copies), §4.7 (Version immutability invariant), §13.4
// (Key migrations)
func concurrentCopiesOfOneVersion(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	ob, _ := s.(store.VectorOutbox)
	layers := []string{"L1", "L2", "L3", "L4"}
	const rounds = 10
	var got, want []string
	for round := range rounds {
		id := fmt.Sprintf("copy/%02d", round)
		results := make([]error, len(layers))
		var wg sync.WaitGroup
		for i, l := range layers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				rec := manifestRec("t", id, "1.0.0", "sha:"+l)
				rec.Layer = l
				if ob != nil && i%2 == 1 {
					now := time.Now().UTC()
					results[i] = ob.PutManifestWithVectorPending(ctx, rec, store.VectorPending{TenantID: "t", ArtifactID: id,
						Version: "1.0.0", Text: "x", EnqueuedAt: now, NextRetryAt: now}, "")
					return
				}
				results[i] = s.PutManifest(ctx, rec)
			}()
		}
		wg.Wait()
		rows, err := s.ListManifestsInLayers(ctx, "t", layers, id)
		must(t, err)
		got = append(got, fmt.Sprintf("%s %v %d", id, results, len(rows)))
		want = append(want, fmt.Sprintf("%s [<nil> <nil> <nil> <nil>] %d", id, len(layers)))
	}
	queued := rounds * len(layers) / 2
	if ob != nil {
		keys, err := ob.ListVectorPendingKeys(ctx, "t")
		must(t, err)
		queued = len(keys)
	}
	got = append(got, fmt.Sprintf("outbox rows %d", queued))
	want = append(want, fmt.Sprintf("outbox rows %d", rounds*len(layers)/2))
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("racing copies:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
