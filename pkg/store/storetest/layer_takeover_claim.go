package storetest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
)

// takeoverFollowsTheClaim covers the §4.6 takeover under the cycle's claim:
// a takeover whose admin-defined layer still holds the claim takes the ID; one
// whose layer an unregister cleared the claim of, or that a later claim
// superseded, returns ErrIngestSuperseded and changes nothing, so the
// unregistered layer holds no live version and the user-defined row stays.
//
// Spec: §4.6 (Collisions), §7.3.1 (Removed artifacts)
func takeoverFollowsTheClaim(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "bob", SourceType: "git", UserDefined: true, Owner: "bob", Users: []string{"bob"}}))
	must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "org", SourceType: "local", LocalPath: "/org", Organization: true}))
	row := func(id, version, layer string) store.ManifestRecord {
		r := manifestRec("t", id, version, "sha256:"+id+version+layer)
		r.Layer = layer
		return r
	}
	for _, id := range []string{"x", "y", "z"} {
		mustPut(t, s, row(id, "1.0.0", "bob"))
	}
	view := func(id string) string {
		var parts []string
		for _, l := range []string{"bob", "org"} {
			rows, err := s.ListManifestsIncludingDeleted(ctx, "t")
			must(t, err)
			for _, r := range rows {
				if r.ArtifactID == id && r.Layer == l {
					parts = append(parts, fmt.Sprintf("%s@%s live=%v", l, r.Version, r.DeletedAt == nil))
				}
			}
		}
		return strings.Join(parts, " ")
	}
	var got []string
	_, _, err := s.ClaimLayerIngest(ctx, "t", "org", "c1")
	must(t, err)
	put := row("x", "2.0.0", "org")
	_, err = s.TakeArtifact(ctx, "t", "x", &put, nil, store.LayerClaim{Layer: "org", Claim: "c1"})
	got = append(got, fmt.Sprintf("held err=%v x: %s", err, view("x")))
	_, _, err = s.ClaimLayerIngest(ctx, "t", "org", "c2")
	must(t, err)
	put = row("y", "2.0.0", "org")
	_, err = s.TakeArtifact(ctx, "t", "y", &put, nil, store.LayerClaim{Layer: "org", Claim: "c1"})
	got = append(got, fmt.Sprintf("superseded=%v y: %s", errors.Is(err, store.ErrIngestSuperseded), view("y")))
	must(t, s.DeleteLayerConfig(ctx, "t", "org"))
	put = row("z", "2.0.0", "org")
	_, err = s.TakeArtifact(ctx, "t", "z", &put, nil, store.LayerClaim{Layer: "org", Claim: "c2"})
	_, nilErr := s.TakeArtifact(ctx, "t", "z", nil, nil, store.LayerClaim{Layer: "org", Claim: "c2"})
	got = append(got, fmt.Sprintf("unregistered=%v/%v z: %s", errors.Is(err, store.ErrIngestSuperseded), errors.Is(nilErr, store.ErrIngestSuperseded), view("z")))
	want := strings.Join([]string{
		"held err=<nil> x: org@2.0.0 live=true",
		"superseded=true y: bob@1.0.0 live=true",
		"unregistered=true/true z: bob@1.0.0 live=true",
	}, "\n")
	if s := strings.Join(got, "\n"); s != want {
		t.Errorf("takeover under the claim:\n%s\nwant:\n%s", s, want)
	}
}
