package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Spec: §13.12 — a PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS, or a registry.yaml
// identity_provider.jwks_stale_grace_seconds, that is not an integer from 0 to
// 86400 refuses startup with config.invalid naming the setting, under every
// identity provider. A value such as 0s does not start the registry on the
// 300-second default.
// Matrix: §6.10 (config.invalid)
func TestJWKSStaleGrace_StartupRefusesInvalidValue(t *testing.T) {
	t.Parallel()
	const envRefusal = "config.invalid: PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS must be an integer from 0 to 86400"
	for _, value := range []string{"0s", "-1", "86401", "9223372037"} {
		out := runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS=" + value},
			"serve", "--standalone", "--bind", "127.0.0.1:0")
		combined := out.Stderr + out.Stdout
		if out.Exit == 0 || !strings.Contains(combined, envRefusal) {
			t.Errorf("serve with PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS=%s: exit=%d\n%s", value, out.Exit, combined)
		}
	}

	cfgPath := filepath.Join(t.TempDir(), "registry.yaml")
	if err := os.WriteFile(cfgPath, []byte("registry:\n  identity_provider:\n    jwks_stale_grace_seconds: 5m\n"), 0o600); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}
	out := runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_CONFIG_FILE=" + cfgPath},
		"serve", "--standalone", "--bind", "127.0.0.1:0")
	combined := out.Stderr + out.Stdout
	if out.Exit == 0 || !strings.Contains(combined, "config.invalid: registry.yaml identity_provider.jwks_stale_grace_seconds must be an integer from 0 to 86400") {
		t.Errorf("serve with registry.yaml jwks_stale_grace_seconds: 5m: exit=%d\n%s", out.Exit, combined)
	}
}

// Spec: §13.12 — through the binary, `podium config show --server` reports an
// invalid grace as the value set, marked invalid, and warns with the
// config.invalid refusal.
func TestJWKSStaleGrace_ConfigShowMarksInvalidValue(t *testing.T) {
	t.Parallel()
	out := runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS=0s"},
		"config", "show", "--server")
	cliWantExit(t, out, 0, "config show --server with an invalid PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS")
	cliContains(t, out.Stderr, "warning: config.invalid: PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS must be an integer from 0 to 86400", "config show warning")
	cliContains(t, out.Stdout, "0s (invalid)", "config show settings")
}
