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
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/identity"
)

// graceRefusal is the start of the config.invalid refusal for an invalid
// PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS.
const graceRefusal = "config.invalid: PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS must be an integer from 0 to 86400"

// Spec: §13.12 — PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS sets the grace, an
// explicit 0 survives as no grace, surrounding whitespace is removed, and an
// unset value leaves the 300-second default.
func TestLoadConfig_JWKSStaleGraceFromEnv(t *testing.T) {
	cases := []struct {
		env  string
		want time.Duration
	}{
		{"", identity.DefaultJWKSStaleGrace},
		{"0", 0},
		{" 0 ", 0},
		{"45", 45 * time.Second},
		{"86400", 86400 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.env, func(t *testing.T) {
			noConfigFile(t)
			t.Setenv("PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS", tc.env)
			c := LoadConfig()
			if got := c.oauthJWKSStaleGrace(); got != tc.want {
				t.Errorf("grace = %v, want %v", got, tc.want)
			}
			if err := c.validate(); err != nil {
				t.Errorf("validate = %v, want nil", err)
			}
		})
	}
}

// Spec: §13.12 — a set value that is not an integer from 0 to 86400 refuses
// the start with config.invalid naming the setting, and config show reports
// it marked invalid with the refusal as a warning. A value such as 0s does
// not fall back to the 300-second default.
// Matrix: §6.10 (config.invalid)
func TestLoadConfig_JWKSStaleGraceRefusesInvalidEnv(t *testing.T) {
	for _, value := range []string{"0s", "60s", "5m", "-1", "86401", "9223372037", "1e2", "soon"} {
		t.Run(value, func(t *testing.T) {
			noConfigFile(t)
			t.Setenv("PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS", value)
			c := LoadConfig()
			if err := c.validate(); err == nil || !strings.Contains(err.Error(), graceRefusal) {
				t.Errorf("validate = %v, want the %q refusal", err, graceRefusal)
			}
			found := false
			for _, err := range c.SettingErrors() {
				found = found || strings.Contains(err.Error(), graceRefusal)
			}
			if !found {
				t.Errorf("SettingErrors = %v, want the grace refusal", c.SettingErrors())
			}
			row := setting(t, c, "identity_provider.jwks_stale_grace_seconds")
			if row.Value != value+" (invalid)" || row.Source != "PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS" {
				t.Errorf("config show row = (%q, %q), want (%q, PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS)", row.Value, row.Source, value+" (invalid)")
			}
		})
	}
}

// Spec: §13.12 — identity_provider.jwks_stale_grace_seconds sets the grace from
// registry.yaml, an explicit 0 survives, a value outside 0 to 86400 or one
// that is not an integer refuses the start, and the environment variable wins
// over the file.
func TestLoadConfig_JWKSStaleGraceFromYAML(t *testing.T) {
	const fileRefusal = "config.invalid: registry.yaml identity_provider.jwks_stale_grace_seconds must be an integer from 0 to 86400"
	cases := []struct {
		name    string
		yaml    string
		env     string
		want    time.Duration
		refusal string
	}{
		{name: "zero", yaml: "0", want: 0},
		{name: "positive", yaml: "90", want: 90 * time.Second},
		{name: "env wins", yaml: "90", env: "10", want: 10 * time.Second},
		{name: "negative", yaml: "-5", refusal: fileRefusal},
		{name: "above the cap", yaml: "86401", refusal: fileRefusal},
		{name: "duration", yaml: "5m", refusal: fileRefusal},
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
			c := LoadConfig()
			err := c.validate()
			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refusal) {
					t.Errorf("validate = %v, want the %q refusal", err, tc.refusal)
				}
				return
			}
			if err != nil {
				t.Errorf("validate = %v, want nil", err)
			}
			if got := c.oauthJWKSStaleGrace(); got != tc.want {
				t.Errorf("grace = %v, want %v", got, tc.want)
			}
		})
	}
}

// Spec: §13.12 — `podium config show --server` reports the effective grace
// under its config-file key, with the default and its source when nothing
// sets it.
func TestSettings_JWKSStaleGrace(t *testing.T) {
	noConfigFile(t)
	t.Setenv("PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS", "")
	row := setting(t, LoadConfig(), "identity_provider.jwks_stale_grace_seconds")
	if row.Value != "300" || row.Source != "default" {
		t.Errorf("default grace row = (%q, %q), want (300, default)", row.Value, row.Source)
	}
	t.Setenv("PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS", "0")
	row = setting(t, LoadConfig(), "identity_provider.jwks_stale_grace_seconds")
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
