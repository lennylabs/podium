package layer_test

import (
	"encoding/json"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/store"
)

// reasonsJSON encodes reasons as the trust floor read encodes them.
func reasonsJSON(t *testing.T, reasons []layer.FloorReason) string {
	t.Helper()
	b, err := json.Marshal(reasons)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// githubKnown configures the github instance beside public-good.
var githubKnown = layer.TrustInstances(func(n string) bool { return n == "github" })

// Spec: §7.3.1 (Trust floor read), §4.7.11 (Tenant trust floor, Policy that
// became invalid) — FloorReasons lists every case in which the floor makes
// a policy invalid, in the order a cycle checks them: no_requirements,
// unknown_instance, and policy_rule only where the floor raises an empty
// mode with the trust default at none; below_floor with the stored mode;
// missing_required_type once for each type in the floor's order; and
// signer_outside_floor with the positions of each signer that matches no
// entry, a key-based signer included. A policy the floor leaves valid has
// no reason.
func TestFloorReasons_Cases(t *testing.T) {
	t.Parallel()
	owner := store.TrustFloorSigner{Issuer: ghIssuer, SourceRepositoryOwner: "https://github.com/acme"}
	ownerID := store.TrustFloorSigner{Issuer: ghIssuer, SourceRepositoryOwnerID: "42"}
	keySigner := store.TrustSigner{PublicKey: "-----BEGIN PUBLIC KEY-----\nx\n-----END PUBLIC KEY-----\n"}
	otherInstance := boundSigner()
	otherInstance.Instance = "acme-sigstore"
	anySource := store.TrustSigner{Issuer: ghIssuer, Identity: ownWorkflow, AnySource: true, SourceRepositoryRef: "refs/heads/main"}
	anyRef := boundSigner()
	anyRef.SourceRepositoryRef, anyRef.AnyRef = "", true
	two := func(mode string, first, second []store.TrustSigner) store.LayerConfig {
		cfg := policy(mode)
		cfg.TrustRequirements = []store.TrustRequirement{{Signers: first, CoversLayer: true}, {Signers: second}}
		return cfg
	}
	types := func(cfg store.LayerConfig, ts ...string) store.LayerConfig { cfg.TrustRequireTypes = ts; return cfg }
	noSigner := policy("")
	noSigner.TrustRequirements = []store.TrustRequirement{{}}
	cases := []struct {
		name  string
		cfg   store.LayerConfig
		floor store.TrustFloor
		def   string
		want  string
	}{
		{"zero floor", policy("none"), store.TrustFloor{}, "", `null`},
		{"floor met", types(policy("warn", boundSigner()), "hook"), store.TrustFloor{Mode: "warn", RequireTypes: []string{"hook"}, Signers: []store.TrustFloorSigner{owner}}, "", `null`},
		{"explicit none below", policy("none"), store.TrustFloor{Mode: "warn"}, "", `[{"constraint":"below_floor","trust_mode":"none"}]`},
		{"warn below require", policy("warn", boundSigner()), store.TrustFloor{Mode: "require"}, "", `[{"constraint":"below_floor","trust_mode":"warn"}]`},
		{"floor raises an empty mode with no requirement", policy(""), store.TrustFloor{Mode: "warn"}, "", `[{"constraint":"no_requirements"}]`},
		{"floor raises with the default named none", policy(""), store.TrustFloor{Mode: "require"}, "none", `[{"constraint":"no_requirements"}]`},
		{"default raises the empty mode", policy(""), store.TrustFloor{Mode: "require"}, "warn", `null`},
		{"explicit mode with no requirement", policy("warn"), store.TrustFloor{Mode: "warn"}, "", `null`},
		{"unknown instance under a raised mode", two("", []store.TrustSigner{boundSigner(), otherInstance}, []store.TrustSigner{otherInstance}), store.TrustFloor{Mode: "warn"}, "",
			`[{"constraint":"unknown_instance","requirement":0,"signer":1},{"constraint":"unknown_instance","requirement":1,"signer":0}]`},
		{"unknown instance under an explicit mode", policy("warn", otherInstance), store.TrustFloor{Mode: "warn"}, "", `null`},
		{"unknown instance under a default-raised mode", policy("", otherInstance), store.TrustFloor{Mode: "warn"}, "warn", `null`},
		{"policy rule under a raised mode", noSigner, store.TrustFloor{Mode: "warn"}, "", `[{"constraint":"policy_rule"}]`},
		{"policy rule under a default-raised mode", noSigner, store.TrustFloor{Mode: "warn"}, "require", `null`},
		{"policy rule under an explicit mode", func() store.LayerConfig { c := noSigner; c.TrustMode = "warn"; return c }(), store.TrustFloor{Mode: "warn"}, "", `null`},
		{"types in the floor's order", policy("warn", boundSigner()), store.TrustFloor{Mode: "warn", RequireTypes: []string{"mcp-server", "hook"}}, "",
			`[{"constraint":"missing_required_type","type":"mcp-server"},{"constraint":"missing_required_type","type":"hook"}]`},
		{"key-based signer", policy("warn", keySigner), store.TrustFloor{Signers: []store.TrustFloorSigner{owner}}, "",
			`[{"constraint":"signer_outside_floor","requirement":0,"signer":0}]`},
		{"derived owner matches", policy("warn", boundSigner()), store.TrustFloor{Signers: []store.TrustFloorSigner{owner}}, "", `null`},
		{"derived binding against an owner identifier", policy("warn", boundSigner()), store.TrustFloor{Signers: []store.TrustFloorSigner{ownerID}}, "",
			`[{"constraint":"signer_outside_floor","requirement":0,"signer":0}]`},
		{"any_source against an owner", policy("warn", anySource), store.TrustFloor{Signers: []store.TrustFloorSigner{owner}}, "",
			`[{"constraint":"signer_outside_floor","requirement":0,"signer":0}]`},
		{"any_source against an identity", policy("warn", anySource), store.TrustFloor{Signers: []store.TrustFloorSigner{{Issuer: ghIssuer, Identity: ownWorkflow}}}, "",
			`[{"constraint":"signer_outside_floor","requirement":0,"signer":0}]`},
		{"any_ref against a ref", policy("warn", anyRef), store.TrustFloor{Signers: []store.TrustFloorSigner{{Issuer: ghIssuer, SourceRepositoryRef: "refs/heads/main"}}}, "",
			`[{"constraint":"signer_outside_floor","requirement":0,"signer":0}]`},
		{"every case in order", two("", []store.TrustSigner{otherInstance}, []store.TrustSigner{boundSigner(), keySigner}),
			store.TrustFloor{Mode: "require", RequireTypes: []string{"hook"}, Signers: []store.TrustFloorSigner{owner}}, "",
			`[{"constraint":"unknown_instance","requirement":0,"signer":0},{"constraint":"missing_required_type","type":"hook"},` +
				`{"constraint":"signer_outside_floor","requirement":0,"signer":0},{"constraint":"signer_outside_floor","requirement":1,"signer":1},` +
				// The key signer's public_key is no PEM block, which breaks
				// another policy rule.
				`{"constraint":"policy_rule"}]`},
		{"below, type, and signer", policy("none", keySigner), store.TrustFloor{Mode: "warn", RequireTypes: []string{"hook"}, Signers: []store.TrustFloorSigner{owner}}, "",
			`[{"constraint":"below_floor","trust_mode":"none"},{"constraint":"missing_required_type","type":"hook"},{"constraint":"signer_outside_floor","requirement":0,"signer":0}]`},
		{"no requirement before the type", policy(""), store.TrustFloor{Mode: "warn", RequireTypes: []string{"hook"}}, "",
			`[{"constraint":"no_requirements"},{"constraint":"missing_required_type","type":"hook"}]`},
		{"policy rule after the signer", func() store.LayerConfig {
			c := policy("", boundSigner())
			c.TrustRequirements = append(c.TrustRequirements, store.TrustRequirement{Signers: []store.TrustSigner{boundSigner()}})
			return c
		}(), store.TrustFloor{Mode: "warn", Signers: []store.TrustFloorSigner{ownerID}}, "",
			`[{"constraint":"signer_outside_floor","requirement":0,"signer":0},{"constraint":"signer_outside_floor","requirement":1,"signer":0},{"constraint":"policy_rule"}]`},
	}
	for _, tc := range cases {
		if got := reasonsJSON(t, layer.FloorReasons(tc.cfg, tc.floor, githubKnown, tc.def)); got != tc.want {
			t.Errorf("%s: FloorReasons = %s, want %s", tc.name, got, tc.want)
		}
	}
}

// Spec: §4.7.11 (Tenant trust floor), §7.3.1 (Trust floor read) — a stored
// trust_mode the registry cannot read has no place in the order, so under
// every floor mode, the empty mode included, neither CheckFloor nor
// FloorReasons reports below_floor for it; its types and signers are still
// checked.
func TestFloorReasons_UnreadableModeRaisesNoBelowFloor(t *testing.T) {
	t.Parallel()
	entry := []store.TrustFloorSigner{{Issuer: ghIssuer, SourceRepositoryOwnerID: "42"}}
	for _, mode := range []string{"REQUIRE", " require", "enforce"} {
		for _, fm := range []string{"", "none", "warn", "require"} {
			cfg := policy(mode, boundSigner())
			met := store.TrustFloor{Mode: fm}
			if r := layer.CheckFloor(cfg, met, ""); r != nil {
				t.Errorf("mode %q under floor mode %q: CheckFloor = %v, want nil", mode, fm, r)
			}
			if got := layer.FloorReasons(cfg, met, githubKnown, ""); got != nil {
				t.Errorf("mode %q under floor mode %q: FloorReasons = %s, want none", mode, fm, reasonsJSON(t, got))
			}
			f := store.TrustFloor{Mode: fm, Signers: entry}
			if fm == "warn" || fm == "require" {
				f.RequireTypes = []string{"hook"}
			}
			want := `[{"constraint":"signer_outside_floor","requirement":0,"signer":0}]`
			first := layer.ConstraintSignerOutsideFloor
			if f.RequireTypes != nil {
				want = `[{"constraint":"missing_required_type","type":"hook"},` + want[1:]
				first = layer.ConstraintMissingRequiredType
			}
			if got := reasonsJSON(t, layer.FloorReasons(cfg, f, githubKnown, "")); got != want {
				t.Errorf("mode %q under floor %+v: FloorReasons = %s, want %s", mode, f, got, want)
			}
			if r := layer.CheckFloor(cfg, f, ""); r == nil || r.Constraint != first {
				t.Errorf("mode %q under floor %+v: CheckFloor = %v, want %s", mode, f, r, first)
			}
		}
	}
}

// Spec: §4.7.11 (Tenant trust floor, Policy that became invalid) —
// CheckFloor and FloorReasons agree: a floor constraint CheckFloor reports
// is the first floor constraint among the reasons, a policy CheckFloor
// admits carries no floor constraint, and a no_requirements refusal is a
// reason exactly where the floor raises the mode.
func TestFloorReasons_AgreeWithCheckFloor(t *testing.T) {
	t.Parallel()
	floorConstraint := map[string]bool{layer.ConstraintBelowFloor: true, layer.ConstraintMissingRequiredType: true, layer.ConstraintSignerOutsideFloor: true}
	key := store.TrustSigner{PublicKey: "k"}
	var cfgs []store.LayerConfig
	for _, mode := range []string{"", "none", "warn", "require", "REQUIRE"} {
		for _, signers := range [][]store.TrustSigner{nil, {boundSigner()}, {key}, {boundSigner(), key}} {
			for _, ts := range [][]string{nil, {"hook"}} {
				cfg := policy(mode, signers...)
				cfg.TrustRequireTypes = ts
				cfgs = append(cfgs, cfg)
			}
		}
	}
	var floors []store.TrustFloor
	for _, fm := range []string{"", "none", "warn", "require"} {
		for _, ts := range [][]string{nil, {"hook"}} {
			for _, ss := range [][]store.TrustFloorSigner{nil, {{Issuer: ghIssuer, SourceRepositoryOwner: "https://github.com/acme"}}} {
				floors = append(floors, store.TrustFloor{Mode: fm, RequireTypes: ts, Signers: ss})
			}
		}
	}
	for _, cfg := range cfgs {
		for _, f := range floors {
			for _, def := range []string{"", "warn"} {
				r := layer.CheckFloor(cfg, f, def)
				var firstFloor string
				hasNoReq := false
				for _, reason := range layer.FloorReasons(cfg, f, githubKnown, def) {
					if floorConstraint[reason.Constraint] && firstFloor == "" {
						firstFloor = reason.Constraint
					}
					hasNoReq = hasNoReq || reason.Constraint == layer.ConstraintNoRequirements
				}
				switch {
				case r == nil && firstFloor != "":
					t.Errorf("%+v under %+v (default %q): CheckFloor admits, reasons carry %s", cfg, f, def, firstFloor)
				case r != nil && floorConstraint[r.Constraint] && r.Constraint != firstFloor:
					t.Errorf("%+v under %+v (default %q): CheckFloor %s, first floor reason %q", cfg, f, def, r.Constraint, firstFloor)
				}
				raised := cfg.TrustMode == "" && (f.Mode == "warn" || f.Mode == "require") && def == ""
				if wantNoReq := raised && len(cfg.TrustRequirements) == 0; hasNoReq != wantNoReq {
					t.Errorf("%+v under %+v (default %q): no_requirements = %v, want %v", cfg, f, def, hasNoReq, wantNoReq)
				}
			}
		}
	}
}

// Spec: §4.7.11 (Policy changes) — a reason reads in a log line as its
// constraint and the member it names.
func TestFloorReason_String(t *testing.T) {
	t.Parallel()
	zero, one := 0, 1
	for _, tc := range []struct {
		r    layer.FloorReason
		want string
	}{
		{layer.FloorReason{Constraint: "below_floor", TrustMode: "none"}, `below_floor (trust_mode "none")`},
		{layer.FloorReason{Constraint: "missing_required_type", Type: "hook"}, `missing_required_type (type "hook")`},
		{layer.FloorReason{Constraint: "signer_outside_floor", Requirement: &zero, Signer: &one}, `signer_outside_floor (trust_requirements[0].signers[1])`},
		{layer.FloorReason{Constraint: "no_requirements"}, `no_requirements`},
	} {
		if got := tc.r.String(); got != tc.want {
			t.Errorf("String() = %q, want %q", got, tc.want)
		}
	}
}

// Spec: §7.3.1 (Trust floor read), §4.7.11 (Policy that became invalid) —
// policy_rule is its own case under a mode the floor raises, so it is
// listed beside no_requirements and unknown_instance when the policy also
// breaks another policy rule: a policy with no requirement that lists a
// type, and a git layer whose signer names an unconfigured instance and
// that sets trust_layer_root. The same git layer with a public-good signer
// is listed with policy_rule alone.
func TestFloorReasons_PolicyRuleBesideRaisedCases(t *testing.T) {
	t.Parallel()
	floor := store.TrustFloor{Mode: "warn"}
	noReq := store.LayerConfig{ID: "a", SourceType: "local", TrustRequireTypes: []string{"hook"}}
	gone := boundSigner()
	gone.Instance = "gone"
	rooted := policy("", gone)
	rooted.TrustLayerRoot = "sub"
	control := policy("", boundSigner())
	control.TrustLayerRoot = "sub"
	for _, tc := range []struct {
		name string
		cfg  store.LayerConfig
		want string
	}{
		{"no requirement and a listed type", noReq, `[{"constraint":"no_requirements"},{"constraint":"policy_rule"}]`},
		{"unconfigured instance and a git trust_layer_root", rooted, `[{"constraint":"unknown_instance","requirement":0,"signer":0},{"constraint":"policy_rule"}]`},
		{"public-good signer and a git trust_layer_root", control, `[{"constraint":"policy_rule"}]`},
	} {
		if got := reasonsJSON(t, layer.FloorReasons(tc.cfg, floor, nil, "none")); got != tc.want {
			t.Errorf("%s: FloorReasons = %s, want %s", tc.name, got, tc.want)
		}
	}
}
