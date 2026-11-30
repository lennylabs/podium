package serverboot

import (
	"errors"
	"net/http"

	"github.com/lennylabs/podium/pkg/identity"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/server"
)

// requireOrganization wraps a request-time verifier for a single-tenant
// registry whose PODIUM_EXPECTED_ORGANIZATION is set (§4.6, §6.3.3). A caller
// the verifier authenticates whose organization value is absent or differs
// from expected is resolved as the anonymous caller, with no error, so it sees
// public visibility only and holds no admin grant or layer ownership. The
// whole identity is dropped rather than only the organization arm, because
// §4.6 orders visibilities on the rule that groups and users admit only
// callers organization admits. A verification error passes through unchanged,
// and an empty expected returns verify itself.
//
// Spec: §6.3.3
func requireOrganization(verify func(*http.Request) (layer.Identity, error), expected string) func(*http.Request) (layer.Identity, error) {
	if expected == "" {
		return verify
	}
	return func(r *http.Request) (layer.Identity, error) {
		id, err := verify(r)
		if err != nil || !id.IsAuthenticated {
			return id, err
		}
		if id.OrgID != expected {
			return layer.Identity{}, nil
		}
		return id, nil
	}
}

// identityGate is every reading of the caller identity run wires: the server
// option that installs the gated verifier on the meta-tool server, nil when no
// provider built a verifier; the resolver the §7.3.1 layer endpoint reads; and
// the never-failing resolver the §4.7.2 admin gate and the §7.3.4 posture read
// use. All three derive from one gated verifier, so run holds no ungated value
// it could pass to any of them.
type identityGate struct {
	install  server.Option
	caller   func(*http.Request) (layer.Identity, error)
	identity func(*http.Request) layer.Identity
}

// gateIdentityVerifier wraps the request-time verifier a provider built with
// the §6.3.3 expected-organization check and returns every reading of it that
// run wires. run calls it once, after the provider switch, so every provider,
// including one added later, is wrapped on the meta-tool server, the layer
// endpoint, and the admin gate alike. A nil verify, which a registry with no
// request-time verifier passes, yields no install option and the
// anonymous-public resolvers. A guard test in this package fails when
// WithIdentityVerifier, requireOrganization, or a layer resolver is built
// anywhere else.
//
// Spec: §6.3.3
func gateIdentityVerifier(cfg *Config, verify func(*http.Request) (layer.Identity, error)) identityGate {
	var gate identityGate
	if verify != nil {
		verify = requireOrganization(verify, cfg.expectedOrganization)
		gate.install = server.WithIdentityVerifier(verify)
	}
	gate.caller = layerCallerResolver(verify)
	gate.identity = layerIdentityResolver(verify)
	return gate
}

// injectedLayerVerifier, oidcLayerVerifier, and trustedHeadersLayerVerifier
// build the request-time verifier of each provider from the configuration, as
// run does before it passes the result to gateIdentityVerifier. They are
// functions of their own so a test drives the verifier run installs without
// booting a registry, which under oidc-jwt needs an https issuer the test
// process cannot reach on every platform.
//
// Spec: §6.3.2, §6.3.3
func injectedLayerVerifier(cfg *Config, keys identity.RuntimeKeyVerifierStore) func(*http.Request) (layer.Identity, error) {
	return injectedTokenVerifier(keys, cfg.oauthAudiences, cfg.idpGroupMapping,
		identity.AcceptUnverifiedEmail(cfg.acceptUnverifiedEmail))
}

// oidcLayerVerifier is the oidc-jwt form; see injectedLayerVerifier.
func oidcLayerVerifier(cfg *Config, verifier *identity.OIDCVerifier) func(*http.Request) (layer.Identity, error) {
	return oidcJWTVerifier(verifier, cfg.oauthTokenHeader, cfg.idpGroupMapping, cfg.webUIAuth)
}

// trustedHeadersLayerVerifier is the trusted-headers form; see
// injectedLayerVerifier.
func trustedHeadersLayerVerifier(cfg *Config) func(*http.Request) (layer.Identity, error) {
	return trustedHeadersVerifier(cfg.trustedProxySecret)
}

// errExpectedOrganizationMultiTenant refuses PODIUM_EXPECTED_ORGANIZATION on a
// multi-tenant registry, which selects each request's tenant from the
// organization value (§6.3.1), so a single expected value has no meaning there.
var errExpectedOrganizationMultiTenant = errors.New("config.invalid: PODIUM_EXPECTED_ORGANIZATION (identity_provider.expected_organization) applies to a single-tenant registry; a multi-tenant registry selects each request's tenant from the caller's organization, so unset it or unset PODIUM_MULTI_TENANT")

// expectedOrganizationGuard refuses the §13.12 expected-organization setting on
// a multi-tenant registry. Spec: §13.12
func expectedOrganizationGuard(multiTenant bool, expected string) error {
	if multiTenant && expected != "" {
		return errExpectedOrganizationMultiTenant
	}
	return nil
}
