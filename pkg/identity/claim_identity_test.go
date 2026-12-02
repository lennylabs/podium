package identity

import (
	"slices"
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

// Spec: §6.3.1 — claimIdentity reads the subject and the group claim from the
// keys claimNames names, defaulting to "sub" and "groups". The subject read is
// exact and has no fallback, and the group claim is accepted in the array form
// and in the single-string form.
func TestClaimIdentity_ClaimNames(t *testing.T) {
	t.Parallel()

	const adfsGroups = "http://schemas.microsoft.com/ws/2008/06/identity/claims/groups"

	cases := []struct {
		name       string
		claims     jwt.MapClaims
		names      claimNames
		wantSub    string
		wantGroups []string
		wantErr    string
	}{
		{
			name:       "default names",
			claims:     jwt.MapClaims{"sub": "alice", "groups": []any{"finance", "engineering"}},
			wantSub:    "alice",
			wantGroups: []string{"finance", "engineering"},
		},
		{
			name:    "default subject missing",
			claims:  jwt.MapClaims{"groups": []any{"finance"}},
			wantErr: "sub claim missing",
		},
		{
			name:    "configured subject claim",
			claims:  jwt.MapClaims{"idsub": "alice-pairwise"},
			names:   claimNames{Subject: "idsub"},
			wantSub: "alice-pairwise",
		},
		{
			// Decision 6: the configured claim is read alone, so a token that
			// carries sub and not the configured claim is rejected.
			name:    "configured subject claim absent does not fall back to sub",
			claims:  jwt.MapClaims{"sub": "alice"},
			names:   claimNames{Subject: "idsub"},
			wantErr: "idsub claim missing",
		},
		{
			name:    "configured subject claim of a non-string type",
			claims:  jwt.MapClaims{"idsub": 42},
			names:   claimNames{Subject: "idsub"},
			wantErr: "idsub claim missing",
		},
		{
			name:       "configured group claim in the array form",
			claims:     jwt.MapClaims{"sub": "alice", adfsGroups: []any{"acme-finance", "acme-eng"}},
			names:      claimNames{Groups: adfsGroups},
			wantSub:    "alice",
			wantGroups: []string{"acme-finance", "acme-eng"},
		},
		{
			// A caller in exactly one group receives the claim as a plain
			// string. The whole value is one group name and is not split.
			name:       "configured group claim in the single-string form",
			claims:     jwt.MapClaims{"sub": "alice", adfsGroups: "acme-finance,acme-eng"},
			names:      claimNames{Groups: adfsGroups},
			wantSub:    "alice",
			wantGroups: []string{"acme-finance,acme-eng"},
		},
		{
			name:       "default group claim in the single-string form",
			claims:     jwt.MapClaims{"sub": "alice", "groups": "finance"},
			wantSub:    "alice",
			wantGroups: []string{"finance"},
		},
		{
			name:    "configured group claim is read alone",
			claims:  jwt.MapClaims{"sub": "alice", "groups": []any{"finance"}},
			names:   claimNames{Groups: adfsGroups},
			wantSub: "alice",
		},
		{
			name:       "group claim elements of other types are skipped",
			claims:     jwt.MapClaims{"sub": "alice", "groups": []any{"finance", 7, "", "engineering"}},
			wantSub:    "alice",
			wantGroups: []string{"finance", "engineering"},
		},
		{
			name:    "empty single-string group claim yields no group",
			claims:  jwt.MapClaims{"sub": "alice", "groups": ""},
			wantSub: "alice",
		},
		{
			name:    "group claim of an unsupported type yields no group",
			claims:  jwt.MapClaims{"sub": "alice", "groups": 7},
			wantSub: "alice",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			id, err := claimIdentity(tc.claims, tc.names)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("error = %v, want %q", err, tc.wantErr)
				}
				if id.IsAuthenticated || id.Sub != "" {
					t.Errorf("Identity on error = %+v, want the zero value", id)
				}
				return
			}
			if err != nil {
				t.Fatalf("claimIdentity: %v", err)
			}
			if id.Sub != tc.wantSub {
				t.Errorf("Sub = %q, want %q", id.Sub, tc.wantSub)
			}
			if !id.IsAuthenticated {
				t.Error("IsAuthenticated = false, want true")
			}
			if !slices.Equal(id.Groups, tc.wantGroups) {
				t.Errorf("Groups = %v, want %v", id.Groups, tc.wantGroups)
			}
		})
	}
}

// Spec: §6.3.1 — the email, org_id, and scope derivation is shared by both JWT
// verifiers and is unaffected by the subject and group claim names.
func TestClaimIdentity_DerivesEmailOrgAndScopes(t *testing.T) {
	t.Parallel()
	id, err := claimIdentity(jwt.MapClaims{
		"idsub":          "alice-pairwise",
		"email":          "alice@acme.com",
		"email_verified": true,
		"org_id":         "acme",
		"scope":          "podium:read:finance/*",
		"scp":            []any{"podium:load:finance/ap/pay-invoice@1.x"},
	}, claimNames{Subject: "idsub", Groups: "roles"})
	if err != nil {
		t.Fatalf("claimIdentity: %v", err)
	}
	if id.Email != "alice@acme.com" || id.OrgID != "acme" {
		t.Errorf("Identity = %+v", id)
	}
	want := []string{"podium:read:finance/*", "podium:load:finance/ap/pay-invoice@1.x"}
	if !slices.Equal(id.Scopes, want) {
		t.Errorf("Scopes = %v, want %v", id.Scopes, want)
	}
}

// Spec: §6.3.1 — the scope and scp claims are split on white space in both
// encodings: a string claim, and each element of an array claim, so a
// podium: scope that shares an element with another scope or carries leading
// white space reaches the narrowing as its own value. A non-string element is
// skipped.
func TestClaimIdentity_SplitsArrayScopeElements(t *testing.T) {
	t.Parallel()
	id, err := claimIdentity(jwt.MapClaims{
		"sub":   "alice",
		"scope": " openid  podium:read:finance/* ",
		"scp":   []any{"openid podium:load:pub/*", " podium:read:hr/*", "\tpodium:Load:x/*", 7, ""},
	}, claimNames{})
	if err != nil {
		t.Fatalf("claimIdentity: %v", err)
	}
	want := []string{"openid", "podium:read:finance/*", "openid", "podium:load:pub/*", "podium:read:hr/*", "podium:Load:x/*"}
	if !slices.Equal(id.Scopes, want) {
		t.Errorf("Scopes = %q, want %q", id.Scopes, want)
	}
}

// Spec: §6.3.3 — a group claim value that holds a control character is
// dropped, in the array form and in the single-string form, so no caller
// holds a group name that a visibility entry cannot name.
func TestClaimIdentity_DropsControlCharacterGroups(t *testing.T) {
	t.Parallel()
	id, err := claimIdentity(jwt.MapClaims{"sub": "bob", "groups": []any{"eng", "\x00podium-placeholder", "a\nb", "ops"}}, claimNames{})
	if err != nil || !slices.Equal(id.Groups, []string{"eng", "ops"}) {
		t.Errorf("array form: groups %q, err %v; want [eng ops]", id.Groups, err)
	}
	id, err = claimIdentity(jwt.MapClaims{"sub": "bob", "groups": "\x00podium-placeholder"}, claimNames{})
	if err != nil || len(id.Groups) != 0 {
		t.Errorf("string form: groups %q, err %v; want none", id.Groups, err)
	}
}

// Spec: §6.3.1, §6.3.3, §7.7 — GroupsFromClaim is the group reading that
// claimIdentity applies, so a client that shows a decoded token through it,
// such as `podium login`, prints the groups the registry records.
func TestGroupsFromClaim_MatchesClaimIdentity(t *testing.T) {
	t.Parallel()
	values := []any{
		nil,
		"engineering",
		"eng,finance",
		"",
		"bad\x1bname",
		[]any{"engineering", 7.0, nil, "", "bad\x07name", "finance"},
		[]any{},
		7.0,
		map[string]any{"a": "b"},
	}
	for _, v := range values {
		id, err := claimIdentity(jwt.MapClaims{"sub": "alice", "groups": v}, claimNames{})
		if err != nil {
			t.Fatalf("claimIdentity(%#v): %v", v, err)
		}
		if got := GroupsFromClaim(v); !slices.Equal(got, id.Groups) {
			t.Errorf("GroupsFromClaim(%#v) = %q, claimIdentity groups = %q", v, got, id.Groups)
		}
	}
	if got := GroupsFromClaim([]any{"engineering", 7.0, "finance"}); !slices.Equal(got, []string{"engineering", "finance"}) {
		t.Errorf("GroupsFromClaim mixed array = %q, want [engineering finance]", got)
	}
}
