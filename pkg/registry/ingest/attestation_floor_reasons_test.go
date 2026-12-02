package ingest_test

import (
	"context"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §7.3.1 (Trust floor read), §4.7.11 (Policy that became invalid,
// Served outcome) — the trust floor read and the cycle agree. For a policy
// that is valid with no floor and that a floor makes invalid, the first
// reason layer.FloorReasons gives is the constraint the cycle's policy check
// refuses it with, which is also the constraint of the served outcome and
// of the tenant PATCH's invalid_layers; a policy the cycle admits under a
// floor has no reason. The sweep covers every mode, the trust default at
// none and at warn, requirement counts, configured and unconfigured
// instances, key-based signers, required types, and signer lists.
func TestFloorReasons_FirstReasonIsTheCycleConstraint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const issuer = "https://token.actions.githubusercontent.com"
	bound := store.TrustSigner{Issuer: issuer, Identity: "https://github.com/acme/finance/.github/workflows/a.yml@refs/heads/main",
		SourceRepository: "https://github.com/acme/finance", SourceRepositoryRef: "refs/heads/main"}
	github := bound
	github.Instance = "github"
	unconfigured := bound
	unconfigured.Instance = "acme-sigstore"
	key := store.TrustSigner{PublicKey: "-----BEGIN PUBLIC KEY-----\nMFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE\n-----END PUBLIC KEY-----\n"}
	instances := map[string]sign.AttestationInstance{sign.PublicGoodInstance: {Name: sign.PublicGoodInstance}, "github": {Name: "github"}}
	known := layer.TrustInstances(func(n string) bool { _, ok := instances[n]; return ok })

	var policies []store.LayerConfig
	for _, mode := range []string{"", "none", "warn", "require", "REQUIRE"} {
		for _, reqs := range [][]store.TrustRequirement{
			nil,
			{{Signers: []store.TrustSigner{bound}}},
			{{Signers: []store.TrustSigner{github, key}}},
			{{Signers: []store.TrustSigner{unconfigured}}},
			{{Signers: []store.TrustSigner{bound}}, {Signers: []store.TrustSigner{github}}},
			{{}},
		} {
			for _, types := range [][]string{nil, {"hook"}} {
				policies = append(policies, store.LayerConfig{TenantID: "acme", ID: "finance", SourceType: "git",
					Repo: "https://github.com/acme/finance", TrustMode: mode, TrustRequirements: reqs, TrustRequireTypes: types})
			}
		}
	}
	var floors []store.TrustFloor
	for _, mode := range []string{"", "none", "warn", "require"} {
		for _, types := range [][]string{nil, {"hook"}} {
			for _, signers := range [][]store.TrustFloorSigner{nil, {{Issuer: issuer, SourceRepositoryOwner: "https://github.com/acme"}}, {{Issuer: issuer, Instance: "github"}}} {
				f := store.TrustFloor{Mode: mode, RequireTypes: types, Signers: signers}
				if f.Validate() == nil {
					floors = append(floors, f)
				}
			}
		}
	}
	checked := map[string]bool{}
	for _, def := range []string{"", "none", "warn"} {
		for _, f := range floors {
			cfg := &ingest.AttestationConfig{Instances: instances, DefaultMode: def,
				Floors: func(context.Context, string) (store.TrustFloor, error) { return f, nil }}
			bare := &ingest.AttestationConfig{Instances: instances, DefaultMode: def}
			for _, lc := range policies {
				withFloor, err := cfg.PolicyConstraint(ctx, lc)
				if err != nil {
					t.Fatal(err)
				}
				withoutFloor, err := bare.PolicyConstraint(ctx, lc)
				if err != nil {
					t.Fatal(err)
				}
				reasons := layer.FloorReasons(lc, f, known, def)
				switch {
				case withFloor == "" && len(reasons) != 0:
					t.Errorf("mode %q reqs %+v types %v under %+v (default %q): the cycle admits, reasons %+v",
						lc.TrustMode, lc.TrustRequirements, lc.TrustRequireTypes, f, def, reasons)
				case withoutFloor == "" && withFloor != "":
					if len(reasons) == 0 || reasons[0].Constraint != withFloor {
						t.Errorf("mode %q reqs %+v types %v under %+v (default %q): the cycle refuses with %s, reasons %+v",
							lc.TrustMode, lc.TrustRequirements, lc.TrustRequireTypes, f, def, withFloor, reasons)
					}
					checked[withFloor] = true
				}
			}
		}
	}
	for _, c := range []string{layer.ConstraintNoRequirements, layer.ConstraintUnknownInstance, layer.ConstraintBelowFloor,
		layer.ConstraintMissingRequiredType, layer.ConstraintSignerOutsideFloor, layer.ConstraintPolicyRule} {
		if !checked[c] {
			t.Errorf("the sweep reached no floor-only layer refused with %s", c)
		}
	}
}
