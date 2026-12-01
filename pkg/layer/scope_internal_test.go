package layer

import "testing"

// Spec: §6.3.1 — a version part that begins with "layer:" in any ASCII letter
// case, or that contains a second "@", is not a version pin, so parseScope
// refuses the scope. Before the refusal, parseScope stored the text after the
// first "@" unparsed and AllowsRead ignored it, so a scope its issuer meant to
// confine to one layer granted its resource in every visible layer.
func TestParseScope_RefusesLayerQualifiedVersion(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		"podium:read:finance/*@layer:team-finance",
		"podium:read:finance/*@Layer:team-finance",
		"podium:read:finance/*@LAYER:team-finance",
		"podium:read:finance/*@lAyEr:team-finance",
		"podium:load:finance/ap/pay-invoice@layer:team-finance",
		"podium:read:*@layer:team-finance",
		"podium:read:finance/*@layer:",
		"podium:load:finance/*@layer:team-finance@1.x",
		"podium:load:finance/*@1.x@2",
		"podium:read:finance/*@1@layer:team-finance",
		"podium:read:finance/*@@1",
		"podium:read:finance/*@1@",
	} {
		if sc, ok := parseScope(raw); ok {
			t.Errorf("parseScope(%q) = %+v, true; want refused", raw, sc)
		}
	}
}

// Spec: §6.3.1 — every version part the grammar accepted before the
// layer-qualifier refusal keeps its meaning, including the "1" and "*" pins
// ScopeMatchesVersion accepts, semver pins and ranges, and a pin that names
// "layer" without the colon. A scope without a version part is unchanged.
func TestParseScope_KeepsEveryOtherVersionPart(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw  string
		want Scope
	}{
		{"podium:load:finance/*@1", Scope{Action: "load", Path: "finance", Version: "1", Subtree: true}},
		{"podium:load:finance/*@*", Scope{Action: "load", Path: "finance", Version: "*", Subtree: true}},
		{"podium:load:finance/*@x", Scope{Action: "load", Path: "finance", Version: "x", Subtree: true}},
		{"podium:load:finance/*@1.x", Scope{Action: "load", Path: "finance", Version: "1.x", Subtree: true}},
		{"podium:load:finance/ap/pay-invoice@1.2.3", Scope{Action: "load", Path: "finance/ap/pay-invoice", Version: "1.2.3"}},
		{"podium:load:finance/ap/pay-invoice@1.2.x", Scope{Action: "load", Path: "finance/ap/pay-invoice", Version: "1.2.x"}},
		{"podium:load:finance/ap/pay-invoice@2.0.0-rc.1", Scope{Action: "load", Path: "finance/ap/pay-invoice", Version: "2.0.0-rc.1"}},
		{"podium:load:*@1.x", Scope{Action: "load", Version: "1.x", Subtree: true}},
		{"podium:read:finance/*@layer", Scope{Action: "read", Path: "finance", Version: "layer", Subtree: true}},
		{"podium:read:finance/*@layers:x", Scope{Action: "read", Path: "finance", Version: "layers:x", Subtree: true}},
		{"podium:read:finance/*", Scope{Action: "read", Path: "finance", Subtree: true}},
		{"podium:load:finance/ap/pay-invoice", Scope{Action: "load", Path: "finance/ap/pay-invoice"}},
		{"podium:write:ops/*", Scope{Action: "write", Path: "ops", Subtree: true}},
		{"podium:read:*", Scope{Action: "read", Subtree: true}},
	}
	for _, tc := range cases {
		got, ok := parseScope(tc.raw)
		if !ok || got != tc.want {
			t.Errorf("parseScope(%q) = %+v, %v; want %+v, true", tc.raw, got, ok, tc.want)
		}
	}
}
