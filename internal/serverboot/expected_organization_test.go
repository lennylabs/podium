package serverboot

// Coverage for the §6.3.3 / §13.12 expected organization of a single-tenant
// registry: the request-time wrapper, the configuration it reads, the
// multi-tenant refusal, and the §4.6 organization, groups, and users fields
// evaluated behind each production verifier over HTTP.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

// fixedVerifier returns a verifier that resolves every request to id and err.
func fixedVerifier(id layer.Identity, err error) func(*http.Request) (layer.Identity, error) {
	return func(*http.Request) (layer.Identity, error) { return id, err }
}

// Spec: §6.3.3 — with an expected organization set, a caller whose
// organization value is absent or differs resolves as the anonymous caller
// with no error; a matching caller, an anonymous caller, and a verification
// error pass through unchanged; an unset value leaves the verifier as it is.
func TestRequireOrganization(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/v1/search_artifacts", nil)
	member := layer.Identity{Sub: "alice", OrgID: "acme", Groups: []string{"finance"}, IsAuthenticated: true}
	errBad := errors.New("untrusted")

	cases := []struct {
		name     string
		inner    layer.Identity
		innerErr error
		expected string
		want     layer.Identity
		wantErr  error
	}{
		{name: "matching organization", inner: member, expected: "acme", want: member},
		{name: "other organization", inner: layer.Identity{Sub: "mallory", OrgID: "globex", IsAuthenticated: true}, expected: "acme"},
		{name: "no organization", inner: layer.Identity{Sub: "mallory", IsAuthenticated: true}, expected: "acme"},
		{name: "case differs", inner: layer.Identity{Sub: "mallory", OrgID: "ACME", IsAuthenticated: true}, expected: "acme"},
		{name: "anonymous passes", inner: layer.Identity{}, expected: "acme"},
		{name: "error passes", innerErr: errBad, expected: "acme", wantErr: errBad},
		{name: "unset keeps other organization", inner: layer.Identity{Sub: "mallory", OrgID: "globex", IsAuthenticated: true},
			want: layer.Identity{Sub: "mallory", OrgID: "globex", IsAuthenticated: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := requireOrganization(fixedVerifier(tc.inner, tc.innerErr), tc.expected)(req)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if got.Sub != tc.want.Sub || got.OrgID != tc.want.OrgID || got.IsAuthenticated != tc.want.IsAuthenticated || len(got.Groups) != len(tc.want.Groups) {
				t.Errorf("identity = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// Spec: §13.12 — a multi-tenant registry with the expected organization set
// refuses startup with config.invalid, naming the setting; a single-tenant
// registry and an unset value pass.
func TestExpectedOrganizationGuard(t *testing.T) {
	t.Parallel()
	err := expectedOrganizationGuard(true, "acme")
	if err == nil || !strings.HasPrefix(err.Error(), "config.invalid:") || !strings.Contains(err.Error(), "PODIUM_EXPECTED_ORGANIZATION") {
		t.Errorf("multi-tenant with the setting: err = %v, want config.invalid naming PODIUM_EXPECTED_ORGANIZATION", err)
	}
	for _, tc := range []struct {
		multi    bool
		expected string
	}{{false, "acme"}, {true, ""}, {false, ""}} {
		if err := expectedOrganizationGuard(tc.multi, tc.expected); err != nil {
			t.Errorf("guard(%v, %q) = %v, want nil", tc.multi, tc.expected, err)
		}
	}
}

// Spec: §13.12 — PODIUM_EXPECTED_ORGANIZATION and
// identity_provider.expected_organization set the value, surrounding
// whitespace is removed, and the environment wins.
func TestLoadConfig_ExpectedOrganization(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		env  string
		want string
	}{
		{"unset", "", "", ""},
		{"env", "", "  acme ", "acme"},
		{"file", "acme", "", "acme"},
		{"env wins", "globex", "acme", "acme"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "registry.yaml")
			body := "registry:\n  bind: 127.0.0.1:0\n"
			if tc.yaml != "" {
				body += "  identity_provider:\n    expected_organization: " + tc.yaml + "\n"
			}
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatalf("write: %v", err)
			}
			t.Setenv("PODIUM_CONFIG_FILE", path)
			t.Setenv("PODIUM_EXPECTED_ORGANIZATION", tc.env)
			if got := LoadConfig().expectedOrganization; got != tc.want {
				t.Errorf("expectedOrganization = %q, want %q", got, tc.want)
			}
		})
	}
}

// Spec: §13.12 — validate refuses the setting on a multi-tenant registry.
func TestValidate_ExpectedOrganizationMultiTenantRefused(t *testing.T) {
	noConfigFile(t)
	t.Setenv("PODIUM_MULTI_TENANT", "true")
	t.Setenv("PODIUM_IDENTITY_PROVIDER", "trusted-headers")
	t.Setenv("PODIUM_TRUSTED_PROXY_SECRET", "s3cr3t")
	t.Setenv("PODIUM_EXPECTED_ORGANIZATION", "acme")
	err := LoadConfig().validate()
	if err == nil || !strings.Contains(err.Error(), "config.invalid: PODIUM_EXPECTED_ORGANIZATION") {
		t.Errorf("validate = %v, want the config.invalid expected-organization refusal", err)
	}
}

// Spec: §13.12 — `podium config show --server` reports the value under its
// config-file key.
func TestSettings_ExpectedOrganization(t *testing.T) {
	t.Setenv("PODIUM_EXPECTED_ORGANIZATION", "acme")
	row := setting(t, &Config{expectedOrganization: "acme"}, "identity_provider.expected_organization")
	if row.Value != "acme" || row.Source != "PODIUM_EXPECTED_ORGANIZATION" {
		t.Errorf("row = (%q, %q), want (acme, PODIUM_EXPECTED_ORGANIZATION)", row.Value, row.Source)
	}
}

// orgServer stands up a single-tenant registry with a public layer, an
// organization layer, an engineering-group layer, and a layer granted to the
// subject mallory, behind verify.
func orgServer(t *testing.T, verify func(*http.Request) (layer.Identity, error)) *httptest.Server {
	t.Helper()
	st := store.NewMemory()
	const tenant = "org-tenant"
	if err := st.CreateTenant(t.Context(), store.Tenant{ID: tenant, Name: tenant}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	layers := []layer.Layer{
		{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}},
		{ID: "org", Precedence: 2, Visibility: layer.Visibility{Organization: true}},
		{ID: "eng", Precedence: 3, Visibility: layer.Visibility{Groups: []string{"engineering"}}},
		{ID: "mal", Precedence: 4, Visibility: layer.Visibility{Users: []string{"mallory"}}},
	}
	for artifactID, layerID := range map[string]string{"pub/doc": "pub", "org/doc": "org", "eng/doc": "eng", "mal/doc": "mal"} {
		if err := st.PutManifest(t.Context(), storetest.Seal(t, store.ManifestRecord{
			TenantID: tenant, ArtifactID: artifactID, Version: "1.0.0",
			ContentHash: "sha256:" + artifactID, Type: "agent",
			Description: artifactID, Layer: layerID,
			IngestedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		}, nil, nil)); err != nil {
			t.Fatalf("PutManifest(%s): %v", artifactID, err)
		}
	}
	ts := httptest.NewServer(server.New(core.New(st, tenant, layers), server.WithIdentityVerifier(verify)).Handler())
	t.Cleanup(ts.Close)
	return ts
}

var (
	// publicOnly is the view of a caller resolved as anonymous.
	publicOnly = map[string]int{"pub/doc": http.StatusOK, "org/doc": http.StatusNotFound, "eng/doc": http.StatusNotFound, "mal/doc": http.StatusNotFound}
	// memberView is the view of mallory in the engineering group, admitted.
	memberView = map[string]int{"pub/doc": http.StatusOK, "org/doc": http.StatusOK, "eng/doc": http.StatusOK, "mal/doc": http.StatusOK}
)

// Spec: §4.6, §6.3.3 — under oidc-jwt on a single-tenant registry, an unset
// expected organization admits a caller of any organization through
// organization: true (the reviewer's repro, which is the documented
// behavior), and a set one resolves a caller whose org_id is absent or
// differs as anonymous, so it reaches no organization, groups, or users layer.
func TestExpectedOrganization_OIDCJWT(t *testing.T) {
	t.Parallel()
	idp := newJWKSIdP(t)
	tok := func(org string) map[string]string {
		c := gwClaims(idp.issuer(), "mallory", []string{"engineering"})
		if org != "" {
			c["org_id"] = org
		}
		return bearer(idp.sign(t, c))
	}
	verifier := identity.NewOIDCVerifier(idp.issuer(), gwAudiences, 0)

	open := orgServer(t, requireOrganization(oidcJWTVerifier(verifier, "", nil, false), ""))
	assertLoads(t, "unset, org_id globex", open.URL, tok("globex"), memberView)
	assertLoads(t, "unset, no org_id", open.URL, tok(""), memberView)

	restricted := orgServer(t, requireOrganization(oidcJWTVerifier(verifier, "", nil, false), "acme"))
	assertLoads(t, "acme expected, org_id globex", restricted.URL, tok("globex"), publicOnly)
	assertLoads(t, "acme expected, no org_id", restricted.URL, tok(""), publicOnly)
	assertLoads(t, "acme expected, org_id acme", restricted.URL, tok("acme"), memberView)
}

// Spec: §6.3.3 — the comparison applies under trusted-headers to
// X-Podium-User-Org.
func TestExpectedOrganization_TrustedHeaders(t *testing.T) {
	t.Parallel()
	ts := orgServer(t, requireOrganization(trustedHeadersVerifier(""), "acme"))
	hdr := func(org string) map[string]string {
		h := map[string]string{identity.HeaderUserSub: "mallory", identity.HeaderUserGroups: "engineering"}
		if org != "" {
			h[identity.HeaderUserOrg] = org
		}
		return h
	}
	assertLoads(t, "header org globex", ts.URL, hdr("globex"), publicOnly)
	assertLoads(t, "no header org", ts.URL, hdr(""), publicOnly)
	assertLoads(t, "header org acme", ts.URL, hdr("acme"), memberView)
}

// Spec: §6.3.3 — the comparison applies under injected-session-token to the
// verified org_id claim.
func TestExpectedOrganization_InjectedSessionToken(t *testing.T) {
	t.Parallel()
	priv, keys := registeredRuntimeKey(t)
	const aud = "https://podium.acme.com"
	ts := orgServer(t, requireOrganization(injectedTokenVerifier(keys, []string{aud}, nil), "acme"))
	tok := func(org string) map[string]string {
		return bearer(signRuntimeJWT(t, priv, jwt.MapClaims{
			"iss": "rt", "aud": aud, "sub": "mallory", "act": "rt", "org_id": org,
			"groups": []string{"engineering"},
			"exp":    time.Now().Add(5 * time.Minute).Unix(),
		}))
	}
	assertLoads(t, "runtime org globex", ts.URL, tok("globex"), publicOnly)
	assertLoads(t, "runtime org acme", ts.URL, tok("acme"), memberView)
}
