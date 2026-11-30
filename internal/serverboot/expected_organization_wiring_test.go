package serverboot

// Coverage for the request-time verifiers run installs under each provider:
// the provider's verifier, passed through gateIdentityVerifier as run passes
// it, applies the §6.3.3 expected-organization check. These tests stand in for
// a boot under oidc-jwt where an e2e test skips (darwin cannot trust the test
// IdP's certificate); the e2e tests cover the boot itself on Linux, and
// TestIdentityVerifierInstalledThroughOneGate pins that run installs every
// provider through the gate.

import (
	"net/http"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/lennylabs/podium/pkg/identity"
	"github.com/lennylabs/podium/pkg/layer"
)

// Spec: §4.6, §6.3.3 — the oidc-jwt verifier run installs resolves a token
// whose org_id is absent or differs from PODIUM_EXPECTED_ORGANIZATION as
// anonymous, and admits a token of the expected organization.
func TestOIDCLayerVerifier_ExpectedOrganization(t *testing.T) {
	t.Parallel()
	idp := newJWKSIdP(t)
	cfg := &Config{oauthIssuer: idp.issuer(), oauthAudiences: gwAudiences, expectedOrganization: "acme"}
	ts := orgServer(t, gated(cfg, oidcLayerVerifier(cfg, oidcVerifierFromConfig(cfg))))
	tok := func(org string) map[string]string {
		c := gwClaims(idp.issuer(), "mallory", []string{"engineering"})
		if org != "" {
			c["org_id"] = org
		}
		return bearer(idp.sign(t, c))
	}
	assertLoads(t, "oidc-jwt org_id globex", ts.URL, tok("globex"), publicOnly)
	assertLoads(t, "oidc-jwt no org_id", ts.URL, tok(""), publicOnly)
	assertLoads(t, "oidc-jwt org_id acme", ts.URL, tok("acme"), memberView)
}

// Spec: §4.6, §6.3.2, §6.3.3 — the injected-session-token verifier run
// installs applies the same comparison to the runtime token's org_id.
func TestInjectedLayerVerifier_ExpectedOrganization(t *testing.T) {
	t.Parallel()
	priv, keys := registeredRuntimeKey(t)
	const aud = "https://podium.acme.com"
	cfg := &Config{oauthAudiences: []string{aud}, expectedOrganization: "acme"}
	ts := orgServer(t, gated(cfg, injectedLayerVerifier(cfg, keys)))
	tok := func(org string) map[string]string {
		c := jwt.MapClaims{
			"iss": "rt", "aud": aud, "sub": "mallory", "act": "rt",
			"groups": []string{"engineering"},
			"exp":    time.Now().Add(5 * time.Minute).Unix(),
		}
		if org != "" {
			c["org_id"] = org
		}
		return bearer(signRuntimeJWT(t, priv, c))
	}
	assertLoads(t, "runtime org globex", ts.URL, tok("globex"), publicOnly)
	assertLoads(t, "runtime no org", ts.URL, tok(""), publicOnly)
	assertLoads(t, "runtime org acme", ts.URL, tok("acme"), memberView)
}

// Spec: §4.6, §6.3.3 — the trusted-headers verifier run installs applies the
// comparison to X-Podium-User-Org.
func TestTrustedHeadersLayerVerifier_ExpectedOrganization(t *testing.T) {
	t.Parallel()
	cfg := &Config{expectedOrganization: "acme"}
	ts := orgServer(t, gated(cfg, trustedHeadersLayerVerifier(cfg)))
	hdr := func(org string) map[string]string {
		h := map[string]string{identity.HeaderUserSub: "mallory", identity.HeaderUserGroups: "engineering"}
		if org != "" {
			h[identity.HeaderUserOrg] = org
		}
		return h
	}
	assertLoads(t, "header org globex", ts.URL, hdr("globex"), publicOnly)
	assertLoads(t, "header org acme", ts.URL, hdr("acme"), memberView)
}

// Spec: §6.3.3 — with no expected organization the installed verifiers admit a
// caller of any organization, as a single-tenant registry did before the
// setting existed.
func TestLayerVerifiers_UnsetExpectedOrganizationAdmitsAnyOrganization(t *testing.T) {
	t.Parallel()
	ts := orgServer(t, gated(&Config{}, trustedHeadersLayerVerifier(&Config{})))
	assertLoads(t, "header org globex, unset", ts.URL, map[string]string{
		identity.HeaderUserSub: "mallory", identity.HeaderUserGroups: "engineering", identity.HeaderUserOrg: "globex",
	}, memberView)
}

// gated returns the verifier run installs for verify: the result of
// gateIdentityVerifier.
func gated(cfg *Config, verify func(*http.Request) (layer.Identity, error)) func(*http.Request) (layer.Identity, error) {
	v, _ := gateIdentityVerifier(cfg, verify)
	return v
}
