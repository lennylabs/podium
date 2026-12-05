package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness/cmdharness"
)

// refusalCase is one startup refusal the configuration alone decides.
type refusalCase struct {
	name string
	code string
	// env returns the case's environment for the home and a scratch
	// directory outside it, which holds any file the case names.
	env func(t *testing.T, home, scratch string) []string
	// args replaces the default `serve --standalone --layer-path <seed>`.
	args []string
	// outside names paths under scratch the refused start must not create.
	outside []string
}

// writeScratch writes body to name under dir and returns its path.
func writeScratch(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// refusalCases lists one case per family of configuration refusal that run
// used to make after its side effects.
func refusalCases() []refusalCase {
	identity := func(extra ...string) func(*testing.T, string, string) []string {
		return func(_ *testing.T, _, _ string) []string { return extra }
	}
	return []refusalCase{
		{name: "oidc-jwt http issuer", code: "config.invalid_issuer_scheme", env: identity(
			"PODIUM_IDENTITY_PROVIDER=oidc-jwt",
			"PODIUM_OAUTH_ISSUER=http://idp.acme.example",
			"PODIUM_OAUTH_AUDIENCE=https://podium.acme.example")},
		{name: "oidc-jwt audience unset", code: "config.oidc_jwt_audience_unset", env: identity(
			"PODIUM_IDENTITY_PROVIDER=oidc-jwt",
			"PODIUM_OAUTH_ISSUER=https://idp.acme.example",
			"PODIUM_OAUTH_AUDIENCE= , ")},
		{name: "injected-session-token audience unset", code: "config.injected_token_audience_unset", env: identity(
			"PODIUM_IDENTITY_PROVIDER=injected-session-token",
			"PODIUM_OAUTH_AUDIENCE=")},
		{name: "unparseable runtime key file", code: "config.runtime_keys_unavailable",
			env: func(t *testing.T, _, scratch string) []string {
				return []string{"PODIUM_RUNTIME_KEYS_PATH=" + writeScratch(t, scratch, "runtime-keys.json", "{not json")}
			}},
		{name: "empty runtime key set", code: "config.runtime_keys_unavailable", env: identity(
			"PODIUM_IDENTITY_PROVIDER=injected-session-token",
			"PODIUM_OAUTH_AUDIENCE=https://podium.acme.example",
			"PODIUM_RUNTIME_KEYS_PATH=")},
		{name: "provider without a verifier", code: "config.identity_provider_unverified", env: identity(
			"PODIUM_IDENTITY_PROVIDER=oauth-device-code")},
		{name: "strict with no configuration", code: "--strict (or PODIUM_NO_AUTOSTANDALONE) requires explicit setup",
			// A --bind flag counts as explicit configuration, so the case leaves
			// the default address 127.0.0.1:8080 in effect. The refusal comes
			// before the bind; a regression would serve on that address until
			// the run's deadline, and the in-process test in serverboot aborts
			// such a run at the bind instead.
			env: identity(), args: []string{"serve", "--strict"}},
		{name: "signing key outside the store directory", code: "PODIUM_SIGN_KEY_PATH is unset",
			env: func(_ *testing.T, _, scratch string) []string {
				return []string{"PODIUM_SQLITE_PATH=" + filepath.Join(scratch, "db", "podium.db")}
			}, outside: []string{"db"}},
		{name: "audit destination list", code: "config.audit_sink_unavailable", env: identity(
			"PODIUM_AUDIT_LOG_PATH=s3://bucket/key")},
		{name: "pii redaction pattern", code: "pii redaction config",
			env: func(t *testing.T, _, scratch string) []string {
				return []string{"PODIUM_CONFIG_FILE=" + writeScratch(t, scratch, "registry.yaml",
					"registry:\n  pii_redaction:\n    patterns:\n      - name: broken\n        regex: \"(\"\n")}
			}},
		{name: "declared layer entry", code: "declared layer second must set exactly one source (git or local)",
			env: func(t *testing.T, _, scratch string) []string {
				first := filepath.Join(scratch, "first")
				if err := os.MkdirAll(filepath.Join(first, "seed"), 0o755); err != nil {
					t.Fatal(err)
				}
				writeScratch(t, first, "seed/ARTIFACT.md", agentArtifact("seed"))
				return []string{"PODIUM_CONFIG_FILE=" + writeScratch(t, scratch, "registry.yaml",
					"registry:\n  layers:\n    - id: first\n      source:\n        local:\n          path: "+first+
						"\n    - id: second\n      source: {}\n")}
			}},
		{name: "scim tokens", code: "config.invalid_scim_tokens", env: identity(
			"PODIUM_IDENTITY_PROVIDER=trusted-headers",
			"PODIUM_MULTI_TENANT=true",
			"PODIUM_TRUSTED_PROXY_SECRET=proxy-secret-0123456789abcdef0123",
			"PODIUM_SCIM_TOKENS=token-without-an-organization")},
		{name: "webhook allowlist", code: "PODIUM_WEBHOOK_ALLOWED_TARGETS", env: identity(
			"PODIUM_WEBHOOK_ALLOWED_TARGETS=10.0.0.0/99")},
		{name: "tracing exporter", code: "unknown PODIUM_TRACING value", env: identity(
			"PODIUM_TRACING=jaeger")},
		{name: "anchor key path is the signing key path", code: "config.audit_anchor_key_shared",
			env: func(_ *testing.T, _, scratch string) []string {
				key := filepath.Join(scratch, "keys", "registry.key")
				return []string{"PODIUM_SIGN_KEY_PATH=" + key, "PODIUM_AUDIT_SIGNING_KEY_PATH=" + key,
					"PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS=60"}
			}, outside: []string{"keys"}},
		{name: "anchor key path is a link to the signing key file", code: "name the same file",
			env: func(t *testing.T, _, scratch string) []string {
				// The refusal reads no key, so the file's content does not matter.
				key := writeScratch(t, scratch, "registry.key", "not read\n")
				link := filepath.Join(scratch, "anchor.key")
				if err := os.Symlink(key, link); err != nil {
					t.Fatal(err)
				}
				return []string{"PODIUM_SIGN_KEY_PATH=" + key, "PODIUM_AUDIT_SIGNING_KEY_PATH=" + link,
					"PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS=60"}
			}},
		{name: "layer path is a regular file", code: "not a directory",
			env: func(t *testing.T, _, scratch string) []string {
				return []string{"PODIUM_LAYER_PATH=" + writeScratch(t, scratch, "registry-file", "")}
			},
			args: []string{"serve", "--standalone", "--bind", "127.0.0.1:0"}},
		{name: "missing layer path", code: "open layer path",
			env:  identity(),
			args: []string{"serve", "--standalone", "--layer-path", "/nonexistent/podium-registry", "--bind", "127.0.0.1:0"}},
		{name: "missing declared local path", code: "ingest declared layer absent from",
			env: func(t *testing.T, _, scratch string) []string {
				return []string{"PODIUM_CONFIG_FILE=" + writeScratch(t, scratch, "registry.yaml",
					"registry:\n  layers:\n    - id: absent\n      source:\n        local:\n          path: "+
						filepath.Join(scratch, "absent-layer")+"\n")}
			}},
	}
}

// Spec: §13.12 (Values the registry refuses), §6.3.2, §6.3.3, §13.10 — a
// startup refusal that the configuration alone decides is made before the
// registry binds its listener, writes the standalone default files, opens
// the metadata store, or loads or generates a signing key. Each case exits 1
// with its refusal, reports no bound address, and leaves the home without
// ~/.podium (no sync.yaml, registry.yaml, SQLite store, signing key, or audit
// log) and without the default artifact directory.
// Matrix: §6.10 (config.invalid_issuer_scheme)
// Matrix: §6.10 (config.oidc_jwt_audience_unset)
// Matrix: §6.10 (config.runtime_keys_unavailable)
func TestStartupRefusal_WritesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range refusalCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			home, scratch := t.TempDir(), t.TempDir()
			env := append([]string{
				"HOME=" + home,
				"PODIUM_IDENTITY_PROVIDER=",
				"PODIUM_PUBLIC_MODE=",
				"PODIUM_MULTI_TENANT=",
				"PODIUM_ALLOW_PUBLIC_BIND=",
				"PODIUM_CONFIG_FILE=",
				"PODIUM_SQLITE_PATH=",
				"PODIUM_AUDIT_LOG_PATH=",
				"PODIUM_RUNTIME_KEYS_PATH=",
				"PODIUM_TRACING=",
				"PODIUM_NO_AUTOSTANDALONE=",
				"PODIUM_SIGN_KEY_PATH=",
				"PODIUM_AUDIT_SIGNING_KEY_PATH=",
				"PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS=",
			}, tc.env(t, home, scratch)...)
			args := tc.args
			if args == nil {
				seed := writeRegistry(t, map[string]string{"seed/ARTIFACT.md": agentArtifact("seed")})
				args = []string{"serve", "--standalone", "--layer-path", seed, "--bind", "127.0.0.1:0"}
			}
			res := runBin(t, cmdharness.Bin(t, "podium"), "", env, nil, 60*time.Second, args...)
			out := res.Stdout + res.Stderr
			if res.Exit != 1 {
				t.Errorf("exit code = %d, want 1\noutput:\n%s", res.Exit, out)
			}
			if !strings.Contains(out, tc.code) {
				t.Errorf("output missing %q:\n%s", tc.code, out)
			}
			if listeningAddr.MatchString(out) || strings.Contains(out, "standalone: wrote") {
				t.Errorf("the refused start bound a listener or wrote a default file:\n%s", out)
			}
			for _, p := range []string{
				filepath.Join(home, ".podium", "sync.yaml"),
				filepath.Join(home, ".podium", "registry.yaml"),
				filepath.Join(home, ".podium", "standalone", "podium.db"),
				filepath.Join(home, ".podium", "standalone", "registry-signing.key"),
				filepath.Join(home, ".podium", "audit.log"),
				filepath.Join(home, ".podium"),
				filepath.Join(home, "podium-artifacts"),
			} {
				mustNotExist(t, p)
			}
			for _, p := range tc.outside {
				mustNotExist(t, filepath.Join(scratch, p))
			}
		})
	}
}
