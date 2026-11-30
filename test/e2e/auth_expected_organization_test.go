package e2e

// End-to-end coverage for the §6.3.3 / §13.12 expected organization of a
// single-tenant registry. The setting is read by the boot sequence inside the
// spawned binary, and the multi-tenant refusal runs in its validation, so a
// package test cannot reach either.

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Spec: §4.6, §6.3.3, §7.3.1, §4.7.2 — a single-tenant trusted-headers
// registry started with PODIUM_EXPECTED_ORGANIZATION=acme resolves a caller
// whose X-Podium-User-Org is absent or names another organization as anonymous
// on every surface that reads the caller: the meta-tools, the layer list, the
// layer registration, and the admin gate. The caller's groups header names
// engineering and its subject holds the bootstrap admin grant, so only the
// organization check keeps it out. A caller of acme with the same headers
// reads the engineering layer, registers a user-defined layer, and passes the
// admin gate.
func TestExpectedOrganization_TrustedHeadersSingleTenant(t *testing.T) {
	t.Parallel()
	srv, _ := gwTrustedHeadersRegistry(t, "PODIUM_EXPECTED_ORGANIZATION=acme", "PODIUM_BOOTSTRAP_ADMINS=mallory@globex.com")

	caller := func(org string) map[string]string {
		h := map[string]string{"X-Podium-User-Sub": "mallory@globex.com", "X-Podium-User-Groups": "engineering"}
		if org != "" {
			h["X-Podium-User-Org"] = org
		}
		return h
	}
	for name, hdr := range map[string]map[string]string{"org globex": caller("globex"), "no org": caller("")} {
		if st, body := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id=secret", hdr); st != 404 {
			t.Errorf("%s load engineering secret = %d, want 404\nbody: %s\nlog:\n%s", name, st, body, srv.log())
		}
		if st, body := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id=welcome", hdr); st != 200 {
			t.Errorf("%s load public welcome = %d, want 200\nbody: %s", name, st, body)
		}
	}
	if st, body := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id=secret", caller("acme")); st != 200 {
		t.Errorf("org acme load engineering secret = %d, want 200\nbody: %s\nlog:\n%s", st, body, srv.log())
	}

	// The layer endpoint and the admin gate read the same gated caller.
	asHeader := func(m map[string]string) http.Header {
		h := http.Header{}
		for k, v := range m {
			h.Set(k, v)
		}
		return h
	}
	register := func(org, id string, userDefined bool) (int, []byte) {
		body := map[string]any{"id": id, "source_type": "git", "repo": "https://git.invalid/acme/" + id + ".git", "ref": "main"}
		if userDefined {
			body["user_defined"] = true
		}
		return apiDoAs(t, http.MethodPost, srv.BaseURL+"/v1/layers", asHeader(caller(org)), body)
	}
	anonymousList := gwLayerIDs(t, srv, nil)
	for _, org := range []string{"globex", ""} {
		if ids := gwLayerIDs(t, srv, caller(org)); !slices.Equal(ids, anonymousList) {
			t.Errorf("org %q: layer list = %v, want the anonymous caller's list %v", org, ids, anonymousList)
		}
		if st, body := register(org, "eo-personal-"+org, true); st == http.StatusCreated {
			t.Errorf("org %q registered a user-defined layer: %d %s, want a refusal", org, st, body)
		}
		if st, body := register(org, "eo-admin-"+org, false); st == http.StatusCreated {
			t.Errorf("org %q passed the admin gate for an admin-defined layer: %d %s, want a refusal", org, st, body)
		}
	}
	if ids := gwLayerIDs(t, srv, caller("acme")); !gwListsLayer(ids, "eng-layer") {
		t.Errorf("org acme: layer list = %v, want eng-layer", ids)
	}
	if st, body := register("acme", "eo-personal-acme", true); st != http.StatusCreated {
		t.Errorf("org acme registers a user-defined layer: %d %s, want 201", st, body)
	}
	if st, body := register("acme", "eo-admin-acme", false); st != http.StatusCreated {
		t.Errorf("org acme, a bootstrap admin, registers an admin-defined layer: %d %s, want 201", st, body)
	}
	if !strings.Contains(srv.log(), `admits only callers of organization "acme"`) {
		t.Errorf("boot log does not name the expected organization:\n%s", srv.log())
	}
}

// Spec: §13.12 — a multi-tenant registry with PODIUM_EXPECTED_ORGANIZATION
// set refuses startup with config.invalid naming the setting.
func TestExpectedOrganization_MultiTenantRefused(t *testing.T) {
	out := gwExpectStartupFailure(t, "config.invalid",
		"PODIUM_MULTI_TENANT=true",
		"PODIUM_IDENTITY_PROVIDER=trusted-headers",
		"PODIUM_TRUSTED_PROXY_SECRET=s3cr3t",
		"PODIUM_EXPECTED_ORGANIZATION=acme",
	)
	if !strings.Contains(out, "PODIUM_EXPECTED_ORGANIZATION") {
		t.Errorf("refusal does not name the setting:\n%s", out)
	}
}

// Spec: §4.6, §6.3.3 — a single-tenant oidc-jwt registry started with
// PODIUM_EXPECTED_ORGANIZATION=acme resolves a token whose org_id is absent or
// names another organization as anonymous, so the engineering layer is hidden
// although the token's groups claim names engineering. An acme token reads it.
// The case runs where the spawned binary can trust the test IdP (Linux).
func TestExpectedOrganization_OIDCJWTSingleTenant(t *testing.T) {
	requireCustomTrustStore(t)
	idp := startOIDCTestIdP(t, "")
	srv := gwOIDCServer(t, idp, []string{oidcAudience}, "PODIUM_EXPECTED_ORGANIZATION=acme")
	tok := func(org string) map[string]string {
		c := jwt.MapClaims{
			"iss":    idp.srv.URL,
			"aud":    oidcAudience,
			"sub":    "mallory@globex.com",
			"groups": []string{"engineering"},
			"exp":    time.Now().Add(time.Hour).Unix(),
		}
		if org != "" {
			c["org_id"] = org
		}
		return bearer(idp.token(t, c))
	}
	for name, hdr := range map[string]map[string]string{"org_id globex": tok("globex"), "no org_id": tok("")} {
		if st, body := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id=secret", hdr); st != 404 {
			t.Errorf("%s load engineering secret = %d, want 404\nbody: %s\nlog:\n%s", name, st, body, srv.log())
		}
		if st, body := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id=welcome", hdr); st != 200 {
			t.Errorf("%s load public welcome = %d, want 200\nbody: %s", name, st, body)
		}
	}
	if st, body := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id=secret", tok("acme")); st != 200 {
		t.Errorf("org_id acme load engineering secret = %d, want 200\nbody: %s\nlog:\n%s", st, body, srv.log())
	}
}

// Spec: §4.6, §6.3.2, §6.3.3 — the same rule through the spawned registry
// under injected-session-token, where the runtime token's org_id is compared.
// It runs on every platform.
func TestExpectedOrganization_InjectedSessionTokenSingleTenant(t *testing.T) {
	t.Parallel()
	srv := startAuthServer(t, authServerSpec{
		ExtraEnv: []string{"PODIUM_EXPECTED_ORGANIZATION=acme"},
		Layers: []authLayer{
			{
				ID:         "public",
				Files:      map[string]string{"shared/welcome/ARTIFACT.md": authAgent("public welcome")},
				Visibility: authVisibility{Public: true},
			},
			{
				ID:         "eng",
				Files:      map[string]string{"eng/secret/ARTIFACT.md": authAgent("engineering secret")},
				Visibility: authVisibility{Groups: []string{"engineering"}},
			},
		},
	})
	caller := func(org string) string {
		return srv.token(authIdentity{Sub: "mallory@globex.com", Org: org, Groups: []string{"engineering"}})
	}
	for name, tok := range map[string]string{"org globex": caller("globex"), "no org": caller("")} {
		if st := srv.loadStatus("eng/secret", tok); st != 404 {
			t.Errorf("%s load eng/secret = %d, want 404\nlog:\n%s", name, st, srv.log())
		}
		if st := srv.loadStatus("shared/welcome", tok); st != 200 {
			t.Errorf("%s load shared/welcome = %d, want 200", name, st)
		}
	}
	if st := srv.loadStatus("eng/secret", caller("acme")); st != 200 {
		t.Errorf("org acme load eng/secret = %d, want 200\nlog:\n%s", st, srv.log())
	}
}
