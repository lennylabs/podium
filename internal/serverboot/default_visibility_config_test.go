package serverboot

import (
	"strings"
	"testing"
)

// Spec: §13.12 — PODIUM_DEFAULT_LAYER_VISIBILITY, and the registry.yaml key
// default_layer_visibility it overrides, is public, organization, or private.
// Any other non-empty value, users included, fails startup with
// config.invalid naming the value; an unset value resolves to the deployment
// default and is accepted.
func TestConfig_DefaultLayerVisibilityRefusesOffListValue(t *testing.T) {
	load := func(t *testing.T) *Config {
		t.Helper()
		c := LoadConfig()
		c.bind = "127.0.0.1:8080"
		c.storeType = "sqlite"
		c.objectStore = "filesystem"
		return c
	}
	for _, v := range []string{"users", "Private", "bogus"} {
		t.Run("env "+v, func(t *testing.T) {
			noConfigFile(t)
			t.Setenv("PODIUM_DEFAULT_LAYER_VISIBILITY", v)
			err := load(t).validate()
			if err == nil || !strings.Contains(err.Error(), "config.invalid:") || !strings.Contains(err.Error(), `"`+v+`"`) {
				t.Fatalf("validate() = %v, want config.invalid naming %q", err, v)
			}
		})
	}
	t.Run("config file users", func(t *testing.T) {
		writeConfigFile(t, "registry:\n  default_layer_visibility: users\n")
		t.Setenv("PODIUM_DEFAULT_LAYER_VISIBILITY", "")
		if err := load(t).validate(); err == nil || !strings.Contains(err.Error(), "config.invalid:") {
			t.Fatalf("validate() = %v, want config.invalid", err)
		}
	})
	for _, v := range []string{"", "public", "organization", "private"} {
		t.Run("accepted "+v, func(t *testing.T) {
			noConfigFile(t)
			t.Setenv("PODIUM_DEFAULT_LAYER_VISIBILITY", v)
			if err := load(t).validate(); err != nil {
				t.Fatalf("validate() = %v, want nil", err)
			}
		})
	}
}

// Spec: §13.12 — SettingErrors reports the refusal of an off-list default
// layer visibility, the one validate returns, so `podium config show
// --server` prints it as a warning; an accepted value reports none.
func TestConfig_DefaultLayerVisibilitySettingErrors(t *testing.T) {
	for _, tc := range []struct{ value, want string }{
		{"users", `"users"`},
		{"private", ""},
	} {
		t.Run(tc.value, func(t *testing.T) {
			noConfigFile(t)
			t.Setenv("PODIUM_DEFAULT_LAYER_VISIBILITY", tc.value)
			c := LoadConfig()
			var found []string
			for _, err := range c.SettingErrors() {
				if strings.Contains(err.Error(), "PODIUM_DEFAULT_LAYER_VISIBILITY") {
					found = append(found, err.Error())
				}
			}
			if tc.want == "" {
				if len(found) != 0 {
					t.Fatalf("SettingErrors() = %q, want none for the default visibility", found)
				}
				return
			}
			if len(found) != 1 || !strings.Contains(found[0], "config.invalid:") || !strings.Contains(found[0], tc.want) {
				t.Fatalf("SettingErrors() default-visibility refusals = %q, want one config.invalid naming %s", found, tc.want)
			}
		})
	}
}
