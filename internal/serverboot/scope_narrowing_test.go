package serverboot

import (
	"net/http"
	"testing"

	"github.com/lennylabs/podium/pkg/identity"
)

// Spec: §6.3.1 — a token carrying a "podium:" scope that does not parse is
// narrowed and the scope grants nothing, so the caller loads none of the
// artifacts its layer visibility reaches. A token without Podium scopes keeps
// its visible surface, and a valid grant beside a malformed one stays the
// whole surface.
func TestScopeNarrowing_UnparseablePodiumScopeGrantsNothing(t *testing.T) {
	t.Parallel()
	idp := newJWKSIdP(t)
	verifier := identity.NewOIDCVerifier(idp.issuer(), gwAudiences, 0)
	ts := gatewayServer(t, oidcJWTVerifier(verifier, "", nil, false))
	token := func(scope any) map[string]string {
		c := gwClaims(idp.issuer(), "dave", []string{"engineering"})
		if scope != nil {
			c["scope"] = scope
		}
		return bearer(idp.sign(t, c))
	}
	if code, _ := loadArtifact(t, ts.URL, "eng/secret", token(nil)); code != http.StatusOK {
		t.Fatalf("no Podium scope: load eng/secret = %d, want 200", code)
	}
	for _, scope := range []any{
		"podium:Load:pub/*",
		"podium:load pub/*",
		"podium:read",
		"Podium:load:pub/*",
		[]any{"podium:load pub/*"},
	} {
		h := token(scope)
		for _, id := range []string{"eng/secret", "pub/welcome"} {
			if code, body := loadArtifact(t, ts.URL, id, h); code != http.StatusNotFound {
				t.Errorf("scope %q: load %s = %d, want 404: %s", scope, id, code, body)
			}
		}
	}
	mixed := token("podium:load:pub/* podium:Load:eng/*")
	if code, _ := loadArtifact(t, ts.URL, "pub/welcome", mixed); code != http.StatusOK {
		t.Errorf("valid grant beside a malformed one: load pub/welcome = %d, want 200", code)
	}
	if code, _ := loadArtifact(t, ts.URL, "eng/secret", mixed); code != http.StatusNotFound {
		t.Errorf("malformed grant: load eng/secret = %d, want 404", code)
	}
}

// Spec: §6.3.1 — the scope and scp claims are split on white space in the
// string form and in each element of the array form, so a podium: scope that
// shares an element with another scope, or follows leading white space, still
// narrows the caller to its grant. A grant whose resource or version pin does
// not parse grants nothing and still narrows.
func TestScopeNarrowing_ClaimFormsAndResourceGrammar(t *testing.T) {
	t.Parallel()
	idp := newJWKSIdP(t)
	verifier := identity.NewOIDCVerifier(idp.issuer(), gwAudiences, 0)
	ts := gatewayServer(t, oidcJWTVerifier(verifier, "", nil, false))
	token := func(claim string, value any) map[string]string {
		c := gwClaims(idp.issuer(), "dave", []string{"engineering"})
		c[claim] = value
		return bearer(idp.sign(t, c))
	}
	cases := []struct {
		name      string
		claim     string
		value     any
		pubStatus int
	}{
		{"string with another scope", "scope", "openid podium:load:pub/*", http.StatusOK},
		{"array element with another scope", "scp", []any{"openid podium:load:pub/*"}, http.StatusOK},
		{"array element with leading space", "scp", []any{" podium:load:pub/*"}, http.StatusOK},
		{"array element with a malformed scope", "scope", []any{"\tpodium:Load:pub/*"}, http.StatusNotFound},
		{"empty version pin", "scope", "podium:load:pub/*@", http.StatusNotFound},
		{"empty subtree prefix", "scp", []any{"podium:load:/*"}, http.StatusNotFound},
	}
	for _, tc := range cases {
		h := token(tc.claim, tc.value)
		if code, body := loadArtifact(t, ts.URL, "eng/secret", h); code != http.StatusNotFound {
			t.Errorf("%s (%s=%q): load eng/secret = %d, want 404: %s", tc.name, tc.claim, tc.value, code, body)
		}
		if code, body := loadArtifact(t, ts.URL, "pub/welcome", h); code != tc.pubStatus {
			t.Errorf("%s (%s=%q): load pub/welcome = %d, want %d: %s", tc.name, tc.claim, tc.value, code, tc.pubStatus, body)
		}
	}
}
