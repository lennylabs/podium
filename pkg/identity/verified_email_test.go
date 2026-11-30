package identity

import (
	"crypto/rand"
	"crypto/rsa"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Spec: §4.6 — claimIdentity records the email claim as the caller's verified
// email only when email_verified is the JSON boolean true or the string
// "true"; AcceptUnverifiedEmail records it whatever email_verified holds.
func TestClaimIdentity_VerifiedEmail(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		verified any
		accept   bool
		want     string
	}{
		{name: "absent", verified: nil, want: ""},
		{name: "false", verified: false, want: ""},
		{name: "string false", verified: "false", want: ""},
		{name: "string TRUE", verified: "TRUE", want: ""},
		{name: "number", verified: float64(1), want: ""},
		{name: "true", verified: true, want: "alice@acme.com"},
		{name: "string true", verified: "true", want: "alice@acme.com"},
		{name: "absent accepted", verified: nil, accept: true, want: "alice@acme.com"},
		{name: "false accepted", verified: false, accept: true, want: "alice@acme.com"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			claims := jwt.MapClaims{"sub": "auth0|mallory", "email": "alice@acme.com"}
			if tc.verified != nil {
				claims["email_verified"] = tc.verified
			}
			var names claimNames
			AcceptUnverifiedEmail(tc.accept)(&names)
			id, err := claimIdentity(claims, names)
			if err != nil {
				t.Fatalf("claimIdentity: %v", err)
			}
			if id.Email != tc.want {
				t.Errorf("Email = %q, want %q", id.Email, tc.want)
			}
		})
	}
}

// Spec: §6.3.3 — the oidc-jwt verifier drops an unverified email by default
// and records it under WithClaimOptions(AcceptUnverifiedEmail(true)).
func TestOIDCVerifier_UnverifiedEmail(t *testing.T) {
	t.Parallel()
	idp := newTestIdP(t)
	claims := validClaims(idp.issuer(), testAudience)
	delete(claims, "email_verified")
	raw := idp.sign(t, "key-1", claims)

	strict := NewOIDCVerifier(idp.issuer(), testAudiences, time.Hour)
	if id, err := strict.Verify(raw); err != nil || id.Email != "" {
		t.Errorf("default verifier: id = %+v, err = %v; want no email", id, err)
	}
	lenient := NewOIDCVerifier(idp.issuer(), testAudiences, time.Hour, WithClaimOptions(AcceptUnverifiedEmail(true)))
	if id, err := lenient.Verify(raw); err != nil || id.Email != "alice@acme.com" {
		t.Errorf("accepting verifier: id = %+v, err = %v; want alice@acme.com", id, err)
	}
}

// Spec: §6.3.2 — the runtime verifier applies the same rule, and JWTVerifier
// takes the opt-out as a ClaimOption.
func TestJWTVerifier_UnverifiedEmail(t *testing.T) {
	t.Parallel()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	reg := NewRuntimeKeyRegistry()
	if err := reg.Register(RuntimeKey{Issuer: "rt", Algorithm: "RS256", Key: &priv.PublicKey}); err != nil {
		t.Fatal(err)
	}
	raw, err := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss": "rt", "aud": "https://podium.acme.com", "sub": "auth0|mallory",
		"act": "rt", "email": "alice@acme.com",
		"exp": time.Now().Add(5 * time.Minute).Unix(),
	}).SignedString(priv)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := reg.JWTVerifier([]string{"https://podium.acme.com"}, nil)(raw); err != nil || id.Email != "" {
		t.Errorf("default runtime verifier: id = %+v, err = %v; want no email", id, err)
	}
	if id, err := reg.JWTVerifier([]string{"https://podium.acme.com"}, nil, AcceptUnverifiedEmail(true))(raw); err != nil || id.Email != "alice@acme.com" {
		t.Errorf("accepting runtime verifier: id = %+v, err = %v; want alice@acme.com", id, err)
	}
}
