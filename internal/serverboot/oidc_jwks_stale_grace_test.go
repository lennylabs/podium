package serverboot

// Coverage for the §6.3.3 / §13.12 stale-JWKS grace under oidc-jwt: the
// configuration reaches the verifier from the environment and registry.yaml,
// Settings() reports it, and a request carrying a token the cached key set
// signed is anonymous once the set's age passes the TTL plus the grace while
// the issuer is unreachable.

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/identity"
)

// Spec: §13.12 — PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS sets the grace, an
// explicit 0 survives as no grace, and an unset, unparsable, or negative value
// leaves the 300-second default.
func TestLoadConfig_JWKSStaleGraceFromEnv(t *testing.T) {
	cases := []struct {
		env  string
		want time.Duration
	}{
		{"", identity.DefaultJWKSStaleGrace},
		{"0", 0},
		{"45", 45 * time.Second},
		{"-1", identity.DefaultJWKSStaleGrace},
		{"soon", identity.DefaultJWKSStaleGrace},
	}
	for _, tc := range cases {
		t.Run(tc.env, func(t *testing.T) {
			noConfigFile(t)
			t.Setenv("PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS", tc.env)
			if got := LoadConfig().oauthJWKSStaleGrace(); got != tc.want {
				t.Errorf("grace = %v, want %v", got, tc.want)
			}
		})
	}
}

// Spec: §13.12 — identity_provider.jwks_stale_grace_seconds sets the grace from
// registry.yaml, an explicit 0 survives, a negative value is ignored, and the
// environment variable wins over the file.
func TestLoadConfig_JWKSStaleGraceFromYAML(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		env  string
		want time.Duration
	}{
		{"zero", "0", "", 0},
		{"positive", "90", "", 90 * time.Second},
		{"negative", "-5", "", identity.DefaultJWKSStaleGrace},
		{"env wins", "90", "10", 10 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "registry.yaml")
			body := "registry:\n  identity_provider:\n    jwks_stale_grace_seconds: " + tc.yaml + "\n"
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatalf("write: %v", err)
			}
			t.Setenv("PODIUM_CONFIG_FILE", path)
			t.Setenv("PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS", tc.env)
			if got := LoadConfig().oauthJWKSStaleGrace(); got != tc.want {
				t.Errorf("grace = %v, want %v", got, tc.want)
			}
		})
	}
}

// Spec: §13.12 — `podium config show --server` reports the effective grace
// under its config-file key, including the default when nothing sets it.
func TestSettings_JWKSStaleGrace(t *testing.T) {
	t.Setenv("PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS", "")
	if got := setting(t, &Config{}, "identity_provider.jwks_stale_grace_seconds").Value; got != "300" {
		t.Errorf("default grace row = %q, want 300", got)
	}
	t.Setenv("PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS", "0")
	zero := 0
	row := setting(t, &Config{oauthJWKSStaleGraceSeconds: &zero}, "identity_provider.jwks_stale_grace_seconds")
	if row.Value != "0" || row.Source != "PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS" {
		t.Errorf("grace row = (%q, %q), want (0, PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS)", row.Value, row.Source)
	}
}

// Spec: §6.3.3 — while the issuer is unreachable, a token the cached key set
// verifies resolves an authenticated caller only until the set's age reaches
// the TTL plus the grace; after that the request-time verifier resolves the
// anonymous caller rather than an error, and the token presents no identity.
func TestOIDCJWTVerifier_AnonymousPastStaleGrace(t *testing.T) {
	t.Parallel()
	idp := newJWKSIdP(t)
	const ttl = 200 * time.Millisecond
	v := identity.NewOIDCVerifier(idp.issuer(), gwAudiences, ttl, identity.WithJWKSStaleGrace(0))
	if err := v.Prime(); err != nil {
		t.Fatalf("Prime: %v", err)
	}
	verify := oidcJWTVerifier(v, "", nil, false)
	raw := idp.sign(t, gwClaims(idp.issuer(), "alice@acme.com", []string{"engineering"}))
	r := httptest.NewRequest("GET", "/v1/search_artifacts", nil)
	r.Header.Set("Authorization", "Bearer "+raw)
	id, err := verify(r)
	if err != nil || !id.IsAuthenticated {
		t.Fatalf("fresh key set: id = %+v, err = %v; want an authenticated caller", id, err)
	}

	idp.srv.Close()
	time.Sleep(ttl + 50*time.Millisecond)
	id, err = verify(r)
	if err != nil {
		t.Fatalf("past TTL+grace with the issuer unreachable: err = %v, want the anonymous caller", err)
	}
	if id.IsAuthenticated || id.Sub != "" {
		t.Errorf("identity = %+v, want anonymous", id)
	}
}
