package core_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
)

// Spec: §7.2 (Attestation members), §4.7.11 (Link ownership), §4.6 (Same-ID
// copies) — the attestation members of a load name the links of the served
// copy alone. Two public layers each hold a copy of a/x@1.0.0 linked to a
// bundle of its own; a load of either copy, qualified or bare, lists only
// that copy's bundle, never the other layer's bundle of the same artifact
// version.
func TestAttestationMembers_ListTheServedCopysLinksAlone(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	var layers []layer.Layer
	for i, l := range []string{"L", "M"} {
		if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: l, SourceType: "local", LocalPath: "/x", Public: true, Order: i + 1}); err != nil {
			t.Fatal(err)
		}
		layers = append(layers, layer.Layer{ID: l, Precedence: i + 1, Visibility: layer.Visibility{Public: true}})
		m := storetest.Seal(t, store.ManifestRecord{TenantID: "t", ArtifactID: "a/x", Version: "1.0.0", Type: "agent", Layer: l,
			Description: "copy of " + l}, nil, nil)
		if err := st.PutManifest(ctx, m); err != nil {
			t.Fatal(err)
		}
		digest := fmt.Sprintf("sha256:%064x", i+1)
		if _, err := st.WriteAttestations(ctx, "t", "", "", store.AttestationWrites{
			Bundles: []store.StoredAttestation{{Digest: digest, Bundle: []byte("bundle " + l), AttestedAt: at, StoredAt: at}},
			Versions: []store.VersionAttestations{{Layer: l, ArtifactID: "a/x", Version: "1.0.0", Links: []store.AttestationLink{{
				PredicateType: "p", Instance: "github", SignerIssuer: "iss", SignerIdentity: "id-" + l, Digest: digest,
				Verdict: store.VerdictVerified, VerifiedUnder: "k", LinkedAt: at}}}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	reg := core.New(st, "t", layers)
	caller := layer.Identity{Sub: "carol", IsAuthenticated: true}
	view := func(qualifier string) string {
		res, err := reg.LoadArtifact(ctx, caller, "a/x", core.LoadArtifactOptions{Layer: qualifier})
		if err != nil {
			return "error " + err.Error()
		}
		out := res.Layer + ":"
		for _, a := range res.Attestations {
			out += " " + a.Digest[len(a.Digest)-1:]
		}
		return out
	}
	got := view("L") + " | " + view("M") + " | " + view("")
	if want := "L: 1 | M: 2 | M: 2"; got != want {
		t.Errorf("attestation members = %q, want %q", got, want)
	}
}
