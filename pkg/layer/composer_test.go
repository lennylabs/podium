package layer

import (
	"testing"

	"github.com/lennylabs/podium/pkg/manifest"
)

// Spec: §4.6 Visibility — public layer is visible to everyone, including
// unauthenticated callers.
// Matrix: §4.6 (public)
func TestVisible_PublicLayerEveryone(t *testing.T) {
	t.Parallel()
	layer := Layer{ID: "x", Visibility: Visibility{Public: true}}
	if !Visible(layer, Identity{}) {
		t.Errorf("unauthenticated should see public layer")
	}
	if !Visible(layer, Identity{Sub: "joan", IsAuthenticated: true}) {
		t.Errorf("authenticated should see public layer")
	}
}

// Spec: §4.6 — organization: true requires an authenticated org member.
// Matrix: §4.6 (organization)
func TestVisible_OrgRequiresAuth(t *testing.T) {
	t.Parallel()
	layer := Layer{ID: "x", Visibility: Visibility{Organization: true}}
	if Visible(layer, Identity{}) {
		t.Errorf("unauthenticated should not see org layer")
	}
	if !Visible(layer, Identity{Sub: "joan", IsAuthenticated: true}) {
		t.Errorf("authenticated should see org layer")
	}
}

// Spec: §4.6 — groups: matches OIDC group claims.
// Matrix: §4.6 (groups)
func TestVisible_GroupsMatch(t *testing.T) {
	t.Parallel()
	layer := Layer{ID: "x", Visibility: Visibility{Groups: []string{"finance"}}}
	if !Visible(layer, Identity{Sub: "joan", IsAuthenticated: true, Groups: []string{"finance", "ops"}}) {
		t.Errorf("group match should grant visibility")
	}
	if Visible(layer, Identity{Sub: "joan", IsAuthenticated: true, Groups: []string{"sales"}}) {
		t.Errorf("non-matching group should not grant visibility")
	}
}

// Spec: §4.6 — multiple visibility fields combine as a union.
// Matrix: §4.6 (groups_users)
func TestVisible_FieldUnion(t *testing.T) {
	t.Parallel()
	layer := Layer{ID: "x", Visibility: Visibility{
		Groups: []string{"finance"},
		Users:  []string{"explicit-user"},
	}}
	if !Visible(layer, Identity{Sub: "explicit-user", IsAuthenticated: true}) {
		t.Errorf("user match should grant visibility")
	}
	if !Visible(layer, Identity{Sub: "other", IsAuthenticated: true, Groups: []string{"finance"}}) {
		t.Errorf("group match should grant visibility")
	}
}

// Spec: §4.6 — a `users:` entry of an admin-defined layer matches the caller's
// OIDC subject or email, so the section's email-style config example
// (users: [alice@acme.com]) admits a caller whose subject is opaque.
func TestVisible_UsersMatchSubjectOrEmail(t *testing.T) {
	t.Parallel()
	layer := Layer{ID: "x", Visibility: Visibility{Users: []string{"alice@acme.com"}}}
	// Email-style identifier carried in Email (Sub is opaque).
	if !Visible(layer, Identity{Sub: "auth0|abc123", Email: "alice@acme.com", IsAuthenticated: true}) {
		t.Errorf("a users: entry should match the caller's Email")
	}
	// Same identifier carried as the subject.
	if !Visible(layer, Identity{Sub: "alice@acme.com", IsAuthenticated: true}) {
		t.Errorf("a users: entry should match the caller's Sub")
	}
	// A caller matching neither attribute is not granted.
	if Visible(layer, Identity{Sub: "auth0|other", Email: "bob@acme.com", IsAuthenticated: true}) {
		t.Errorf("a caller matching neither Sub nor Email must not be granted")
	}
}

// Spec: §4.6 — a user-defined layer's implicit `users: [<registrant>]` entry
// is the registrant's verified subject and matches a caller's subject alone. A
// caller whose email equals the registrant's subject, which an identity
// provider can let an account choose, does not see the layer.
func TestVisible_UserDefinedLayerMatchesSubjectOnly(t *testing.T) {
	t.Parallel()
	personal := Layer{ID: "bob-personal", UserDefined: true, Visibility: Visibility{Users: []string{"bob"}}}
	if !Visible(personal, Identity{Sub: "bob", Email: "bob@acme.com", IsAuthenticated: true}) {
		t.Errorf("the registrant's subject must see its own user-defined layer")
	}
	if Visible(personal, Identity{Sub: "u-999", Email: "bob", IsAuthenticated: true}) {
		t.Errorf("a caller whose email equals the registrant's subject must not see the layer")
	}
	if Visible(Layer{ID: "p", UserDefined: true, Visibility: Visibility{Users: []string{""}}}, Identity{Email: "x", IsAuthenticated: true}) {
		t.Errorf("an empty users entry must admit no caller with an empty subject")
	}
	// The same entry on an admin-defined layer keeps the subject-or-email match.
	admin := Layer{ID: "a", Visibility: Visibility{Users: []string{"bob"}}}
	if !Visible(admin, Identity{Sub: "u-999", Email: "bob", IsAuthenticated: true}) {
		t.Errorf("an admin-defined layer's users entry must match the caller's email")
	}
}

// Spec: §13.10 — public-mode bypasses the visibility evaluator.
func TestVisible_PublicModeBypass(t *testing.T) {
	t.Parallel()
	layer := Layer{ID: "x", Visibility: Visibility{Users: []string{"someone-else"}}}
	if !Visible(layer, Identity{IsPublic: true}) {
		t.Errorf("public-mode should bypass visibility")
	}
}

// Spec: §4.6 — a record setting no visibility field matches no caller the
// registry resolves to a subject, and the bypass arms admit it without
// reading the record. A registry configured with no request-time identity
// verifier resolves every caller as anonymous-public, so the evaluator
// short-circuits on that one field for every layer, a record setting no
// visibility field included.
func TestVisible_NoFieldLayerVisibleToNoResolvedCaller(t *testing.T) {
	t.Parallel()
	// A stored record setting no visibility field, which registration
	// reaches whenever the deployment default resolves to no field and which
	// the §7.3.1 update endpoint reaches by withdrawing every member.
	l := Layer{ID: "withdrawn", Visibility: Visibility{}}

	if Visible(l, Identity{Sub: "alice", IsAuthenticated: true,
		Email: "alice@acme.com", Groups: []string{"acme-eng"}}) {
		t.Error("a record setting no visibility field must reach no authenticated caller")
	}
	if Visible(l, Identity{}) {
		t.Error("a record setting no visibility field must reach no unauthenticated caller")
	}
	// IsPublic is the evaluator's one record-independent arm, which public
	// mode and a registry wiring no identity verifier both set.
	if !Visible(l, Identity{IsPublic: true}) {
		t.Error("the public bypass must admit a record setting no visibility field")
	}
}

// Spec: §4.6 Visibility — every subset of {public, organization,
// groups, users} composes as a union: a caller sees the layer if any
// component matches, and never if none match, which the empty subset
// reaches for every caller the registry resolves to a subject.
// Matrix: §4.6 (none)
// Matrix: §4.6 (users)
// Matrix: §4.6 (public_organization)
// Matrix: §4.6 (public_groups)
// Matrix: §4.6 (public_users)
// Matrix: §4.6 (organization_groups)
// Matrix: §4.6 (organization_users)
// Matrix: §4.6 (public_organization_groups)
// Matrix: §4.6 (public_organization_users)
// Matrix: §4.6 (public_groups_users)
// Matrix: §4.6 (organization_groups_users)
// Matrix: §4.6 (public_organization_groups_users)
func TestVisible_AllUnions(t *testing.T) {
	t.Parallel()

	// Identities: matchPublic is the only one that should see a
	// public-only layer; matchOrg sees org-true layers; matchGroup
	// sees layers listing "finance" in groups; matchUser sees layers
	// listing "explicit-user" in users; nobody matches none.
	matchOrg := Identity{Sub: "org-member", IsAuthenticated: true}
	matchGroup := Identity{Sub: "g-only", IsAuthenticated: true, Groups: []string{"finance"}}
	matchUser := Identity{Sub: "explicit-user", IsAuthenticated: true}
	noMatch := Identity{Sub: "outsider", IsAuthenticated: true}
	unauth := Identity{}

	type subset struct {
		name string
		vis  Visibility
	}
	subsets := []subset{
		{"none", Visibility{}},
		{"users", Visibility{Users: []string{"explicit-user"}}},
		{"public_organization", Visibility{Public: true, Organization: true}},
		{"public_groups", Visibility{Public: true, Groups: []string{"finance"}}},
		{"public_users", Visibility{Public: true, Users: []string{"explicit-user"}}},
		{"organization_groups", Visibility{Organization: true, Groups: []string{"finance"}}},
		{"organization_users", Visibility{Organization: true, Users: []string{"explicit-user"}}},
		{"public_organization_groups", Visibility{Public: true, Organization: true, Groups: []string{"finance"}}},
		{"public_organization_users", Visibility{Public: true, Organization: true, Users: []string{"explicit-user"}}},
		{"public_groups_users", Visibility{Public: true, Groups: []string{"finance"}, Users: []string{"explicit-user"}}},
		{"organization_groups_users", Visibility{Organization: true, Groups: []string{"finance"}, Users: []string{"explicit-user"}}},
		{"public_organization_groups_users", Visibility{Public: true, Organization: true, Groups: []string{"finance"}, Users: []string{"explicit-user"}}},
	}

	for _, s := range subsets {
		layer := Layer{ID: s.name, Visibility: s.vis}

		// users-component matches matchUser when present.
		hasUsers := len(s.vis.Users) > 0
		if hasUsers && !Visible(layer, matchUser) {
			t.Errorf("%s: users component should match explicit-user", s.name)
		}

		// groups-component matches matchGroup when present.
		hasGroups := len(s.vis.Groups) > 0
		if hasGroups && !Visible(layer, matchGroup) {
			t.Errorf("%s: groups component should match finance", s.name)
		}

		// organization matches authenticated callers.
		if s.vis.Organization && !Visible(layer, matchOrg) {
			t.Errorf("%s: organization should match authenticated", s.name)
		}

		// public matches everyone.
		if s.vis.Public {
			if !Visible(layer, unauth) {
				t.Errorf("%s: public should grant unauthenticated", s.name)
			}
			if !Visible(layer, noMatch) {
				t.Errorf("%s: public should grant non-matching authenticated", s.name)
			}
		}

		// Unions where neither org nor public is set must reject
		// non-matching authenticated users. On the empty subset this is
		// the whole rule: it matches no condition, so it reaches no caller
		// the registry resolves to a subject.
		if !s.vis.Public && !s.vis.Organization {
			if Visible(layer, noMatch) {
				t.Errorf("%s: outsider should not be visible", s.name)
			}
		}
		// Only public grants an unauthenticated caller.
		if !s.vis.Public && Visible(layer, unauth) {
			t.Errorf("%s: unauthenticated should not be visible", s.name)
		}
	}
}

// Spec: §4.6 — EffectiveLayers returns the subset visible to identity
// in precedence order.
func TestEffectiveLayers_FiltersAndOrders(t *testing.T) {
	t.Parallel()
	layers := []Layer{
		{ID: "high", Visibility: Visibility{Public: true}, Precedence: 30},
		{ID: "mid", Visibility: Visibility{Users: []string{"other"}}, Precedence: 20},
		{ID: "low", Visibility: Visibility{Public: true}, Precedence: 10},
	}
	got := EffectiveLayers(layers, Identity{Sub: "joan", IsAuthenticated: true})
	if len(got) != 2 {
		t.Fatalf("got %d, want 2", len(got))
	}
	if got[0].ID != "low" || got[1].ID != "high" {
		t.Errorf("got %+v, want [low, high] in order", got)
	}
}

// Spec: §4.6 — Compose keeps the highest-precedence candidate per canonical ID, following the §4.6 composition order.
func TestCompose_HighestPrecedenceWins(t *testing.T) {
	t.Parallel()
	layers := []Layer{
		{ID: "low", Precedence: 10},
		{ID: "high", Precedence: 30},
	}
	candidates := map[string][]Candidate{
		"x": {
			{LayerID: "low", Artifact: &manifest.Artifact{Description: "low"}},
			{LayerID: "high", Artifact: &manifest.Artifact{Description: "high"}},
		},
	}
	out := Compose(layers, candidates)
	if len(out) != 1 || out[0].LayerID != "high" {
		t.Errorf("got %+v, want winner=high", out)
	}
}

// Spec: §4.7.6 — SplitArtifactRef parses id@version pinning syntax.
func TestSplitArtifactRef(t *testing.T) {
	t.Parallel()
	id, ver := SplitArtifactRef("finance/ap/pay-invoice@1.2.0")
	if id != "finance/ap/pay-invoice" || ver != "1.2.0" {
		t.Errorf("got %q@%q", id, ver)
	}
	id, ver = SplitArtifactRef("finance/ap/pay-invoice")
	if id != "finance/ap/pay-invoice" || ver != "" {
		t.Errorf("got %q@%q", id, ver)
	}
}
