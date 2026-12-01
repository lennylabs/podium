package serverboot

// Configuration coverage for the §13.12 PODIUM_ACCEPT_UNVERIFIED_EMAIL opt-out:
// LoadConfig reads it from the environment and from registry.yaml, the
// environment wins, and Settings() reports it.

import (
	"os"
	"path/filepath"
	"testing"
)

// Spec: §13.12 — the opt-out defaults to false and reads true from the
// environment variable.
func TestLoadConfig_AcceptUnverifiedEmailFromEnv(t *testing.T) {
	noConfigFile(t)
	t.Setenv("PODIUM_ACCEPT_UNVERIFIED_EMAIL", "")
	if LoadConfig().acceptUnverifiedEmail {
		t.Error("acceptUnverifiedEmail = true with nothing set, want false")
	}
	t.Setenv("PODIUM_ACCEPT_UNVERIFIED_EMAIL", "true")
	if !LoadConfig().acceptUnverifiedEmail {
		t.Error("acceptUnverifiedEmail = false with the env var true, want true")
	}
}

// Spec: §13.12 — identity_provider.accept_unverified_email sets the opt-out
// from registry.yaml, and a set environment variable wins over the file.
func TestLoadConfig_AcceptUnverifiedEmailFromYAML(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		env  string
		want bool
	}{
		{"file true", "true", "", true},
		{"file false", "false", "", false},
		{"env false wins over file true", "true", "false", false},
		{"env true wins over file false", "false", "true", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "registry.yaml")
			body := "registry:\n  identity_provider:\n    accept_unverified_email: " + tc.yaml + "\n"
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatalf("write: %v", err)
			}
			t.Setenv("PODIUM_CONFIG_FILE", path)
			t.Setenv("PODIUM_ACCEPT_UNVERIFIED_EMAIL", tc.env)
			if got := LoadConfig().acceptUnverifiedEmail; got != tc.want {
				t.Errorf("acceptUnverifiedEmail = %v, want %v", got, tc.want)
			}
		})
	}
}

// Spec: §13.12 — `podium config show --server` reports the opt-out under its
// config-file key, sourced to the environment variable when it is set.
func TestSettings_AcceptUnverifiedEmail(t *testing.T) {
	t.Setenv("PODIUM_ACCEPT_UNVERIFIED_EMAIL", "true")
	row := setting(t, &Config{acceptUnverifiedEmail: true}, "identity_provider.accept_unverified_email")
	if row.Value != "true" || row.Source != "PODIUM_ACCEPT_UNVERIFIED_EMAIL" {
		t.Errorf("row = (%q, %q), want (true, PODIUM_ACCEPT_UNVERIFIED_EMAIL)", row.Value, row.Source)
	}
}
