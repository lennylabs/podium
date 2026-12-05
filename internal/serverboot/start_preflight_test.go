package serverboot

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/pkg/identity"
)

// preflightEnv pins the variables the preflight checks read to a refusal-free
// baseline over a fresh home, so each case sets only what it tests.
func preflightEnv(t *testing.T) string {
	t.Helper()
	clearServerConfigEnv(t)
	pinIdentityEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, k := range []string{
		"PODIUM_OAUTH_ISSUER", "PODIUM_OAUTH_AUDIENCE", "PODIUM_RUNTIME_KEYS_PATH",
		"PODIUM_AUDIT_LOG_PATH", "PODIUM_AUDIT_QUEUE_MAX_BYTES", "PODIUM_AUDIT_HEADERS_FILE",
		"PODIUM_SCIM_TOKENS", "PODIUM_WEBHOOK_ALLOWED_TARGETS", "PODIUM_TRACING",
		"PODIUM_SIGN", "PODIUM_SIGN_KEY_PATH", "PODIUM_TRUSTED_PROXY_SECRET",
		"PODIUM_AUDIT_SIGNING_KEY_PATH", "PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS",
		"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT",
	} {
		t.Setenv(k, "")
	}
	return home
}

// writeRuntimeKeys writes a §6.3.2 runtime key file under dir that trusts one
// key under the issuer "rt", and returns its path.
func writeRuntimeKeys(t *testing.T, dir string) string {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "runtime-keys.json")
	reg, err := identity.LoadFilePersistedRuntimeKeyRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(identity.RuntimeKey{Issuer: "rt", Algorithm: "RS256", Key: &priv.PublicKey}); err != nil {
		t.Fatal(err)
	}
	return path
}

// preflightRefusal is one configuration the preflight refuses.
type preflightRefusal struct {
	name string
	want string
	set  func(t *testing.T, scratch string)
}

// setenv returns a case setter that sets the KEY=VALUE pairs.
func setenv(pairs ...string) func(*testing.T, string) {
	return func(t *testing.T, _ string) {
		for _, kv := range pairs {
			k, v, _ := strings.Cut(kv, "=")
			t.Setenv(k, v)
		}
	}
}

// preflightConfigFile returns a case setter that points PODIUM_CONFIG_FILE at a
// registry.yaml holding body.
func preflightConfigFile(body string) func(*testing.T, string) {
	return func(t *testing.T, scratch string) {
		path := filepath.Join(scratch, "registry.yaml")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PODIUM_CONFIG_FILE", path)
	}
}

func preflightRefusals() []preflightRefusal {
	return []preflightRefusal{
		{"strict zero-flag start", "--strict (or PODIUM_NO_AUTOSTANDALONE) requires explicit setup", setenv("PODIUM_NO_AUTOSTANDALONE=1")},
		{"signing key outside the store directory", "PODIUM_SIGN_KEY_PATH is unset", func(t *testing.T, scratch string) {
			t.Setenv("PODIUM_SQLITE_PATH", filepath.Join(scratch, "db", "podium.db"))
		}},
		{"audit destination list", "config.audit_sink_unavailable", setenv("PODIUM_AUDIT_LOG_PATH=s3://bucket/key")},
		{"audit queue bound", "config.audit_sink_unavailable", setenv("PODIUM_AUDIT_QUEUE_MAX_BYTES=many")},
		{"audit headers file", "config.audit_sink_unavailable", func(t *testing.T, scratch string) {
			t.Setenv("PODIUM_AUDIT_HEADERS_FILE", filepath.Join(scratch, "absent-headers"))
		}},
		{"pii redaction pattern", "pii redaction config", preflightConfigFile(
			"registry:\n  pii_redaction:\n    patterns:\n      - name: broken\n        regex: \"(\"\n")},
		{"declared layer entry", "declared layer b must set exactly one source", preflightConfigFile(
			"registry:\n  layers:\n    - id: a\n      source:\n        local:\n          path: /srv/a\n    - id: b\n      source: {}\n")},
		{"scim tokens", "config.invalid_scim_tokens", setenv(
			"PODIUM_IDENTITY_PROVIDER=trusted-headers", "PODIUM_MULTI_TENANT=true",
			"PODIUM_TRUSTED_PROXY_SECRET=proxy-secret-0123456789abcdef0123", "PODIUM_SCIM_TOKENS=bare")},
		{"webhook allowlist", "PODIUM_WEBHOOK_ALLOWED_TARGETS", setenv("PODIUM_WEBHOOK_ALLOWED_TARGETS=10.0.0.0/99")},
		{"tracing exporter", "tracing: unknown PODIUM_TRACING value", setenv("PODIUM_TRACING=jaeger")},
		{"unreadable runtime key file", "config.runtime_keys_unavailable", func(t *testing.T, scratch string) {
			path := filepath.Join(scratch, "keys.json")
			if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PODIUM_RUNTIME_KEYS_PATH", path)
		}},
		{"injected-session-token audience", "config.injected_token_audience_unset", setenv("PODIUM_IDENTITY_PROVIDER=injected-session-token")},
		{"injected-session-token empty key set", "config.runtime_keys_unavailable", setenv(
			"PODIUM_IDENTITY_PROVIDER=injected-session-token", "PODIUM_OAUTH_AUDIENCE=https://podium.acme.com")},
		{"oidc-jwt issuer scheme", "config.invalid_issuer_scheme", setenv(
			"PODIUM_IDENTITY_PROVIDER=oidc-jwt", "PODIUM_OAUTH_ISSUER=http://idp.acme.com", "PODIUM_OAUTH_AUDIENCE=https://podium.acme.com")},
		{"oidc-jwt audience", "config.oidc_jwt_audience_unset", setenv(
			"PODIUM_IDENTITY_PROVIDER=oidc-jwt", "PODIUM_OAUTH_ISSUER=https://idp.acme.com")},
		{"provider without a verifier", "config.identity_provider_unverified", setenv("PODIUM_IDENTITY_PROVIDER=oauth-device-code")},
		{"anchor key path is the signing key path", "config.audit_anchor_key_shared: PODIUM_AUDIT_SIGNING_KEY_PATH and PODIUM_SIGN_KEY_PATH both resolve to", func(t *testing.T, scratch string) {
			sharedKeyPathEnv(t, filepath.Join(scratch, "keys", "registry.key"))
		}},
		{"anchor key file is the signing key file", "which the registry signing key file at", func(t *testing.T, scratch string) {
			path := filepath.Join(scratch, "existing-keys", "registry.key")
			if _, err := generateKeyFile(path); err != nil {
				t.Fatal(err)
			}
			sharedKeyPathEnv(t, path)
		}},
		{"missing layer path", "open layer path", func(t *testing.T, scratch string) {
			t.Setenv("PODIUM_LAYER_PATH", filepath.Join(scratch, "absent-registry"))
		}},
		{"missing declared local path", "source: unreachable: open ", func(t *testing.T, scratch string) {
			preflightConfigFile("registry:\n  layers:\n    - id: a\n      source:\n        local:\n          path: "+
				filepath.Join(scratch, "absent-layer")+"\n")(t, scratch)
		}},
	}
}

// sharedKeyPathEnv names path as both the registry signing key and the audit
// anchor key, with anchoring on and the default file destination.
func sharedKeyPathEnv(t *testing.T, path string) {
	t.Helper()
	t.Setenv("PODIUM_SIGN_KEY_PATH", path)
	t.Setenv("PODIUM_AUDIT_SIGNING_KEY_PATH", path)
	t.Setenv("PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS", "60")
}

// Spec: §13.12 (Values the registry refuses), §6.3.2, §6.3.3, §13.10 — each
// refusal the configuration alone decides is made by preflightStart, with
// the code and message the start reports.
func TestPreflightStart_Refusals(t *testing.T) {
	for _, tc := range preflightRefusals() {
		t.Run(tc.name, func(t *testing.T) {
			preflightEnv(t)
			if tc.name != "strict zero-flag start" {
				t.Setenv("PODIUM_STANDALONE", "true")
			}
			tc.set(t, t.TempDir())
			cfg, err := loadBootConfig()
			if err != nil {
				t.Fatalf("loadBootConfig = %v, want the refusal to come from preflightStart", err)
			}
			if _, err := preflightStart(cfg); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("preflightStart = %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

// Spec: §13.12, §6.3.2, §7.3.2, §8.2 — a configuration the preflight accepts
// resolves the values run builds from: the runtime key set read from its
// file, the selected provider, the webhook allowlist, and the scrubber.
func TestPreflightStart_ResolvesWhatRunBuildsFrom(t *testing.T) {
	preflightEnv(t)
	t.Setenv("PODIUM_STANDALONE", "true")
	keys := writeRuntimeKeys(t, t.TempDir())
	t.Setenv("PODIUM_IDENTITY_PROVIDER", "injected-session-token")
	t.Setenv("PODIUM_OAUTH_AUDIENCE", "https://podium.acme.com")
	t.Setenv("PODIUM_RUNTIME_KEYS_PATH", keys)
	t.Setenv("PODIUM_WEBHOOK_ALLOWED_TARGETS", "hooks.acme.com")
	t.Setenv("PODIUM_SCIM_TOKENS", "scim-token-0123456789")
	cfg, err := loadBootConfig()
	if err != nil {
		t.Fatal(err)
	}
	pre, err := preflightStart(cfg)
	if err != nil {
		t.Fatalf("preflightStart = %v, want nil", err)
	}
	if pre.provider == nil || pre.provider.ID() != "injected-session-token" {
		t.Errorf("provider = %v, want injected-session-token", pre.provider)
	}
	if pre.runtimeKeysPath != keys || len(pre.runtimeKeys.All()) != 1 {
		t.Errorf("runtime keys = %q with %d key(s), want %q with 1", pre.runtimeKeysPath, len(pre.runtimeKeys.All()), keys)
	}
	if got := pre.urlPolicy.AllowedTargets(); len(got) != 1 || got[0] != "hooks.acme.com" {
		t.Errorf("webhook allowlist = %v, want [hooks.acme.com]", got)
	}
	if pre.scrubber == nil {
		t.Error("scrubber = nil, want the default-on scrubber")
	}
}

// Spec: §13.12 (Values the registry refuses) — a start the configuration
// refuses never reaches the bind, writes no standalone default file, creates
// no store, and generates no signing key. Before the fix, run bound its
// listener, wrote ~/.podium/sync.yaml and registry.yaml, created and migrated
// the SQLite store, generated the signing key, and ingested the layer before
// it refused an oidc-jwt issuer or an unreadable runtime key file.
func TestRun_ConfigRefusalPrecedesEverySideEffect(t *testing.T) {
	for _, tc := range preflightRefusals() {
		t.Run(tc.name, func(t *testing.T) {
			home := preflightEnv(t)
			if tc.name != "strict zero-flag start" {
				layerPath := filepath.Join(t.TempDir(), "registry")
				testharness.WriteTree(t, layerPath, testharness.WriteTreeOption{Path: "alpha/ARTIFACT.md", Content: artifactBody})
				t.Setenv("PODIUM_LAYER_PATH", layerPath)
				t.Setenv("PODIUM_BIND", "127.0.0.1:0")
			}
			scratch := t.TempDir()
			tc.set(t, scratch)
			// The hook aborts the run, so a regression that reaches the bind
			// fails here rather than starting a registry on the default
			// address, which the strict case leaves in effect.
			var bound []string
			bootListenHook = func(addr string) error {
				bound = append(bound, addr)
				return errors.New("test: run reached the bind")
			}
			t.Cleanup(func() { bootListenHook = nil })

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			err := run(ctx, func() {})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("run = %v, want an error containing %q", err, tc.want)
			}
			if len(bound) > 0 {
				t.Errorf("run reached the bind of %v before the refusal", bound)
			}
			for _, dir := range []string{filepath.Join(home, ".podium"), filepath.Join(home, "podium-artifacts"), filepath.Join(scratch, "db"), filepath.Join(scratch, "keys")} {
				if _, err := os.Stat(dir); !os.IsNotExist(err) {
					t.Errorf("the refused start created %s", dir)
				}
			}
		})
	}
}

// Spec: §6.3.2, §13.12 (PODIUM_RUNTIME_KEYS_PATH) — an unset path yields an
// empty key set, a missing file an empty set (the bootstrap guard refuses
// that under injected-session-token), and a file that does not parse the
// config.runtime_keys_unavailable refusal naming the path.
func TestLoadRuntimeKeys(t *testing.T) {
	t.Parallel()
	keys, err := loadRuntimeKeys("")
	if err != nil || len(keys.All()) != 0 {
		t.Errorf("unset path = %v, %v; want an empty set", keys, err)
	}
	dir := t.TempDir()
	if keys, err := loadRuntimeKeys(filepath.Join(dir, "absent.json")); err != nil || len(keys.All()) != 0 {
		t.Errorf("missing file = %v, %v; want an empty set", keys, err)
	}
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("[{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadRuntimeKeys(bad); err == nil || !strings.HasPrefix(err.Error(), "config.runtime_keys_unavailable") || !strings.Contains(err.Error(), bad) {
		t.Errorf("unparseable file = %v, want config.runtime_keys_unavailable naming %s", err, bad)
	}
}

// Spec: §8.6, §13.12 (PODIUM_AUDIT_SIGNING_KEY_PATH) — the shared-path check
// refuses only while anchoring runs on a file destination with signing on and
// the two paths name one file; it leaves a file that does not parse to the
// loaders, which refuse it with their own codes.
func TestSharedAnchorKeyPathError_Conditions(t *testing.T) {
	dir := t.TempDir()
	shared := filepath.Join(dir, "k")
	t.Setenv("PODIUM_SIGN_KEY_PATH", shared)
	on := &Config{auditAnchorInterval: 60, auditSigningKeyPath: shared}
	if err := sharedAnchorKeyPathError(on, true); err == nil {
		t.Error("shared absent path = nil, want config.audit_anchor_key_shared")
	}
	for name, c := range map[string]struct {
		cfg      *Config
		fileDest bool
	}{
		"anchoring off":       {&Config{auditSigningKeyPath: shared}, true},
		"no file destination": {on, false},
		"signing off":         {&Config{auditAnchorInterval: 60, auditSigningKeyPath: shared, signMode: "none"}, true},
		"separate paths":      {&Config{auditAnchorInterval: 60, auditSigningKeyPath: filepath.Join(dir, "audit.key")}, true},
	} {
		if err := sharedAnchorKeyPathError(c.cfg, c.fileDest); err != nil {
			t.Errorf("%s: %v, want nil", name, err)
		}
	}
	if err := os.WriteFile(shared, []byte("not a key file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sharedAnchorKeyPathError(on, true); err != nil {
		t.Errorf("unparseable shared file = %v, want nil for the loaders to refuse", err)
	}
	rel, err := filepath.Rel(mustGetwd(t), shared)
	if err == nil && !samePath(rel, shared) {
		t.Errorf("samePath(%q, %q) = false, want true", rel, shared)
	}
}

func mustGetwd(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return wd
}
