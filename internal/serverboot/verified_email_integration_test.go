package serverboot

// Integration coverage for the §4.6 verified email: a real core.Registry behind
// the meta-tool server, with the production request-time verifiers, driven over
// HTTP. A token's email claim matches a `users:` entry and a SCIM member name
// only when the token marks it verified, unless the operator accepts unverified
// emails; under trusted-headers the gateway's email header is the verified
// email.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/lennylabs/podium/pkg/identity"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
)

// verifiedEmailServer stands up a registry with a layer granted to
// alice@acme.com by a `users:` entry and a layer granted to the finance group,
// whose SCIM directory lists alice@acme.com as its one member.
func verifiedEmailServer(t *testing.T, verify func(*http.Request) (layer.Identity, error)) *httptest.Server {
	t.Helper()
	st := store.NewMemory()
	const tenant = "verified-email"
	if err := st.CreateTenant(t.Context(), store.Tenant{ID: tenant, Name: tenant}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	layers := []layer.Layer{
		{ID: "alice", Precedence: 1, Visibility: layer.Visibility{Users: []string{"alice@acme.com"}}},
		{ID: "fin", Precedence: 2, Visibility: layer.Visibility{Groups: []string{"finance"}}},
	}
	for artifactID, layerID := range map[string]string{"alice/notes": "alice", "fin/ledger": "fin"} {
		if err := st.PutManifest(t.Context(), storetest.Seal(t, store.ManifestRecord{
			TenantID: tenant, ArtifactID: artifactID, Version: "1.0.0",
			ContentHash: "sha256:" + artifactID, Type: "agent",
			Description: artifactID, Layer: layerID,
			IngestedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		}, nil, nil)); err != nil {
			t.Fatalf("PutManifest(%s): %v", artifactID, err)
		}
	}
	directory := func(_ context.Context, _, group string) []string {
		if group == "finance" {
			return []string{"alice@acme.com"}
		}
		return nil
	}
	reg := core.New(st, tenant, layers).WithGroupResolver(directory)
	ts := httptest.NewServer(server.New(reg, server.WithIdentityVerifier(verify)).Handler())
	t.Cleanup(ts.Close)
	return ts
}

// emailClaims is a token for a subject other than alice that carries alice's
// email, with email_verified set to verified unless verified is nil.
func emailClaims(iss, aud string, verified any) jwt.MapClaims {
	c := jwt.MapClaims{
		"iss": iss, "aud": aud, "sub": "auth0|mallory-123",
		"email": "alice@acme.com",
		"exp":   time.Now().Add(10 * time.Minute).Unix(),
	}
	if verified != nil {
		c["email_verified"] = verified
	}
	return c
}

var (
	// grantedByEmail is the outcome for a caller whose only claim to both
	// layers is alice's email.
	grantedByEmail = map[string]int{"alice/notes": http.StatusOK, "fin/ledger": http.StatusOK}
	deniedByEmail  = map[string]int{"alice/notes": http.StatusNotFound, "fin/ledger": http.StatusNotFound}
)

// Spec: §4.6 — under oidc-jwt the email claim is the caller's verified email
// only when email_verified is the JSON boolean true or the string "true". A
// token for another subject whose email claim names alice and is not marked
// verified matches neither alice's `users:` entry nor alice's SCIM membership.
// Spec: §6.3.3 — the oidc-jwt verifier records the email claim on those terms.
func TestVerifiedEmail_OIDCJWT(t *testing.T) {
	t.Parallel()
	idp := newJWKSIdP(t)
	ts := verifiedEmailServer(t, oidcJWTVerifier(identity.NewOIDCVerifier(idp.issuer(), gwAudiences, 0), "", nil, false))

	cases := []struct {
		name     string
		verified any
		want     map[string]int
	}{
		{"email_verified absent", nil, deniedByEmail},
		{"email_verified false", false, deniedByEmail},
		{"email_verified string false", "false", deniedByEmail},
		{"email_verified string True", "True", deniedByEmail},
		{"email_verified number 1", 1, deniedByEmail},
		{"email_verified true", true, grantedByEmail},
		{"email_verified string true", "true", grantedByEmail},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tok := idp.sign(t, emailClaims(idp.issuer(), gwAudience, tc.verified))
			assertLoads(t, tc.name, ts.URL, bearer(tok), tc.want)
		})
	}
}

// Spec: §13.12 — PODIUM_ACCEPT_UNVERIFIED_EMAIL makes the oidc-jwt verifier
// record the email claim whatever email_verified holds.
func TestVerifiedEmail_OIDCJWTAcceptUnverified(t *testing.T) {
	t.Parallel()
	idp := newJWKSIdP(t)
	v := identity.NewOIDCVerifier(idp.issuer(), gwAudiences, 0,
		identity.WithClaimOptions(identity.AcceptUnverifiedEmail(true)))
	ts := verifiedEmailServer(t, oidcJWTVerifier(v, "", nil, false))
	assertLoads(t, "unverified email accepted", ts.URL, bearer(idp.sign(t, emailClaims(idp.issuer(), gwAudience, nil))), grantedByEmail)
}

// Spec: §6.3.2 — the injected-session-token verifier records the email claim on
// the §4.6 verified-email terms, and the opt-out applies to it as well.
func TestVerifiedEmail_InjectedSessionToken(t *testing.T) {
	t.Parallel()
	priv, keys := registeredRuntimeKey(t)
	const aud = "https://podium.acme.com"
	runtimeToken := func(verified any) map[string]string {
		c := emailClaims("rt", aud, verified)
		c["act"] = "rt"
		return bearer(signRuntimeJWT(t, priv, c))
	}

	strict := verifiedEmailServer(t, injectedTokenVerifier(keys, []string{aud}, nil))
	assertLoads(t, "unverified runtime email", strict.URL, runtimeToken(nil), deniedByEmail)
	assertLoads(t, "verified runtime email", strict.URL, runtimeToken(true), grantedByEmail)

	lenient := verifiedEmailServer(t, injectedTokenVerifier(keys, []string{aud}, nil, identity.AcceptUnverifiedEmail(true)))
	assertLoads(t, "unverified runtime email accepted", lenient.URL, runtimeToken(false), grantedByEmail)
}

// Spec: §6.3.3 — under trusted-headers the gateway is the authority for the
// email, so X-Podium-User-Email is the caller's verified email.
func TestVerifiedEmail_TrustedHeadersEmailIsVerified(t *testing.T) {
	t.Parallel()
	ts := verifiedEmailServer(t, trustedHeadersVerifier(""))
	headers := map[string]string{
		identity.HeaderUserSub:   "u-123",
		identity.HeaderUserEmail: "alice@acme.com",
	}
	assertLoads(t, "gateway email", ts.URL, headers, map[string]int{"alice/notes": http.StatusOK})
}
