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
	"net/http/httptest"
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

// gated returns the caller resolver gateIdentityVerifier builds for verify,
// which is what the layer endpoint reads and what wraps the verifier the
// meta-tool server installs.
func gated(cfg *Config, verify func(*http.Request) (layer.Identity, error)) func(*http.Request) (layer.Identity, error) {
	return gateIdentityVerifier(cfg, verify).caller
}

// Spec: §6.3.3, §7.3.1 — a registry with no request-time verifier gets no
// install option from the gate and the anonymous-public resolvers.
func TestGateIdentityVerifier_NoVerifier(t *testing.T) {
	t.Parallel()
	gate := gateIdentityVerifier(&Config{expectedOrganization: "acme"}, nil)
	if gate.install != nil {
		t.Error("install option for a nil verifier, want none")
	}
	r := httptest.NewRequest(http.MethodGet, "/v1/layers", nil)
	if id, err := gate.caller(r); err != nil || !id.IsPublic {
		t.Errorf("caller = %+v, %v; want the anonymous-public caller", id, err)
	}
	if id := gate.identity(r); !id.IsPublic {
		t.Errorf("identity = %+v, want the anonymous-public caller", id)
	}
}

// Spec: §6.3.3, §4.7.2 — the admin gate's resolver from the gate resolves a
// foreign-organization caller as anonymous, as the layer endpoint's does.
func TestGateIdentityVerifier_AdminResolverIsGated(t *testing.T) {
	t.Parallel()
	gate := gateIdentityVerifier(&Config{expectedOrganization: "acme"}, trustedHeadersLayerVerifier(&Config{}))
	r := httptest.NewRequest(http.MethodGet, "/v1/layers", nil)
	r.Header.Set(identity.HeaderUserSub, "mallory")
	r.Header.Set(identity.HeaderUserOrg, "globex")
	if id := gate.identity(r); id.IsAuthenticated || id.Sub != "" {
		t.Errorf("admin resolver for org globex = %+v, want anonymous", id)
	}
	r.Header.Set(identity.HeaderUserOrg, "acme")
	if id := gate.identity(r); !id.IsAuthenticated || id.Sub != "mallory" {
		t.Errorf("admin resolver for org acme = %+v, want mallory", id)
	}
}
