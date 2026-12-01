package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Spec: §13.12 — `podium config show --server` names the registry.yaml key as
// the source of each value the file sets, and reports default for a value
// that neither the environment nor the file sets. The binary printed default
// for these file values, and printed registry.yaml for rows the file did not
// set and an empty source for rows read from the environment alone.
func TestConfigShowServer_FileValuesNameTheirKey(t *testing.T) {
	t.Parallel()
	cfgFile := filepath.Join(t.TempDir(), "registry.yaml")
	body := "registry:\n" +
		"  bind: 127.0.0.1:9191\n" +
		"  public_mode: false\n" +
		"  store:\n" +
		"    type: postgres\n" +
		"    sqlite_path: /srv/podium/podium.db\n" +
		"  object_store:\n" +
		"    type: s3\n" +
		"    filesystem_root: /srv/podium/objects\n" +
		"    region: eu-west-1\n" +
		"    force_path_style: true\n" +
		"  embedding_provider:\n" +
		"    type: openai\n" +
		"    api_key: sk-acme\n" +
		"  default_layer_visibility: organization\n" +
		"  read_only:\n" +
		"    probe_failures: 4\n" +
		"    probe_interval_seconds: 7\n"
	if err := os.WriteFile(cfgFile, []byte(body), 0o600); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}
	table := configShowSettings(t, []string{
		"HOME=" + t.TempDir(),
		"PODIUM_CONFIG_FILE=" + cfgFile,
		"PODIUM_BIND=", "PODIUM_PUBLIC_MODE=", "PODIUM_REGISTRY_STORE=", "PODIUM_SQLITE_PATH=",
		"PODIUM_OBJECT_STORE=", "PODIUM_FILESYSTEM_ROOT=", "PODIUM_S3_REGION=", "PODIUM_S3_FORCE_PATH_STYLE=",
		"PODIUM_DEFAULT_LAYER_VISIBILITY=", "PODIUM_READONLY_PROBE_FAILURES=", "PODIUM_READONLY_PROBE_INTERVAL=",
		"OPENAI_API_KEY=", "PODIUM_OAUTH_ISSUER=", "PODIUM_OPERATOR_TOKEN=",
	})
	for _, tc := range []struct{ name, value, source string }{
		{"bind", "127.0.0.1:9191", "registry.yaml:bind"},
		{"public_mode", "false", "registry.yaml:public_mode"},
		{"store.type", "postgres", "registry.yaml:store.type"},
		{"store.sqlite_path", "/srv/podium/podium.db", "registry.yaml:store.sqlite_path"},
		{"object_store.type", "s3", "registry.yaml:object_store.type"},
		{"object_store.filesystem_root", "/srv/podium/objects", "registry.yaml:object_store.filesystem_root"},
		{"object_store.s3_region", "eu-west-1", "registry.yaml:object_store.region"},
		{"object_store.s3_force_path_style", "true", "registry.yaml:object_store.force_path_style"},
		{"openai_api_key", "<redacted>", "registry.yaml:embedding_provider.api_key"},
		{"layers.default_visibility", "organization", "registry.yaml:default_layer_visibility"},
		{"read_only.probe_failures", "4", "registry.yaml:read_only.probe_failures"},
		{"read_only.probe_interval_seconds", "7", "registry.yaml:read_only.probe_interval_seconds"},
		// Rows the file does not set.
		{"identity_provider.issuer", "", "default"},
		{"operator_token", "", "default"},
	} {
		if v, src := settingRow(t, table, tc.name); v != tc.value || src != tc.source {
			t.Errorf("%s = (%q, %q), want (%q, %q)\n%s", tc.name, v, src, tc.value, tc.source, table)
		}
	}
}

// Spec: §13.12 — `podium config show --server` prints the refusal of a
// PODIUM_MAX_USER_LAYERS that is not an integer of 0 or more as a warning,
// marks the row invalid, and still exits 0.
func TestConfigShowServer_WarnsOnInvalidMaxUserLayers(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", []string{
		"HOME=" + t.TempDir(),
		"PODIUM_CONFIG_FILE=" + filepath.Join(t.TempDir(), "absent.yaml"),
		"PODIUM_MAX_USER_LAYERS=-2",
	}, "config", "show", "--server")
	if res.Exit != 0 {
		t.Fatalf("config show exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, `warning: config.invalid: PODIUM_MAX_USER_LAYERS must be an integer of 0 or more, got "-2"`) {
		t.Errorf("stderr lacks the warning:\n%s", res.Stderr)
	}
	if !strings.Contains(res.Stdout, `-2 (invalid)`) {
		t.Errorf("stdout lacks the marked row:\n%s", res.Stdout)
	}
}
