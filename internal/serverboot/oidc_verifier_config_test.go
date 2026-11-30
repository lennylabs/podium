package serverboot

import (
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Spec: §4.6, §13.12 — the oidc-jwt verifier run() builds carries the
// PODIUM_ACCEPT_UNVERIFIED_EMAIL opt-out: with it set, a token whose email is
// not marked verified still records the email; without it, the email is
// dropped. The test drives oidcVerifierFromConfig, the constructor run()
// calls, so it fails if the opt-out is no longer passed to the verifier.
func TestOIDCVerifierFromConfig_AcceptUnverifiedEmail(t *testing.T) {
	t.Parallel()
	idp := newJWKSIdP(t)
	raw := idp.sign(t, jwt.MapClaims{
		"iss": idp.issuer(), "aud": gwAudience, "sub": "auth0|alice",
		"email": "alice@acme.com",
		"exp":   time.Now().Add(10 * time.Minute).Unix(),
	})
	for _, tc := range []struct {
		accept bool
		want   string
	}{{true, "alice@acme.com"}, {false, ""}} {
		cfg := &Config{oauthIssuer: idp.issuer(), oauthAudiences: gwAudiences, acceptUnverifiedEmail: tc.accept}
		id, err := oidcVerifierFromConfig(cfg).Verify(raw)
		if err != nil {
			t.Fatalf("accept=%v: Verify: %v", tc.accept, err)
		}
		if id.Email != tc.want {
			t.Errorf("accept=%v: Email = %q, want %q", tc.accept, id.Email, tc.want)
		}
	}
}

// Spec: §6.3.3 — oidcVerifierFromConfig reads the configured subject and
// group claim names.
func TestOIDCVerifierFromConfig_ClaimNames(t *testing.T) {
	t.Parallel()
	idp := newJWKSIdP(t)
	raw := idp.sign(t, jwt.MapClaims{
		"iss": idp.issuer(), "aud": gwAudience, "idsub": "alice-pairwise",
		"roles": []any{"finance"},
		"exp":   time.Now().Add(10 * time.Minute).Unix(),
	})
	cfg := &Config{oauthIssuer: idp.issuer(), oauthAudiences: gwAudiences, oauthSubjectClaim: "idsub", oauthGroupsClaim: "roles"}
	id, err := oidcVerifierFromConfig(cfg).Verify(raw)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if id.Sub != "alice-pairwise" || len(id.Groups) != 1 || id.Groups[0] != "finance" {
		t.Errorf("identity = %+v, want sub alice-pairwise and group finance", id)
	}
}
