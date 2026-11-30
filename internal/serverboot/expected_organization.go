package serverboot

import (
	"errors"
	"net/http"

	"github.com/lennylabs/podium/pkg/layer"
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
