package serverboot

import (
	"errors"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/identity"
)

// TestOIDCVerifierFromConfig_StaleGrace pins that the oidc-jwt verifier run()
// builds through oidcVerifierFromConfig carries the configured stale-JWKS
// grace. With a one-second TTL and a grace of 0, a token verified after the TTL
// while the issuer is unreachable fails closed. Without the WithJWKSStaleGrace
// wiring the verifier falls back to the default grace and still verifies it.
//
// Spec: §6.3.3 — once the cached set's age reaches the TTL plus the grace,
// verification fails closed and the request is anonymous.
// Spec: §13.12 — PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS.
func TestOIDCVerifierFromConfig_StaleGrace(t *testing.T) {
	idp := newJWKSIdP(t)
	cfg := &Config{
		oauthIssuer:              idp.issuer(),
		oauthAudiences:           gwAudiences,
		oauthJWKSCacheTTLSeconds: 1,
		jwksStaleGrace:           resolveJWKSStaleGrace("0", ""),
	}
	v := oidcVerifierFromConfig(cfg)
	if err := v.Prime(); err != nil {
		t.Fatalf("Prime: %v", err)
	}
	raw := idp.sign(t, gwClaims(idp.issuer(), "alice@acme.com", nil))
	idp.srv.Close()
	time.Sleep(1100 * time.Millisecond)
	if _, err := v.Verify(raw); !errors.Is(err, identity.ErrKeySetUnavailable) {
		t.Fatalf("grace 0 from config: Verify err = %v, want ErrKeySetUnavailable", err)
	}
}
