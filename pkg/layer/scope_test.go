package layer_test

import (
	"reflect"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
)

// Spec: §6.3.1 — ReadGrants returns the read and load grants AllowsRead
// consults, in order, and no write grant.
func TestScopeSet_ReadGrants(t *testing.T) {
	t.Parallel()
	set := layer.ParseScopes([]string{"podium:write:ops/*", "podium:read:ops/*", "podium:load:fin/pay@1.x", "openid"})
	want := []layer.Scope{
		{Action: "read", Path: "ops", Subtree: true},
		{Action: "load", Path: "fin/pay", Version: "1.x"},
	}
	if got := set.ReadGrants(); !reflect.DeepEqual(got, want) {
		t.Errorf("ReadGrants = %+v, want %+v", got, want)
	}
	if got := layer.ParseScopes([]string{"podium:write:ops/*"}).ReadGrants(); got != nil {
		t.Errorf("write-only ReadGrants = %+v, want none", got)
	}
}

// Spec: §6.3.1 — an inactive scope set (no "podium:*" scopes) narrows
// nothing; the caller keeps full layer visibility.
func TestScopeSet_InactiveAllowsAll(t *testing.T) {
	t.Parallel()
	set := layer.ParseScopes([]string{"openid", "profile", "email"})
	if set.Active() {
		t.Fatalf("Active() = true for non-podium scopes")
	}
	if !set.AllowsRead("finance/ap/pay-invoice") {
		t.Errorf("AllowsRead denied under inactive set")
	}
	if !set.AllowsLoad("finance/ap/pay-invoice", "2.0.0") {
		t.Errorf("AllowsLoad denied under inactive set")
	}
}

// Spec: §6.3.1 — "podium:read:finance/*" covers the finance subtree and
// nothing outside it; the smaller surface wins.
func TestScopeSet_ReadWildcard(t *testing.T) {
	t.Parallel()
	set := layer.ParseScopes([]string{"podium:read:finance/*"})
	if !set.Active() {
		t.Fatalf("Active() = false")
	}
	for _, id := range []string{"finance", "finance/ap", "finance/ap/pay-invoice"} {
		if !set.AllowsRead(id) {
			t.Errorf("AllowsRead(%q) = false, want true", id)
		}
	}
	for _, id := range []string{"hr", "hr/policies", "financex/foo"} {
		if set.AllowsRead(id) {
			t.Errorf("AllowsRead(%q) = true, want false", id)
		}
	}
	// A read scope does not authorize a load.
	if set.AllowsLoad("finance/ap/pay-invoice", "1.0.0") {
		t.Errorf("read scope authorized a load")
	}
}

// Spec: §6.3.1 — a load grant implies read visibility for the same
// resource (you can see what you may load).
func TestScopeSet_LoadImpliesRead(t *testing.T) {
	t.Parallel()
	set := layer.ParseScopes([]string{"podium:load:finance/ap/pay-invoice@1.x"})
	if !set.AllowsRead("finance/ap/pay-invoice") {
		t.Errorf("load grant did not imply read visibility")
	}
	// Outside the granted resource, read is denied.
	if set.AllowsRead("finance/gl/close") {
		t.Errorf("AllowsRead leaked outside the load grant")
	}
}

// Spec: §6.3.1 — "podium:load:.../pay-invoice@1.x" permits loading only
// versions matching the pin; the smaller surface wins.
func TestScopeSet_LoadVersionPin(t *testing.T) {
	t.Parallel()
	set := layer.ParseScopes([]string{"podium:load:finance/ap/pay-invoice@1.x"})
	cases := []struct {
		version string
		want    bool
	}{
		{"1.0.0", true},
		{"1.4.2", true},
		{"2.0.0", false},
		{"0.9.0", false},
	}
	for _, tc := range cases {
		if got := set.AllowsLoad("finance/ap/pay-invoice", tc.version); got != tc.want {
			t.Errorf("AllowsLoad(pay-invoice, %s) = %v, want %v", tc.version, got, tc.want)
		}
	}
	// A different artifact is denied even at a matching version.
	if set.AllowsLoad("finance/ap/other", "1.0.0") {
		t.Errorf("load leaked to a different artifact")
	}
}

// Spec: §6.3.1 — exact (non-subtree) load grant matches one artifact only.
func TestScopeSet_ExactPath(t *testing.T) {
	t.Parallel()
	set := layer.ParseScopes([]string{"podium:load:finance/ap/pay-invoice"})
	if !set.AllowsLoad("finance/ap/pay-invoice", "3.1.4") {
		t.Errorf("exact grant denied its own artifact (any version)")
	}
	if set.AllowsLoad("finance/ap/pay-invoice-v2", "1.0.0") {
		t.Errorf("exact grant matched a prefix sibling")
	}
	if set.AllowsRead("finance/ap") {
		t.Errorf("exact grant matched an ancestor")
	}
}

// Spec: §6.3.1 — ScopeMatchesVersion handles "x"/"*" wildcards positionally.
func TestScopeMatchesVersion(t *testing.T) {
	t.Parallel()
	cases := []struct {
		pin, version string
		want         bool
	}{
		{"1.x", "1.4.2", true},
		{"1.2.x", "1.2.9", true},
		{"1.2.x", "1.3.0", false},
		{"1", "1.4.2", true},
		{"1.2.3", "1.2.3", true},
		{"1.2.3", "1.2.4", false},
		{"*", "9.9.9", true},
		{"1.2.3.4", "1.2.3", false}, // pin longer than version
	}
	for _, tc := range cases {
		if got := layer.ScopeMatchesVersion(tc.pin, tc.version); got != tc.want {
			t.Errorf("ScopeMatchesVersion(%q,%q) = %v, want %v", tc.pin, tc.version, got, tc.want)
		}
	}
}

// Spec: §6.3.1 — multiple scopes union: each grant contributes its surface.
func TestScopeSet_MultipleGrantsUnion(t *testing.T) {
	t.Parallel()
	set := layer.ParseScopes([]string{
		"podium:load:finance/*",
		"podium:read:hr/*",
	})
	if !set.AllowsLoad("finance/ap/x", "1.0.0") {
		t.Errorf("finance load denied")
	}
	if set.AllowsLoad("hr/policies", "1.0.0") {
		t.Errorf("hr load allowed under a read-only grant")
	}
	if !set.AllowsRead("hr/policies") {
		t.Errorf("hr read denied")
	}
	if !set.AllowsRead("finance/ap/x") {
		t.Errorf("finance read denied (load implies read)")
	}
}

// Spec: §6.3.1 — a scope in the "podium:" namespace that does not parse, such
// as one with an unknown action, an action in another letter case, no
// resource, or a namespace prefix in another letter case, activates narrowing
// and grants nothing. A token whose only Podium scopes are malformed reaches
// no artifact, and a malformed scope beside a valid one leaves the valid
// grant as the whole surface.
func TestScopeSet_UnparseablePodiumScopeNarrows(t *testing.T) {
	t.Parallel()
	for _, raw := range [][]string{
		{"podium:Load:fin/*"},
		{"podium:delete:fin/*"},
		{"podium:read"},
		{"podium:load", "fin/*"},
		{"podium:"},
		{"Podium:read:fin/*"},
		{"PODIUM:load:fin/*", "openid"},
	} {
		set := layer.ParseScopes(raw)
		if !set.Active() {
			t.Errorf("%q: Active() = false, want narrowing", raw)
		}
		if set.AllowsRead("fin/pay") || set.AllowsRead("hr/doc") {
			t.Errorf("%q: AllowsRead admitted an artifact", raw)
		}
		if set.AllowsLoad("fin/pay", "1.0.0") {
			t.Errorf("%q: AllowsLoad admitted an artifact", raw)
		}
		if got := set.ReadGrants(); got != nil {
			t.Errorf("%q: ReadGrants = %+v, want none", raw, got)
		}
	}
	mixed := layer.ParseScopes([]string{"podium:load:fin/*", "podium:Load:hr/*"})
	if !mixed.AllowsLoad("fin/pay", "1.0.0") {
		t.Errorf("the valid grant beside a malformed one was dropped")
	}
	if mixed.AllowsRead("hr/doc") {
		t.Errorf("the malformed grant admitted its resource")
	}
}

// Spec: §6.3.1 — a grant's resource is a non-empty path, a non-empty path
// followed by "/*", or "*" alone, and a present version pin is non-empty. An
// empty resource, an empty prefix before "/*", and an empty pin are
// malformed: each narrows and grants nothing, so an empty pin does not widen
// to every version and "/*" does not name the whole catalog. The well-formed
// spellings beside them keep their grants.
func TestScopeSet_ResourceGrammar(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		"podium:load:fin/*@",
		"podium:load:fin/pay@",
		"podium:read:/*",
		"podium:load:/*@1.x",
		"podium:load:",
		"podium:read:@1.x",
		"podium:load:*@",
	} {
		set := layer.ParseScopes([]string{raw})
		if !set.Active() {
			t.Errorf("%q: Active() = false, want narrowing", raw)
		}
		if set.AllowsRead("fin/pay") || set.AllowsRead("hr/doc") || set.AllowsRead("") {
			t.Errorf("%q: AllowsRead admitted an artifact", raw)
		}
		if set.AllowsLoad("fin/pay", "9.9.9") {
			t.Errorf("%q: AllowsLoad admitted an artifact", raw)
		}
		if got := set.ReadGrants(); got != nil {
			t.Errorf("%q: ReadGrants = %+v, want none", raw, got)
		}
	}
	cases := []struct {
		raw        string
		id, ver    string
		read, load bool
	}{
		{"podium:read:*", "hr/doc", "1.0.0", true, false},
		{"podium:load:*@1.x", "hr/doc", "1.2.0", true, true},
		{"podium:load:*@1.x", "hr/doc", "2.0.0", true, false},
		{"podium:load:fin/*@1.x", "fin/pay", "1.4.2", true, true},
		{"podium:load:fin/*@1.x", "fin/pay", "9.9.9", true, false},
		{"podium:load:fin/pay@2", "fin/pay", "2.0.1", true, true},
		{"podium:read:fin/pay", "fin/pay", "1.0.0", true, false},
	}
	for _, tc := range cases {
		set := layer.ParseScopes([]string{tc.raw})
		if got := set.AllowsRead(tc.id); got != tc.read {
			t.Errorf("%q: AllowsRead(%s) = %v, want %v", tc.raw, tc.id, got, tc.read)
		}
		if got := set.AllowsLoad(tc.id, tc.ver); got != tc.load {
			t.Errorf("%q: AllowsLoad(%s, %s) = %v, want %v", tc.raw, tc.id, tc.ver, got, tc.load)
		}
	}
}

// Spec: §6.3.1 — a scope whose version part is a layer qualifier, in any
// letter case, or holds a second "@" is malformed: it narrows and grants
// nothing, in the named layer or any other, exactly as any other malformed
// scope does. A valid grant beside it stays the whole surface, and the "1"
// and "*" pins keep their meaning.
func TestScopeSet_LayerQualifiedScopeNarrows(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		"podium:read:fin/*@layer:team-fin",
		"podium:read:fin/*@Layer:team-fin",
		"podium:load:fin/*@LAYER:team-fin",
		"podium:read:fin/*@1.x@2",
	} {
		set := layer.ParseScopes([]string{raw})
		if !set.Active() {
			t.Errorf("%q: Active() = false, want narrowing", raw)
		}
		if set.AllowsRead("fin/pay") || set.AllowsRead("hr/doc") {
			t.Errorf("%q: AllowsRead admitted an artifact", raw)
		}
		if set.AllowsLoad("fin/pay", "1.0.0") {
			t.Errorf("%q: AllowsLoad admitted an artifact", raw)
		}
		if got := set.ReadGrants(); got != nil {
			t.Errorf("%q: ReadGrants = %+v, want none", raw, got)
		}
	}
	mixed := layer.ParseScopes([]string{"podium:read:hr/*", "podium:read:fin/*@layer:team-fin"})
	if !mixed.AllowsRead("hr/doc") {
		t.Errorf("the valid grant beside a layer-qualified one was dropped")
	}
	if mixed.AllowsRead("fin/pay") {
		t.Errorf("the layer-qualified grant admitted its resource")
	}
	for _, raw := range []string{"podium:load:fin/*@1", "podium:load:fin/*@*"} {
		set := layer.ParseScopes([]string{raw})
		if !set.AllowsRead("fin/pay") || !set.AllowsLoad("fin/pay", "1.4.2") {
			t.Errorf("%q: the pin no longer grants fin/pay at 1.4.2", raw)
		}
	}
}
