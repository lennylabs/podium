package core_test

import (
	"context"
	"errors"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §7.3.5 (Attestation coverage), §4.7.11 (Served outcome) — the
// coverage report fails with registry.unavailable when the versions or the
// layer of a verified version cannot be read, and reads the layer of a
// verified version once however many of its versions it counts.
func TestAttestationCoverage_ReadFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := attFixture(t, store.LayerConfig{TenantID: "t", ID: "L", Public: true})
	reg := core.New(st, "t", nil)
	decided := 0
	reg.WithAttestationPolicyCheck(func(context.Context, store.LayerConfig) (string, error) {
		decided++
		return "", nil
	})
	id := layer.Identity{IsPublic: true}
	for _, f := range []string{"manifests", "layer"} {
		st.fail = map[string]bool{f: true}
		if _, err := reg.AttestationCoverage(ctx, id); !errors.Is(err, core.ErrUnavailable) {
			t.Errorf("%s: AttestationCoverage = %v, want ErrUnavailable", f, err)
		}
	}
	st.fail = map[string]bool{}
	for _, v := range []string{"1.1.0", "1.2.0"} {
		rec, err := st.GetManifest(ctx, "t", "L", "a/x", "1.0.0")
		if err != nil {
			t.Fatal(err)
		}
		rec.ArtifactID, rec.Version = "a/"+v, v
		if err := st.PutManifest(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	decided = 0
	r, err := reg.AttestationCoverage(ctx, id)
	if err != nil || r.Totals.Verified != 3 || len(r.Layers) != 1 || decided != 1 {
		t.Errorf("coverage = %+v, %v, policy decided %d times, want 3 verified and one decision", r, err, decided)
	}
}
