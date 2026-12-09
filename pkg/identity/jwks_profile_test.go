package identity

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
)

// okpJWK is the JWK of an Ed25519 public key.
func okpJWK(kid string, k []byte) map[string]any {
	return map[string]any{"kty": "OKP", "kid": kid, "crv": "Ed25519", "x": b64u(k)}
}

// profileVerifier primes a verifier of the key set under the profile and
// returns it with the log lines it wrote.
func profileVerifier(t *testing.T, s cryptoprofile.Settings, jwks ...map[string]any) (*OIDCVerifier, *keySetIdP, func() []string, error) {
	t.Helper()
	idp := newKeySetIdP(t, jwks...)
	var mu sync.Mutex
	var lines []string
	v := NewOIDCVerifier(idp.srv.URL, testAudiences, time.Hour, WithCryptoProfile(s))
	v.logf = func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, fmt.Sprintf(format, args...))
	}
	err := v.Prime()
	return v, idp, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), lines...)
	}, err
}

// Spec: §6.3.3 (Identity key minimum), §13.12 (Exception levels) — under
// cnsa2 the registry skips every JWKS key but an AKP key for ML-DSA-87;
// identity:cnsa1 also admits a P-384 key for ES384 and a 3072-bit RSA key for
// RS384 and RS512, never for RS256; a bare entry admits every key. A token
// under a skipped key fails with auth.untrusted_token, and a P-256 or
// Ed25519 key draws one warning per key ID under every profile.
func TestOIDCVerifier_CryptoProfile(t *testing.T) {
	t.Parallel()
	k := sharedTestKeys(t)
	set := []map[string]any{
		akpJWK("pq", k.mldsa87),
		ecJWK(t, "ec384", "P-384", k.p384),
		ecJWK(t, "ec256", "P-256", k.p256),
		rsaJWK("rsa3072", k.rsa3072),
		rsaJWK("rsa2048", k.rsa2048),
		okpJWK("ed", k.ed),
	}
	strict, _ := cryptoprofile.Parse("cnsa2", true, "")
	cnsa1, _ := cryptoprofile.Parse("cnsa2", true, "identity:cnsa1")
	bare, _ := cryptoprofile.Parse("cnsa2", true, "identity")

	type token struct {
		name   string
		method jwt.SigningMethod
		kid    string
		key    any
	}
	tokens := []token{
		{"ML-DSA-87", SigningMethodMLDSA87, "pq", k.mldsa87},
		{"ES384", jwt.SigningMethodES384, "ec384", k.p384},
		{"ES256", jwt.SigningMethodES256, "ec256", k.p256},
		{"RS384 3072", jwt.SigningMethodRS384, "rsa3072", k.rsa3072},
		{"RS256 3072", jwt.SigningMethodRS256, "rsa3072", k.rsa3072},
		{"RS512 2048", jwt.SigningMethodRS512, "rsa2048", k.rsa2048},
	}
	for _, tc := range []struct {
		name   string
		s      cryptoprofile.Settings
		accept map[string]bool
	}{
		{"cnsa2", strict, map[string]bool{"ML-DSA-87": true}},
		{"identity:cnsa1", cnsa1, map[string]bool{"ML-DSA-87": true, "ES384": true, "RS384 3072": true}},
		{"identity", bare, map[string]bool{"ML-DSA-87": true, "ES384": true, "ES256": true, "RS384 3072": true, "RS256 3072": true, "RS512 2048": true}},
	} {
		v, idp, lines, err := profileVerifier(t, tc.s, set...)
		if err != nil {
			t.Fatalf("%s: Prime: %v", tc.name, err)
		}
		claims := validClaims(idp.srv.URL, testAudience)
		for _, tok := range tokens {
			_, err := v.Verify(signToken(t, tok.method, tok.kid, tok.key, claims))
			if tc.accept[tok.name] {
				if err != nil {
					t.Errorf("%s: %s token: %v", tc.name, tok.name, err)
				}
				continue
			}
			if !errors.Is(err, ErrUntrustedToken) {
				t.Errorf("%s: %s token = %v, want auth.untrusted_token", tc.name, tok.name, err)
			}
		}
		if err := v.refresh(); err != nil {
			t.Fatalf("%s: refresh: %v", tc.name, err)
		}
		var warnings int
		for _, l := range lines() {
			if strings.HasPrefix(l, "warning: oidc-jwt: JWKS key") {
				warnings++
			}
		}
		if warnings != 2 {
			t.Errorf("%s: %d warnings in %q, want one each for ec256 and ed", tc.name, warnings, lines())
		}
	}
}

// Spec: §6.3.3 (Identity key minimum) — a key set the cnsa2 profile leaves
// with no usable key counts as a failed fetch, and the failure names the
// profile.
func TestOIDCVerifier_CryptoProfileEmptiesTheSet(t *testing.T) {
	t.Parallel()
	k := sharedTestKeys(t)
	strict, _ := cryptoprofile.Parse("cnsa2", true, "")
	_, _, lines, err := profileVerifier(t, strict, ecJWK(t, "ec384", "P-384", k.p384))
	if err == nil || !strings.Contains(err.Error(), "the cnsa2 profile refuses 1 of its keys") {
		t.Fatalf("Prime = %v, want the failure to name the profile", err)
	}
	if got := lines(); len(got) != 1 || !strings.Contains(got[0], "the cnsa2 profile refuses the EC key on P-384") {
		t.Fatalf("lines = %q", got)
	}
	if got := describeJWKSKey("x"); got != "string key" {
		t.Errorf("describeJWKSKey = %q", got)
	}
}
