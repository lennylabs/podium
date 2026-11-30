package e2e

// End-to-end coverage for the §6.3.3 / §13.12 expected organization of a
// single-tenant registry. The setting is read by the boot sequence inside the
// spawned binary, and the multi-tenant refusal runs in its validation, so a
// package test cannot reach either.

import (
	"strings"
	"testing"
)

// Spec: §4.6, §6.3.3 — a single-tenant trusted-headers registry started with
// PODIUM_EXPECTED_ORGANIZATION=acme resolves a caller whose X-Podium-User-Org
// is absent or names another organization as anonymous: the engineering layer
// is hidden from it although its groups header names engineering, and the
// public layer still serves. A caller of acme reads both.
func TestExpectedOrganization_TrustedHeadersSingleTenant(t *testing.T) {
	t.Parallel()
	srv, _ := gwTrustedHeadersRegistry(t, "PODIUM_EXPECTED_ORGANIZATION=acme")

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
