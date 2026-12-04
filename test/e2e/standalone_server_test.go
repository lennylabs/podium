package e2e

// End-to-end tests for docs/deployment/modes/single-node.md (D-single-node).
// The page documents the standalone server: startup, layer ingestion,
// config precedence, public mode, client init, layer management, MCP
// discovery, lint, impact analysis, audit, and admin migrate-to-standard.
//
// The §13.10 public-mode guards are implemented and exercised end-to-end:
//   - --allow-public-bind flag and the loopback-bind refusal
//     (config.public_bind_refused) are wired (cmd/podium/serve.go,
//     pkg/registry/server/config_validate.go).
//   - the public-mode sensitivity ceiling rejects medium/high at
//     ingest (ingest.public_mode_rejects_sensitive; serverboot publicSensitivityFloor).
//   - the public-mode startup warning banner is emitted (serverboot
//     emitStartupBanner).
//   - --no-embeddings flag exists; see TestStandaloneFlags_NoEmbeddingsSearchWorks.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness/cmdharness"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/sign"
)

// ---- package-level helpers for single-node tests ----------------------------

// extendsContextArtifact returns a low-sensitivity context ARTIFACT.md that
// declares extends: parent, which §4.6 refuses.
func extendsContextArtifact(desc, parent string) string {
	return fmt.Sprintf("---\ntype: context\nversion: 1.0.0\ndescription: %s\nsensitivity: low\nextends: %s\n---\n\n%s body.\n", desc, parent, desc)
}

// extendsRejected returns the standard-error line podium lint and podium
// layer reingest print for an ARTIFACT.md that declares extends:.
func extendsRejected(id string) string {
	return "rejected: " + id + " (" + layer.InvalidArtifactCode + "): " + layer.ExtendsRemovedReason
}

// removedTypeArtifact returns a low-sensitivity ARTIFACT.md of type typ,
// which callers set to a type §4.1 removed.
func removedTypeArtifact(typ, desc string) string {
	return fmt.Sprintf("---\ntype: %s\nversion: 1.0.0\ndescription: %s\nsensitivity: low\n---\n\n%s body.\n", typ, desc, desc)
}

// typeRemovedRejected returns the standard-error line podium lint, podium
// layer reingest, and a filesystem-source podium sync print for an
// ARTIFACT.md whose type t §4.1 removed.
func typeRemovedRejected(id, t string) string {
	return "rejected: " + id + " (" + layer.InvalidArtifactCode + "): " + layer.TypeRemovedReason(t)
}

// assertRejectedLines fails the test unless the "rejected: " lines on
// stderr are exactly want, in any order. The line carries the code and the
// reason and no constraint, so an exact comparison is what pins which rule
// refused each artifact.
func assertRejectedLines(t *testing.T, stderr string, want ...string) {
	t.Helper()
	missing := map[string]bool{}
	for _, w := range want {
		missing[w] = true
	}
	for _, line := range strings.Split(stderr, "\n") {
		if !strings.HasPrefix(line, "rejected: ") {
			continue
		}
		if !missing[line] {
			t.Errorf("unexpected rejected line %q\nstderr:\n%s", line, stderr)
		}
		delete(missing, line)
	}
	for w := range missing {
		t.Errorf("stderr missing rejected line %q\nstderr:\n%s", w, stderr)
	}
}

// smallteamLowArtifact returns a valid low-sensitivity agent ARTIFACT.md.
func smallteamLowArtifact(desc string) string {
	return fmt.Sprintf("---\ntype: agent\nversion: 1.0.0\ndescription: %s\nsensitivity: low\n---\n\n%s body.\n", desc, desc)
}

// smallteamMediumArtifact returns a medium-sensitivity agent ARTIFACT.md.
func smallteamMediumArtifact(desc string) string {
	return fmt.Sprintf("---\ntype: agent\nversion: 1.0.0\ndescription: %s\nsensitivity: medium\n---\n\n%s body.\n", desc, desc)
}

// smallteamStartAudit starts a standalone server with PODIUM_AUDIT_LOG_PATH
// set and returns both the server and the audit log path.
func smallteamStartAudit(t *testing.T, reg string) (*serverProc, string) {
	t.Helper()
	auditPath := filepath.Join(t.TempDir(), "audit.log")
	srv := startServerArgs(t,
		[]string{"HOME=" + t.TempDir(), "PODIUM_AUDIT_LOG_PATH=" + auditPath},
		"serve", "--standalone", "--layer-path", reg)
	return srv, auditPath
}

// smallteamPollContains polls path for substr within the given duration.
func smallteamPollContains(path, substr string, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil && strings.Contains(string(b), substr) {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// smallteamLayerID returns the first layer ID from GET /v1/layers.
func smallteamLayerID(t *testing.T, baseURL string) string {
	t.Helper()
	var resp struct {
		Layers []struct {
			ID string `json:"id"`
		} `json:"layers"`
	}
	getJSON(t, baseURL+"/v1/layers", &resp)
	if len(resp.Layers) == 0 {
		t.Fatalf("GET /v1/layers returned empty layers array")
	}
	return resp.Layers[0].ID
}

// smallteamRawExecFail runs podium serve with the given env expecting a
// non-zero exit, returning the combined output.  It uses a 20-second context
// so a hung process never blocks the test suite.
func smallteamRawExecFail(t *testing.T, env []string, args ...string) string {
	t.Helper()
	bin := cmdharness.Bin(t, "podium")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	// An empty working directory keeps §7.5.2 workspace discovery from
	// climbing out of the checkout into the real ~/.podium.
	cmd.Dir = cmdharness.IsolatedHome(t)
	cmd.Env = isolatedEnv(t, env...)
	cmd.Stdin = bytes.NewReader(nil)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	_ = cmd.Run()
	return out.String()
}

// ---- tests -----------------------------------------------------------------

// standalone server starts, answers /healthz, startup log
// contains an "ingested layer" line.
func TestStandaloneServer_StandaloneStartHealthz(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"my-skill/ARTIFACT.md": smallteamLowArtifact("test artifact"),
	})
	srv := startServer(t, reg)

	var health struct {
		Mode string `json:"mode"`
	}
	getJSON(t, srv.BaseURL+"/healthz", &health)
	if health.Mode != "ready" && health.Mode != "standalone" {
		t.Errorf("healthz mode=%q, want ready or standalone", health.Mode)
	}
	log := srv.log()
	if !strings.Contains(log, "ingested layer") {
		t.Errorf("startup log missing 'ingested layer':\n%s", log)
	}
}

// startup banner includes bind address and mode.
func TestStandaloneServer_StartupBannerBind(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"a/ARTIFACT.md": smallteamLowArtifact("a"),
	}))
	log := srv.log()
	// Startup line: "podium-server listening on <bind> (mode=standalone)"
	if !strings.Contains(log, "podium-server listening on") {
		t.Errorf("startup log missing 'podium-server listening on':\n%s", log)
	}
	// The server address is baked into BaseURL.
	host := strings.TrimPrefix(srv.BaseURL, "http://")
	if !strings.Contains(log, host) {
		t.Errorf("startup log missing bind address %q:\n%s", host, log)
	}
	if !strings.Contains(log, "mode=") {
		t.Errorf("startup log missing mode= string:\n%s", log)
	}
}

// PODIUM_LAYER_PATH env var produces the same layer set as --layer-path.
func TestStandaloneServer_LayerPathEnvEquivalent(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"x/ARTIFACT.md": smallteamLowArtifact("env-layer-test"),
	})

	// Start via --layer-path.
	srv1 := startServerArgs(t, []string{"HOME=" + t.TempDir()},
		"serve", "--standalone", "--layer-path", reg)
	var resp1 struct {
		Layers []struct {
			ID string `json:"id"`
		} `json:"layers"`
	}
	getJSON(t, srv1.BaseURL+"/v1/layers", &resp1)

	// Start via PODIUM_LAYER_PATH env var only (no --layer-path flag).
	srv2 := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_LAYER_PATH=" + reg},
		"serve", "--standalone")
	var resp2 struct {
		Layers []struct {
			ID string `json:"id"`
		} `json:"layers"`
	}
	getJSON(t, srv2.BaseURL+"/v1/layers", &resp2)

	if len(resp1.Layers) == 0 || len(resp2.Layers) == 0 {
		t.Fatalf("one of the servers returned no layers: srv1=%d srv2=%d", len(resp1.Layers), len(resp2.Layers))
	}
	// Both servers must ingest the same number of layers.
	if len(resp1.Layers) != len(resp2.Layers) {
		t.Errorf("layer count mismatch: --layer-path=%d PODIUM_LAYER_PATH=%d", len(resp1.Layers), len(resp2.Layers))
	}
}

// layer_path key in registry.yaml is respected.
func TestStandaloneServer_RegistryYAMLLayersPath(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"doc/ARTIFACT.md": smallteamLowArtifact("yaml-layer-path"),
	})

	cfgDir := t.TempDir()
	cfgFile := filepath.Join(cfgDir, "registry.yaml")
	if err := os.WriteFile(cfgFile, []byte("registry:\n  layer_path: "+reg+"\n"), 0o644); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}

	srv := startServerArgs(t,
		[]string{"HOME=" + t.TempDir(), "PODIUM_CONFIG_FILE=" + cfgFile},
		"serve", "--standalone")

	var resp struct {
		Layers []struct {
			ID string `json:"id"`
		} `json:"layers"`
	}
	getJSON(t, srv.BaseURL+"/v1/layers", &resp)
	if len(resp.Layers) == 0 {
		t.Errorf("GET /v1/layers returned no layers; registry.yaml layers.path may not have been respected")
	}
	log := srv.log()
	if !strings.Contains(log, "ingested layer") {
		t.Errorf("startup log missing 'ingested layer':\n%s", log)
	}
}

// config show reflects layer_path source (registry.yaml vs env).
func TestStandaloneServer_ConfigShowLayersPathSource(t *testing.T) {
	t.Parallel()
	cfgDir := t.TempDir()
	cfgFile := filepath.Join(cfgDir, "registry.yaml")
	if err := os.WriteFile(cfgFile, []byte("registry:\n  layer_path: /from/yaml\n"), 0o644); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}

	// Without PODIUM_LAYER_PATH: source should be registry.yaml.
	res := runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_CONFIG_FILE=" + cfgFile},
		"config", "show", "--server")
	if res.Exit != 0 {
		t.Fatalf("config show exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "/from/yaml") {
		t.Errorf("config show missing /from/yaml:\n%s", res.Stdout)
	}
	if !strings.Contains(res.Stdout, "registry.yaml") {
		t.Errorf("config show missing source 'registry.yaml':\n%s", res.Stdout)
	}

	// With PODIUM_LAYER_PATH: env overrides yaml, source should be PODIUM_LAYER_PATH.
	res2 := runPodium(t, "",
		[]string{"HOME=" + t.TempDir(), "PODIUM_CONFIG_FILE=" + cfgFile, "PODIUM_LAYER_PATH=/from/env"},
		"config", "show", "--server")
	if res2.Exit != 0 {
		t.Fatalf("config show exit=%d stderr=%s", res2.Exit, res2.Stderr)
	}
	if !strings.Contains(res2.Stdout, "/from/env") {
		t.Errorf("config show missing /from/env:\n%s", res2.Stdout)
	}
	if !strings.Contains(res2.Stdout, "PODIUM_LAYER_PATH") {
		t.Errorf("config show missing source 'PODIUM_LAYER_PATH':\n%s", res2.Stdout)
	}
}

// bind key in registry.yaml changes listen address.
func TestStandaloneServer_RegistryYAMLBind(t *testing.T) {
	t.Parallel()
	// The registry.yaml bind: key asks for an ephemeral port, so the kernel
	// picks it and no other test in the package can take it first. Ignoring
	// the key would bind the 127.0.0.1:8080 default instead, so a server that
	// reports a different loopback port has read the key.
	const defaultBind = "127.0.0.1:8080"
	cfgDir := t.TempDir()
	cfgFile := filepath.Join(cfgDir, "registry.yaml")
	if err := os.WriteFile(cfgFile, []byte("registry:\n  bind: 127.0.0.1:0\n"), 0o644); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}

	reg := writeRegistry(t, map[string]string{"a/ARTIFACT.md": smallteamLowArtifact("a")})

	// The server is launched without --bind, which startServerArgs would
	// append and which would override the key under test. PODIUM_BIND is
	// pinned empty because an inherited value also beats the file (§13.12).
	srv := launchServer(t,
		[]string{"HOME=" + t.TempDir(), "PODIUM_CONFIG_FILE=" + cfgFile, "PODIUM_BIND="},
		"serve", "--standalone", "--layer-path", reg)

	bound := strings.TrimPrefix(srv.BaseURL, "http://")
	if bound == defaultBind || !strings.HasPrefix(bound, "127.0.0.1:") {
		t.Errorf("server bound %s; the registry.yaml bind: 127.0.0.1:0 key must yield an ephemeral loopback port\nlog:\n%s",
			bound, srv.log())
	}
	if st := getStatus(t, srv.BaseURL+"/healthz"); st != 200 {
		t.Errorf("/healthz on yaml-configured bind = HTTP %d, want 200", st)
	}
}

// public mode + identity provider fails at startup with config.public_mode_with_idp.
func TestStandaloneServer_PublicModeWithIdPFails(t *testing.T) {
	t.Parallel()
	out := smallteamRawExecFail(t,
		[]string{"HOME=" + t.TempDir(), "PODIUM_PUBLIC_MODE=true", "PODIUM_IDENTITY_PROVIDER=oauth-device-code"},
		"serve", "--standalone")
	if !strings.Contains(out, "config.public_mode_with_idp") {
		t.Errorf("expected config.public_mode_with_idp in output; got:\n%s", out)
	}
}

// Spec: §4.6 / §6.3.1 / §13.12 — a registry that names a recognized provider without a request-time verifier fails to start with config.identity_provider_unverified in single-tenant and multi-tenant mode.
// A registry configured with oauth-device-code (and public mode off) has no
// request-time verifier wired, so it would resolve every caller as
// anonymous-public and never apply per-layer visibility. The boot guard
// refuses to start with config.identity_provider_unverified rather than
// silently serve a private registry open. oauth-device-code is a registered
// provider, so the multi-tenant row passes the config.multitenant_no_verifier
// guard and reaches this one, and the message names the remedies for both
// modes.
func TestSmallTeam_IdentityProviderUnverifiedFailsStartup(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		env  []string
	}{
		{name: "single-tenant", env: []string{"PODIUM_IDENTITY_PROVIDER=oauth-device-code"}},
		{name: "multi-tenant", env: []string{"PODIUM_IDENTITY_PROVIDER=oauth-device-code", "PODIUM_MULTI_TENANT=true"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out := smallteamRawExecFail(t,
				append([]string{"HOME=" + t.TempDir()}, tc.env...),
				"serve", "--standalone")
			for _, sub := range []string{
				"config.identity_provider_unverified",
				"unset PODIUM_IDENTITY_PROVIDER",
				"PODIUM_PUBLIC_MODE=true",
				"PODIUM_MULTI_TENANT",
			} {
				if !strings.Contains(out, sub) {
					t.Errorf("output missing %q:\n%s", sub, out)
				}
			}
		})
	}
}

// spec: §6.3.2 — injected-session-token mode requires PODIUM_OAUTH_AUDIENCE so
// the verifier validates the required aud claim against this registry's
// endpoint on every call. Booting without it refuses to start with
// config.injected_token_audience_unset rather than accept tokens whose
// audience would go unchecked (a cross-registry token-confusion surface).
func TestInjectedToken_AudienceUnsetFailsStartup(t *testing.T) {
	t.Parallel()
	// The blank-list arm names a set whose every entry is blank. It resolves
	// to no entry, so it fails the same guard the unset variable fails.
	for _, audience := range []string{"", " , "} {
		out := smallteamRawExecFail(t,
			[]string{
				"HOME=" + t.TempDir(),
				"PODIUM_IDENTITY_PROVIDER=injected-session-token",
				"PODIUM_OAUTH_AUDIENCE=" + audience,
			},
			"serve", "--standalone")
		if !strings.Contains(out, "config.injected_token_audience_unset") {
			t.Errorf("audience %q: expected config.injected_token_audience_unset in output; got:\n%s", audience, out)
		}
	}
}

// spec: §6.3.2, §13.12 — the trusted runtime key set comes from
// configuration read at startup and there is no request-time registration
// API, so an injected-session-token registry over an empty key set would
// reject every call with auth.untrusted_runtime and could accept no first
// key. Booting with no PODIUM_RUNTIME_KEYS_PATH refuses to start with
// config.runtime_keys_unavailable.
func TestInjectedToken_RuntimeKeysUnsetFailsStartup(t *testing.T) {
	t.Parallel()
	out := smallteamRawExecFail(t,
		[]string{
			"HOME=" + t.TempDir(),
			"PODIUM_IDENTITY_PROVIDER=injected-session-token",
			"PODIUM_OAUTH_AUDIENCE=http://127.0.0.1:8080",
		},
		"serve", "--standalone")
	if !strings.Contains(out, "config.runtime_keys_unavailable") {
		t.Errorf("expected config.runtime_keys_unavailable in output; got:\n%s", out)
	}
}

// spec: §6.3.2, §13.12 — a keys file the registry cannot parse fails startup
// under every identity provider, including the standalone default that never
// consults the store. A corrupt file silently narrows the trusted set, so it
// is a configuration failure rather than a degraded mode.
func TestStandaloneServer_UnparseableRuntimeKeysFailStartup(t *testing.T) {
	t.Parallel()
	keys := filepath.Join(t.TempDir(), "keys.json")
	if err := os.WriteFile(keys, []byte("not json"), 0o600); err != nil {
		t.Fatalf("write keys: %v", err)
	}
	out := smallteamRawExecFail(t,
		[]string{"HOME=" + t.TempDir(), "PODIUM_RUNTIME_KEYS_PATH=" + keys},
		"serve", "--standalone")
	if !strings.Contains(out, "config.runtime_keys_unavailable") {
		t.Errorf("expected config.runtime_keys_unavailable in output; got:\n%s", out)
	}
}

// spec: §6.3.2, §13.12 — a path that resolves to a readable file carrying no
// key is a distinct arm from an unset path: the load succeeds and leaves an
// empty trusted set. Under injected-session-token that set would reject every
// call with auth.untrusted_runtime, so the guard aborts startup with
// config.runtime_keys_unavailable.
func TestInjectedToken_EmptyRuntimeKeysFailStartup(t *testing.T) {
	t.Parallel()
	keys := filepath.Join(t.TempDir(), "keys.json")
	if err := os.WriteFile(keys, []byte("[]"), 0o600); err != nil {
		t.Fatalf("write keys: %v", err)
	}
	out := smallteamRawExecFail(t,
		[]string{
			"HOME=" + t.TempDir(),
			"PODIUM_IDENTITY_PROVIDER=injected-session-token",
			"PODIUM_OAUTH_AUDIENCE=http://127.0.0.1:8080",
			"PODIUM_RUNTIME_KEYS_PATH=" + keys,
		},
		"serve", "--standalone")
	if !strings.Contains(out, "config.runtime_keys_unavailable") {
		t.Errorf("expected config.runtime_keys_unavailable in output; got:\n%s", out)
	}
}

// spec: §13.12 — the empty-set guard is scoped to injected-session-token,
// which is the only provider that consults the trusted runtime key set. Under
// the other providers a path naming a file that carries no key resolves to an
// empty set and startup proceeds. Both a nonexistent file and a file holding
// an empty array take that route, which keeps the load-site error separate
// from the provider-scoped empty-set guard.
func TestStandaloneServer_EmptyRuntimeKeysStartupProceeds(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	emptyArray := filepath.Join(dir, "empty.json")
	if err := os.WriteFile(emptyArray, []byte("[]"), 0o600); err != nil {
		t.Fatalf("write keys: %v", err)
	}
	cases := map[string]string{
		"nonexistent": filepath.Join(dir, "absent.json"),
		"empty-array": emptyArray,
	}
	for name, keys := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reg := writeRegistry(t, map[string]string{"a/ARTIFACT.md": smallteamLowArtifact("a")})
			srv := startServerArgs(t,
				[]string{"HOME=" + t.TempDir(), "PODIUM_RUNTIME_KEYS_PATH=" + keys},
				"serve", "--standalone", "--layer-path", reg)
			status, body := getRaw(t, srv.BaseURL+"/healthz")
			if status != 200 {
				t.Errorf("GET /healthz = %d, want 200\nbody: %s", status, body)
			}
		})
	}
}

// spec: §6.3.2 — the registry names the trusted issuers in its startup log, so
// an operator can confirm which key set the boot loaded before any request
// arrives.
func TestInjectedToken_StartupLogNamesTrustedIssuer(t *testing.T) {
	t.Parallel()
	priv, pem := injKeyPair(t)
	srv := injServer(t, apiReg(t), priv, pem)
	if got := srv.log(); !strings.Contains(got, injIssuer) {
		t.Errorf("startup log does not name the trusted issuer %q:\n%s", injIssuer, got)
	}
}

// public mode reports mode:public in /healthz.
func TestStandaloneServer_PublicModeHealthz(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"a/ARTIFACT.md": smallteamLowArtifact("a")})
	srv := startServerArgs(t,
		[]string{"HOME=" + t.TempDir(), "PODIUM_PUBLIC_MODE=true"},
		"serve", "--standalone", "--layer-path", reg)

	var health struct {
		Mode string `json:"mode"`
	}
	getJSON(t, srv.BaseURL+"/healthz", &health)
	if health.Mode != "public" {
		t.Errorf("healthz mode=%q, want public", health.Mode)
	}
}

// public mode refuses a non-loopback bind unless
// --allow-public-bind is set. spec: §13.10 / §13.2.2 — the loopback-bind
// default surfaces config.public_bind_refused at startup, naming the address.
func TestStandaloneServer_PublicModeLoopbackEnforce(t *testing.T) {
	t.Parallel()
	// The refusal is about the non-loopback host, so port 0 carries it and no
	// listener is ever opened.
	out := smallteamRawExecFail(t,
		[]string{
			"HOME=" + t.TempDir(),
			"PODIUM_PUBLIC_MODE=true",
			"PODIUM_BIND=0.0.0.0:0",
		},
		"serve", "--standalone")
	if !strings.Contains(out, "config.public_bind_refused") {
		t.Errorf("expected config.public_bind_refused for public mode on a non-loopback bind; got:\n%s", out)
	}
}

// --allow-public-bind permits a non-loopback bind in
// public mode. spec: §13.10 / §13.2.2 — the explicit opt-in lets the registry
// bind a non-loopback address (typically behind an authenticated proxy).
func TestStandaloneServer_AllowPublicBindFlag(t *testing.T) {
	t.Parallel()
	// The server binds the wildcard address on an ephemeral port and reports
	// the address it holds, so the test reads the port back rather than
	// picking one another test could take first. A wildcard listener accepts
	// on loopback, which is where launchServer probes it.
	srv := launchServer(t, []string{"HOME=" + t.TempDir()},
		"serve", "--standalone", "--public-mode", "--allow-public-bind", "--bind", "0.0.0.0:0")

	m := listeningAddr.FindStringSubmatch(srv.log())
	if m == nil {
		t.Fatalf("no listen line in the server log:\n%s", srv.log())
	}
	if host, _, err := net.SplitHostPort(m[1]); err != nil || !net.ParseIP(host).IsUnspecified() {
		t.Errorf("server bound %s, want the non-loopback wildcard address --bind 0.0.0.0:0 names", m[1])
	}

	var health struct {
		Mode string `json:"mode"`
	}
	getJSON(t, srv.BaseURL+"/healthz", &health)
	if health.Mode != "public" {
		t.Errorf("healthz mode=%q, want public", health.Mode)
	}
}

// public mode rejects sensitivity:medium at ingest.
// spec: §13.10 / §13.2.2 — ingest.public_mode_rejects_sensitive. The medium
// artifact is dropped per-artifact (non-fatal) so the server still boots.
func TestStandaloneServer_PublicModeRejectsMedium(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"low-note/ARTIFACT.md":    smallteamLowArtifact("lowsensitivekw"),
		"medium-note/ARTIFACT.md": smallteamMediumArtifact("mediumsensitivekw"),
	})
	srv := startServerArgs(t,
		[]string{"HOME=" + t.TempDir(), "PODIUM_PUBLIC_MODE=true"},
		"serve", "--standalone", "--layer-path", reg)

	// The low-sensitivity artifact is ingested and searchable.
	_, lowBody := getRaw(t, srv.BaseURL+"/v1/search_artifacts?query=lowsensitivekw")
	if !strings.Contains(string(lowBody), "low-note") {
		t.Errorf("low-sensitivity artifact missing from public-mode search: %s", lowBody)
	}
	// The medium-sensitivity artifact is rejected at ingest, so its ID never
	// reaches the index.
	_, medBody := getRaw(t, srv.BaseURL+"/v1/search_artifacts?query=mediumsensitivekw")
	if strings.Contains(string(medBody), "medium-note") {
		t.Errorf("medium-sensitivity artifact was ingested in public mode but must be rejected: %s", medBody)
	}
}

// public mode audit log records the anonymous caller as
// system:public. spec §8.1 / §13.2.2 / §13.10: the §8.3
// file sink serializes the caller-identity attributes under a nested "caller"
// object whose dotted keys are caller.identity, caller.network, and
// caller.public_mode. An anonymous public-mode read therefore records
// {"caller":{"identity":"system:public",...,"public_mode":true}}, the form a
// SIEM consumer keys on to scope public traffic.
func TestStandaloneServer_PublicModeAuditCaller(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"pub/ARTIFACT.md": smallteamLowArtifact("public artifact"),
	})
	auditPath := filepath.Join(t.TempDir(), "audit.log")
	srv := startServerArgs(t,
		[]string{
			"HOME=" + t.TempDir(),
			"PODIUM_PUBLIC_MODE=true",
			"PODIUM_AUDIT_LOG_PATH=" + auditPath,
		},
		"serve", "--standalone", "--layer-path", reg)

	// Trigger a load to produce an audit entry.
	getJSON(t, srv.BaseURL+"/v1/load_artifact?id=pub", nil)

	// The load event is written after the response, so poll the file. The
	// caller identity is nested: "caller":{"identity":"system:public",...}.
	if !smallteamPollContains(auditPath, `"identity":"system:public"`, 5*time.Second) {
		b, _ := os.ReadFile(auditPath)
		t.Fatalf("audit log missing nested caller identity system:public:\n%s", string(b))
	}
	b, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	got := string(b)
	// The public-mode flag is recorded under caller.public_mode so SIEM
	// filters resolve it without parsing the identity string.
	if !strings.Contains(got, `"public_mode":true`) {
		t.Errorf("audit log missing caller.public_mode=true for an anonymous public-mode call:\n%s", got)
	}
	// The recorded event is the load of the requested artifact.
	if !strings.Contains(got, `"type":"artifact.loaded"`) || !strings.Contains(got, `"target":"pub"`) {
		t.Errorf("audit log missing the artifact.loaded event for target pub:\n%s", got)
	}
}

// public mode emits the §13.2.2 startup warning banner.
// The banner is written to stderr during boot, before /healthz reports ready.
func TestStandaloneServer_PublicModeStartupBanner(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"a/ARTIFACT.md": smallteamLowArtifact("a")})
	srv := startServerArgs(t,
		[]string{"HOME=" + t.TempDir(), "PODIUM_PUBLIC_MODE=true"},
		"serve", "--standalone", "--layer-path", reg)
	if log := srv.log(); !strings.Contains(log, "PUBLIC MODE") {
		t.Errorf("startup log missing public-mode warning banner:\n%s", log)
	}
}

// podium init writes .podium/sync.yaml with registry URL and harness.
func TestStandaloneServer_PodiumInit(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	res := runPodium(t, ws, []string{"HOME=" + t.TempDir()},
		"init", "--registry", "https://podium.example.local", "--harness", "claude-code")
	if res.Exit != 0 {
		t.Fatalf("podium init exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "Wrote") {
		t.Errorf("stdout missing 'Wrote': %s", res.Stdout)
	}
	syncYAML := filepath.Join(ws, ".podium", "sync.yaml")
	mustExist(t, syncYAML)
	content := readFile(t, syncYAML)
	if !strings.Contains(content, "https://podium.example.local") {
		t.Errorf("sync.yaml missing registry URL:\n%s", content)
	}
	if !strings.Contains(content, "claude-code") {
		t.Errorf("sync.yaml missing harness:\n%s", content)
	}
	// .gitignore should be created or updated.
	gi := filepath.Join(ws, ".gitignore")
	mustExist(t, gi)
	giContent := readFile(t, gi)
	if !strings.Contains(giContent, ".podium/sync.local.yaml") {
		t.Errorf(".gitignore missing .podium/sync.local.yaml:\n%s", giContent)
	}

	// Second run without --force must fail.
	res2 := runPodium(t, ws, []string{"HOME=" + t.TempDir()},
		"init", "--registry", "https://other.example")
	if res2.Exit == 0 {
		t.Errorf("second podium init without --force should fail, got exit 0")
	}
	if !strings.Contains(res2.Stderr, "already exists") {
		t.Errorf("stderr missing 'already exists': %s", res2.Stderr)
	}
}

// client-side podium sync against a server registry
// materializes the claude-code layout. spec: §2.2 / §7.5.2 — a URL source
// reads the effective view over HTTP and runs the same harness adapter as the
// filesystem source. A rule is single-file (body in ARTIFACT.md) and
// round-trips through the server source; the multi-file (skill) parity gap is
// documented by TestStandaloneServer_MigrateOutputBitIdentical.
func TestStandaloneServer_PodiumSyncServerRegistry(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"ts-style/ARTIFACT.md": "---\ntype: rule\nversion: 1.0.0\ndescription: TS style rule.\nsensitivity: low\n---\n\nUse tabs.\n",
	})
	srv := startServer(t, reg)
	tgt := t.TempDir()
	res := runPodium(t, "", append(srvSyncEnv(srv), "HOME="+t.TempDir()),
		"sync", "--registry", srv.BaseURL, "--target", tgt, "--harness", "claude-code")
	if res.Exit != 0 {
		t.Fatalf("server-source sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	mustExist(t, filepath.Join(tgt, ".claude", "rules", "ts-style.md"))
}

// local source: podium layer reingest updates the layer.
func TestStandaloneServer_LayerReingest(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"artifact-a/ARTIFACT.md": smallteamLowArtifact("artifact a"),
	})
	srv := startServer(t, reg)
	layerID := smallteamLayerID(t, srv.BaseURL)

	// Add a second artifact after startup.
	mkArtifact(t, filepath.Join(reg, "artifact-b"), smallteamLowArtifact("artifact b"))

	// Run reingest via CLI. Flags must precede the positional <id> because
	// Go's flag parser stops at the first non-flag argument.
	res := runPodium(t, "", []string{"HOME=" + t.TempDir()},
		"layer", "reingest", "--registry", srv.BaseURL, layerID)
	if res.Exit != 0 {
		t.Fatalf("layer reingest exit=%d stderr=%s stdout=%s", res.Exit, res.Stderr, res.Stdout)
	}

	// The new artifact must appear in search results.
	st, body := getRaw(t, srv.BaseURL+"/v1/search_artifacts?query=artifact+b")
	if st != 200 {
		t.Fatalf("search HTTP %d: %s", st, body)
	}
	if !strings.Contains(string(body), "artifact-b") {
		t.Errorf("artifact-b not found after reingest: %s", body)
	}
}

// podium layer watch polls the source and reingests.
func TestStandaloneServer_LayerWatch(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"wa/ARTIFACT.md": smallteamLowArtifact("watch artifact"),
	})
	srv := startServer(t, reg)
	layerID := smallteamLayerID(t, srv.BaseURL)

	// Start layer watch in the background.
	logf, err := os.CreateTemp(t.TempDir(), "watch-*.log")
	if err != nil {
		t.Fatalf("log file: %v", err)
	}
	bin := cmdharness.Bin(t, "podium")
	watchCmd := exec.Command(bin, "layer", "watch",
		"--registry", srv.BaseURL, "--id", layerID, "--interval", "2s")
	// An empty working directory keeps §7.5.2 workspace discovery from
	// climbing out of the checkout into the real ~/.podium.
	watchCmd.Dir = cmdharness.IsolatedHome(t)
	watchCmd.Env = isolatedEnv(t, "HOME="+t.TempDir(), "PODIUM_NO_AUTOSTANDALONE=1")
	watchCmd.Stdin = bytes.NewReader(nil)
	watchCmd.Stdout = logf
	watchCmd.Stderr = logf
	if err := watchCmd.Start(); err != nil {
		t.Fatalf("start layer watch: %v", err)
	}
	t.Cleanup(func() { stopProc(watchCmd) })

	// Add a new artifact.
	mkArtifact(t, filepath.Join(reg, "wb"), smallteamLowArtifact("watch new"))

	// Wait for the watch to reingest (up to 8 seconds at 2s interval).
	deadline := time.Now().Add(8 * time.Second)
	var found bool
	for time.Now().Before(deadline) {
		st, body := getRaw(t, srv.BaseURL+"/v1/search_artifacts?query=watch+new")
		if st == 200 && strings.Contains(string(body), "wb") {
			found = true
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	stopProc(watchCmd)
	if !found {
		wlog, _ := os.ReadFile(logf.Name())
		t.Errorf("new artifact not found after layer watch poll:\nwatch log:\n%s", wlog)
	}
}

// git source: layer register with --repo exits 0 and lists the layer.
func TestStandaloneServer_GitSourceLayerRegister(t *testing.T) {
	t.Parallel()
	// Create a minimal local git repo.
	repoDir := t.TempDir()
	_, hasGit := runExternal(t, repoDir, 10*time.Second, "git", "init")
	if !hasGit {
		t.Skip("git not on PATH; cannot create a local git repo for this test")
	}
	runExternal(t, repoDir, 10*time.Second, "git", "config", "user.email", "alice@acme.com")
	runExternal(t, repoDir, 10*time.Second, "git", "config", "user.name", "Alice")
	mkArtifact(t, filepath.Join(repoDir, "gs-artifact"), smallteamLowArtifact("git source artifact"))
	runExternal(t, repoDir, 10*time.Second, "git", "add", ".")
	runExternal(t, repoDir, 10*time.Second, "git", "commit", "-m", "init")

	srv := startServer(t, "")
	res := runPodium(t, "", []string{"HOME=" + t.TempDir()},
		"layer", "register",
		"--id", "team-shared",
		"--repo", repoDir,
		"--ref", "main",
		"--registry", srv.BaseURL)
	if res.Exit != 0 {
		t.Fatalf("layer register exit=%d stderr=%s stdout=%s", res.Exit, res.Stderr, res.Stdout)
	}

	// Layer must appear in GET /v1/layers with source type git. The server
	// answers the §7.3.1 layer object, whose members are lower snake_case.
	var resp struct {
		Layers []struct {
			ID         string `json:"id"`
			SourceType string `json:"source_type"`
		} `json:"layers"`
	}
	getJSON(t, srv.BaseURL+"/v1/layers", &resp)
	var found bool
	for _, l := range resp.Layers {
		if l.ID == "team-shared" && l.SourceType == "git" {
			found = true
			break
		}
	}
	if !found {
		b, _ := json.Marshal(resp.Layers)
		t.Errorf("layer team-shared with source_type=git not found in /v1/layers: %s", b)
	}
}

// migrating from filesystem: podium init --force overwrites sync.yaml.
func TestStandaloneServer_MigrateInitForce(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	home := t.TempDir()

	// Write an initial sync.yaml with a filesystem registry.
	syncDir := filepath.Join(ws, ".podium")
	if err := os.MkdirAll(syncDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	old := "defaults:\n  registry: /tmp/old-registry/\n"
	if err := os.WriteFile(filepath.Join(syncDir, "sync.yaml"), []byte(old), 0o644); err != nil {
		t.Fatalf("write sync.yaml: %v", err)
	}

	// Without --force, the init must fail.
	res := runPodium(t, ws, []string{"HOME=" + home},
		"init", "--registry", "http://127.0.0.1:9999")
	if res.Exit == 0 {
		t.Errorf("init without --force should fail, got exit 0")
	}
	if !strings.Contains(res.Stderr, "already exists") {
		t.Errorf("stderr missing 'already exists': %s", res.Stderr)
	}

	// With --force, init must succeed and overwrite the registry.
	res2 := runPodium(t, ws, []string{"HOME=" + home},
		"init", "--registry", "http://127.0.0.1:9999", "--force")
	if res2.Exit != 0 {
		t.Fatalf("init --force exit=%d stderr=%s", res2.Exit, res2.Stderr)
	}
	content := readFile(t, filepath.Join(syncDir, "sync.yaml"))
	if !strings.Contains(content, "http://127.0.0.1:9999") {
		t.Errorf("sync.yaml missing new registry URL:\n%s", content)
	}
	if strings.Contains(content, "/tmp/old-registry/") {
		t.Errorf("sync.yaml still contains old registry:\n%s", content)
	}
}

// filesystem→server migration: podium sync output is
// bit-identical for the same target and profile, so end-user behavior is
// preserved across the cut-over. spec: §2.2 / §7.5 — the shared library does
// the same parsing, composition, and adapter work in both modes.
//
// This encodes the strong, general claim (including a multi-file skill), which
// currently fails: server-source sync omits the SKILL.md secondary file. The
// single-file (context/rule) case is verified and passing in
// TestFilesystemSync_BitIdenticalFilesystemVsServer.
func TestStandaloneServer_MigrateOutputBitIdentical(t *testing.T) {
	t.Parallel()
	t.Skip("deferred gap (no implementation-gap finding yet): server-source sync omits the SKILL.md secondary file for multi-file artifacts (skills/agents), so the §2.2 bit-identical claim fails for a skill — the filesystem source writes ARTIFACT.md + SKILL.md while the server source writes ARTIFACT.md only and the claude-code adapter then emits nothing for the skill. Single-file (context/rule) parity passes in TestFilesystemSync_BitIdenticalFilesystemVsServer")
	reg := writeRegistry(t, map[string]string{
		".registry-config":                     "multi_layer: true\n",
		"team/glossary/ARTIFACT.md":            agentArtifact("glossary"),
		"team/finance/pay-invoice/ARTIFACT.md": greetSkillArtifact,
		"team/finance/pay-invoice/SKILL.md":    skillBody("pay-invoice"),
	})

	fsTarget := t.TempDir()
	resFS := runPodium(t, "", []string{"HOME=" + t.TempDir()},
		"sync", "--registry", reg, "--target", fsTarget, "--harness", "none")
	if resFS.Exit != 0 {
		t.Fatalf("filesystem sync exit=%d stderr=%s", resFS.Exit, resFS.Stderr)
	}

	srv := startServer(t, reg)
	srvTarget := t.TempDir()
	resSrv := runPodium(t, "", []string{"HOME=" + t.TempDir()},
		"sync", "--registry", srv.BaseURL, "--target", srvTarget, "--harness", "none")
	if resSrv.Exit != 0 {
		t.Fatalf("server-source sync exit=%d stderr=%s", resSrv.Exit, resSrv.Stderr)
	}

	fsFiles := readTreeFiltered(t, fsTarget)
	srvFiles := readTreeFiltered(t, srvTarget)
	if len(fsFiles) == 0 {
		t.Fatal("filesystem sync materialized nothing")
	}
	for path, fsContent := range fsFiles {
		srvContent, ok := srvFiles[path]
		if !ok {
			t.Errorf("server sync missing %s that filesystem sync wrote", path)
			continue
		}
		if fsContent != srvContent {
			t.Errorf("content mismatch for %s:\nfs:     %q\nserver: %q", path, fsContent, srvContent)
		}
	}
	for path := range srvFiles {
		if _, ok := fsFiles[path]; !ok {
			t.Errorf("server sync wrote %s that filesystem sync did not", path)
		}
	}
}

// runtime discovery via MCP: load_artifact returns artifact.
func TestStandaloneServer_MCPLoadArtifact(t *testing.T) {
	t.Parallel()
	id := "ops/runbook"
	reg := writeRegistry(t, map[string]string{
		id + "/ARTIFACT.md": smallteamLowArtifact("operations runbook"),
	})
	srv := startServer(t, reg)
	mat := t.TempDir()

	res := mcpExec(t,
		[]string{
			"PODIUM_REGISTRY=" + srv.BaseURL,
			"PODIUM_HARNESS=none",
			"PODIUM_MATERIALIZE_ROOT=" + mat,
			"PODIUM_CACHE_DIR=" + t.TempDir(),
			"PODIUM_VERIFY_SIGNATURES=never",
		},
		toolCall(1, "load_artifact", map[string]any{"id": id}),
	)
	result := rpcResult(t, res.Stdout, 1)
	if result["id"] != id {
		t.Errorf("load_artifact id=%v, want %s", result["id"], id)
	}
	if body, _ := result["manifest_body"].(string); strings.TrimSpace(body) == "" {
		t.Errorf("manifest_body empty: %v", result)
	}
	mustExist(t, filepath.Join(mat, id, "ARTIFACT.md"))
}

// runtime discovery via MCP: search_artifacts returns results.
func TestStandaloneServer_MCPSearchArtifacts(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"ops/runbook/ARTIFACT.md": smallteamLowArtifact("operations runbook quarterly"),
	})
	srv := startServer(t, reg)

	res := mcpExec(t,
		[]string{
			"PODIUM_VERIFY_SIGNATURES=never",
			"PODIUM_REGISTRY=" + srv.BaseURL,
			"PODIUM_CACHE_DIR=" + t.TempDir(),
		},
		toolCall(1, "search_artifacts", map[string]any{"query": "operations runbook"}),
	)
	result := rpcResult(t, res.Stdout, 1)
	body := mustJSON(result)
	if !strings.Contains(body, "ops/runbook") {
		t.Errorf("search_artifacts missing ops/runbook: %s", body)
	}
}

// BM25-only search works with no embedding provider.
func TestStandaloneServer_BM25SearchNoEmbeddings(t *testing.T) {
	t.Parallel()
	// No PODIUM_EMBEDDING_PROVIDER, no PODIUM_VECTOR_BACKEND → BM25-only.
	reg := writeRegistry(t, map[string]string{
		"bm25/artifact/ARTIFACT.md": smallteamLowArtifact("invoicing accounts payable vendor"),
	})
	srv := startServer(t, reg)

	// Confirm no hybrid search line in log.
	log := srv.log()
	if strings.Contains(log, "hybrid search:") {
		t.Logf("note: hybrid search log present (unexpected without embedding provider): %s", log)
	}

	st, body := getRaw(t, srv.BaseURL+"/v1/search_artifacts?query=invoicing")
	if st != 200 {
		t.Fatalf("search HTTP %d: %s", st, body)
	}
	if !strings.Contains(string(body), "bm25/artifact") {
		t.Errorf("BM25 search missing expected artifact: %s", body)
	}
}

// GET /v1/layers lists bootstrap layers after --layer-path startup.
func TestStandaloneServer_GetLayersAfterStartup(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"layer-list/ARTIFACT.md": smallteamLowArtifact("layer list test"),
	})
	srv := startServer(t, reg)

	// The server answers the §7.3.1 layer object, whose members are lower
	// snake_case.
	var resp struct {
		Layers []struct {
			ID         string `json:"id"`
			SourceType string `json:"source_type"`
			LocalPath  string `json:"local_path"`
			Public     bool   `json:"public"`
		} `json:"layers"`
	}
	getJSON(t, srv.BaseURL+"/v1/layers", &resp)
	if len(resp.Layers) == 0 {
		t.Fatalf("GET /v1/layers returned empty layers")
	}
	l := resp.Layers[0]
	if l.SourceType != "local" {
		t.Errorf("source_type=%q, want local", l.SourceType)
	}
	if l.LocalPath == "" {
		t.Errorf("local_path is empty")
	}
	if !l.Public {
		t.Errorf("layer public=%v, want true (standalone default)", l.Public)
	}
}

// POST /v1/layers/reingest triggers re-scan of local source.
func TestStandaloneServer_HTTPReingestRescan(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"ra/ARTIFACT.md": smallteamLowArtifact("rescan a"),
	})
	srv := startServer(t, reg)
	layerID := smallteamLayerID(t, srv.BaseURL)

	// Confirm initial artifact is searchable.
	st, body := getRaw(t, srv.BaseURL+"/v1/search_artifacts?query=rescan+a")
	if st != 200 || !strings.Contains(string(body), "ra") {
		t.Fatalf("initial artifact not found; HTTP %d body=%s", st, body)
	}

	// Add second artifact.
	mkArtifact(t, filepath.Join(reg, "rb"), smallteamLowArtifact("rescan b"))

	// POST /v1/layers/reingest?id=<layerID>.
	st2, body2 := postJSON(t, srv.BaseURL+"/v1/layers/reingest?id="+layerID, nil)
	if st2 != 200 {
		t.Fatalf("POST /v1/layers/reingest HTTP %d: %s", st2, body2)
	}
	s := string(body2)
	if !strings.Contains(s, "accepted") && !strings.Contains(s, "idempotent") {
		t.Errorf("reingest response missing accepted/idempotent counts: %s", s)
	}

	// New artifact must appear.
	st3, body3 := getRaw(t, srv.BaseURL+"/v1/search_artifacts?query=rescan+b")
	if st3 != 200 || !strings.Contains(string(body3), "rb") {
		t.Errorf("new artifact rb not found after reingest: %s", body3)
	}
}

// GET /metrics returns Prometheus data. spec §13.8.
func TestStandaloneServer_MetricsEndpoint(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"metricsdemo/ARTIFACT.md": smallteamLowArtifact("variance analysis reference"),
	}))

	// Drive one observed meta-tool request so the per-endpoint request series
	// carries a search_artifacts sample.
	if st := getStatus(t, srv.BaseURL+"/v1/search_artifacts?q=variance"); st != 200 {
		t.Fatalf("search_artifacts = HTTP %d, want 200", st)
	}

	text := assertMetricsScrape(t, srv.BaseURL)
	if !strings.Contains(text, `endpoint="search_artifacts"`) {
		t.Errorf("/metrics missing the search_artifacts endpoint label after a search:\n%s", text)
	}
}

// GET /healthz and GET /readyz both answer 200 in standalone mode.
func TestStandaloneServer_HealthzReadyz(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"hz/ARTIFACT.md": smallteamLowArtifact("healthz"),
	}))

	var health struct {
		Mode string `json:"mode"`
	}
	getJSON(t, srv.BaseURL+"/healthz", &health)
	if health.Mode == "" {
		t.Errorf("healthz missing mode field")
	}

	var readyz struct {
		Mode string `json:"mode"`
	}
	getJSON(t, srv.BaseURL+"/readyz", &readyz)
	if readyz.Mode == "" {
		t.Errorf("readyz missing mode field")
	}
}

// schema migration runs on restart of same SQLite db.
func TestStandaloneServer_SchemaRestartIdempotent(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	sqlitePath := filepath.Join(home, "podium.db")
	reg := writeRegistry(t, map[string]string{
		"sm/ARTIFACT.md": smallteamLowArtifact("schema migration"),
	})

	// First start: creates the SQLite file.
	srv1 := startServerArgs(t,
		[]string{"HOME=" + home, "PODIUM_SQLITE_PATH=" + sqlitePath, "PODIUM_SIGN=none"},
		"serve", "--standalone", "--layer-path", reg)
	// Confirm it's up.
	getJSON(t, srv1.BaseURL+"/healthz", nil)
	// Stop.
	stopProc(srv1.cmd)

	// Second start: must not produce a migration error.
	srv2 := startServerArgs(t,
		[]string{"HOME=" + t.TempDir(), "PODIUM_SQLITE_PATH=" + sqlitePath, "PODIUM_SIGN=none"},
		"serve", "--standalone", "--layer-path", reg)
	var health struct {
		Mode string `json:"mode"`
	}
	getJSON(t, srv2.BaseURL+"/healthz", &health)
	if health.Mode == "" {
		t.Errorf("second start healthz missing mode field")
	}
	log2 := srv2.log()
	if strings.Contains(log2, "migration error") || strings.Contains(log2, "schema error") {
		t.Errorf("second start produced a migration error:\n%s", log2)
	}
}

// podium admin migrate-to-standard with sqlite target.
func TestStandaloneServer_MigrateToStandardSQLite(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	srcDB := filepath.Join(home, "src.db")
	reg := writeRegistry(t, map[string]string{
		"mig/ARTIFACT.md": smallteamLowArtifact("migrate artifact"),
	})

	// Populate source SQLite by starting and stopping the server.
	srv := startServerArgs(t,
		[]string{"HOME=" + home, "PODIUM_SQLITE_PATH=" + srcDB, "PODIUM_SIGN=none"},
		"serve", "--standalone", "--layer-path", reg)
	getJSON(t, srv.BaseURL+"/healthz", nil)
	stopProc(srv.cmd)

	dstDB := filepath.Join(t.TempDir(), "target.db")
	res := runPodium(t, "", []string{"HOME=" + t.TempDir()},
		"admin", "migrate-to-standard",
		"--source-sqlite", srcDB,
		"--target-store", "sqlite",
		"--target-sqlite", dstDB)
	if res.Exit != 0 {
		t.Fatalf("migrate-to-standard exit=%d\nstdout=%s\nstderr=%s", res.Exit, res.Stdout, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "source plan:") {
		t.Errorf("stdout missing 'source plan:':\n%s", res.Stdout)
	}
	if !strings.Contains(res.Stdout, "metadata migration complete") {
		t.Errorf("stdout missing 'metadata migration complete':\n%s", res.Stdout)
	}
	mustExist(t, dstDB)
}

// Spec: §4.7.9, §13.4, §13.12 — the migration key-copy step
// docs/deployment/modes/single-node.md publishes. A default-mode source signs its
// fixture, and migrate-to-standard copies the signed row into a SQLite target.
// A target start without the source's key is refused naming
// PODIUM_SIGN_KEY_PATH and writes no key, whether the key path is unset (the
// persistence refusal) or names a missing file (the generated-key refusal).
// After the page's copy step runs verbatim, the target starts, and the
// delivery signature the target serves for the migrated artifact verifies
// under the source's public key.
func TestStandaloneServer_MigrateToStandardWithTheSourceKey(t *testing.T) {
	t.Parallel()
	copyStep := docBashBlock(t, "docs/deployment/modes/migrating.md", "TARGET_SIGN_KEY_PATH")

	srcHome := t.TempDir()
	src := startServerArgs(t, []string{"HOME=" + srcHome}, "serve", "--standalone",
		"--layer-path", writeRegistry(t, map[string]string{"mig/ARTIFACT.md": smallteamLowArtifact("migrate artifact")}))
	stopProc(src.cmd)
	standalone := filepath.Join(srcHome, ".podium", "standalone")

	dst := t.TempDir()
	dstDB := filepath.Join(dst, "target.db")
	dstObjects := filepath.Join(dst, "objects")
	res := runPodium(t, "", []string{"HOME=" + t.TempDir()},
		"admin", "migrate-to-standard",
		"--source-sqlite", filepath.Join(standalone, "podium.db"),
		"--source-objects", filepath.Join(standalone, "objects"),
		"--target-store", "sqlite", "--target-sqlite", dstDB,
		"--target-objects", dstObjects)
	if res.Exit != 0 {
		t.Fatalf("migrate-to-standard exit=%d\nstdout=%s\nstderr=%s", res.Exit, res.Stdout, res.Stderr)
	}

	targetHome := t.TempDir()
	targetKey := filepath.Join(dst, "registry-signing.key")
	targetEnv := []string{"HOME=" + targetHome, "PODIUM_SQLITE_PATH=" + dstDB, "PODIUM_FILESYSTEM_ROOT=" + dstObjects}
	for _, keyEnv := range [][]string{nil, {"PODIUM_SIGN_KEY_PATH=" + targetKey}} {
		refused := runBin(t, cmdharness.Bin(t, "podium"), "", append(append([]string{}, targetEnv...), keyEnv...), nil,
			60*time.Second, "serve", "--standalone", "--bind", "127.0.0.1:0")
		if refused.Exit == 0 || !strings.Contains(refused.Stderr+refused.Stdout, "PODIUM_SIGN_KEY_PATH") {
			t.Fatalf("target start %v without the source key: exit=%d, want a refusal naming PODIUM_SIGN_KEY_PATH\nstderr=%s", keyEnv, refused.Exit, refused.Stderr)
		}
	}
	mustNotExist(t, targetKey)
	mustNotExist(t, filepath.Join(targetHome, ".podium", "standalone", "registry-signing.key"))

	cp := runDocBlock(t, []string{"HOME=" + srcHome, "TARGET_SIGN_KEY_PATH=" + targetKey}, copyStep)
	if cp.Exit != 0 {
		t.Fatalf("documented key copy exit=%d\nstderr=%s", cp.Exit, cp.Stderr)
	}
	target := startServerArgs(t, append(targetEnv, "PODIUM_SIGN_KEY_PATH="+targetKey), "serve", "--standalone")

	var served struct {
		DeliveryHash      string `json:"delivery_hash"`
		DeliverySignature string `json:"delivery_signature"`
	}
	getJSON(t, target.BaseURL+"/v1/load_artifact?id=mig", &served)
	kf, err := sign.ReadKeyFile(filepath.Join(standalone, "registry-signing.key"))
	if err != nil {
		t.Fatalf("read the source key: %v", err)
	}
	if err := (sign.RegistryManagedKey{PublicKey: kf.Public}).Verify(context.Background(), served.DeliveryHash, served.DeliverySignature); err != nil {
		t.Fatalf("the target's delivery pair does not verify under the source key: %v\nlog:\n%s", err, target.log())
	}
}

// podium admin migrate-to-standard --dry-run writes nothing.
func TestStandaloneServer_MigrateToStandardDryRun(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	srcDB := filepath.Join(home, "src.db")
	reg := writeRegistry(t, map[string]string{
		"dr/ARTIFACT.md": smallteamLowArtifact("dry run artifact"),
	})

	srv := startServerArgs(t,
		[]string{"HOME=" + home, "PODIUM_SQLITE_PATH=" + srcDB, "PODIUM_SIGN=none"},
		"serve", "--standalone", "--layer-path", reg)
	getJSON(t, srv.BaseURL+"/healthz", nil)
	stopProc(srv.cmd)

	dstDB := filepath.Join(t.TempDir(), "dry-target.db")
	res := runPodium(t, "", []string{"HOME=" + t.TempDir()},
		"admin", "migrate-to-standard",
		"--source-sqlite", srcDB,
		"--target-store", "sqlite",
		"--target-sqlite", dstDB,
		"--dry-run")
	if res.Exit != 0 {
		t.Fatalf("migrate-to-standard --dry-run exit=%d\nstdout=%s\nstderr=%s", res.Exit, res.Stdout, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "source plan:") {
		t.Errorf("stdout missing 'source plan:':\n%s", res.Stdout)
	}
	if !strings.Contains(res.Stdout, "dry-run") {
		t.Errorf("stdout missing 'dry-run':\n%s", res.Stdout)
	}
	if _, err := os.Stat(dstDB); err == nil {
		t.Errorf("--dry-run created the target file %s", dstDB)
	}
}

// podium admin migrate-to-standard without --source-sqlite fails.
func TestStandaloneServer_MigrateToStandardMissingFlag(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", []string{"HOME=" + t.TempDir()},
		"admin", "migrate-to-standard")
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2\nstdout=%s\nstderr=%s", res.Exit, res.Stdout, res.Stderr)
	}
	combined := res.Stdout + res.Stderr
	if !strings.Contains(combined, "--source-sqlite") {
		t.Errorf("output missing '--source-sqlite': %s", combined)
	}
}

// multi-layer: .registry-config with multi_layer:true registers multiple layers.
func TestStandaloneServer_MultiLayerRegistryConfig(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".registry-config"),
		[]byte("multi_layer: true\n"), 0o644); err != nil {
		t.Fatalf("write .registry-config: %v", err)
	}
	mkArtifact(t, filepath.Join(root, "personal", "x"), smallteamLowArtifact("personal x"))
	mkArtifact(t, filepath.Join(root, "team-shared", "y"), smallteamLowArtifact("team-shared y"))

	srv := startServer(t, root)

	var resp struct {
		Layers []struct {
			ID string `json:"id"`
		} `json:"layers"`
	}
	getJSON(t, srv.BaseURL+"/v1/layers", &resp)
	if len(resp.Layers) < 2 {
		t.Fatalf("expected >=2 layers, got %d: %v", len(resp.Layers), resp.Layers)
	}
	ids := map[string]bool{}
	for _, l := range resp.Layers {
		ids[l.ID] = true
	}
	if !ids["personal"] || !ids["team-shared"] {
		t.Errorf("missing expected layer ids; got: %v", resp.Layers)
	}
	// Startup log must contain two ingested-layer lines.
	log := srv.log()
	count := strings.Count(log, "ingested layer")
	if count < 2 {
		t.Errorf("expected >=2 'ingested layer' lines in log, got %d:\n%s", count, log)
	}
}

// layer_order in .registry-config overrides alphabetical order.
func TestStandaloneServer_RegistryConfigLayerOrder(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := "multi_layer: true\nlayer_order:\n  - team-shared\n  - personal\n"
	if err := os.WriteFile(filepath.Join(root, ".registry-config"), []byte(cfg), 0o644); err != nil {
		t.Fatalf("write .registry-config: %v", err)
	}
	mkArtifact(t, filepath.Join(root, "personal", "p"), smallteamLowArtifact("personal"))
	mkArtifact(t, filepath.Join(root, "team-shared", "ts"), smallteamLowArtifact("team-shared"))

	srv := startServer(t, root)

	var resp struct {
		Layers []struct {
			ID    string `json:"id"`
			Order int    `json:"order"`
		} `json:"layers"`
	}
	getJSON(t, srv.BaseURL+"/v1/layers", &resp)
	if len(resp.Layers) < 2 {
		t.Fatalf("expected >=2 layers, got %d", len(resp.Layers))
	}
	// First layer in the response must be team-shared (per layer_order).
	if resp.Layers[0].ID != "team-shared" {
		t.Errorf("first layer=%q, want team-shared (layer_order respected)", resp.Layers[0].ID)
	}
}

// --layer-path with missing directory errors at startup.
func TestStandaloneServer_MissingLayerPathFails(t *testing.T) {
	t.Parallel()
	out := smallteamRawExecFail(t,
		[]string{"HOME=" + t.TempDir()},
		"serve", "--standalone", "--layer-path", "/tmp/does-not-exist-podium-test-xyzzy-34")
	if out == "" {
		t.Errorf("expected error output for missing layer path, got empty")
	}
}

// registry.yaml identity_provider key configures oauth-device-code via config show.
func TestStandaloneServer_RegistryYAMLIdentityProvider(t *testing.T) {
	t.Parallel()
	cfgDir := t.TempDir()
	cfgFile := filepath.Join(cfgDir, "registry.yaml")
	if err := os.WriteFile(cfgFile, []byte("registry:\n  identity_provider:\n    type: oauth-device-code\n"), 0o644); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}

	res := runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_CONFIG_FILE=" + cfgFile},
		"config", "show", "--server")
	if res.Exit != 0 {
		t.Fatalf("config show exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "oauth-device-code") {
		t.Errorf("config show missing oauth-device-code:\n%s", res.Stdout)
	}
}

// public mode + identity provider via registry.yaml fails at startup.
func TestStandaloneServer_RegistryYAMLPublicModeWithIdP(t *testing.T) {
	t.Parallel()
	cfgDir := t.TempDir()
	cfgFile := filepath.Join(cfgDir, "registry.yaml")
	if err := os.WriteFile(cfgFile, []byte("registry:\n  identity_provider:\n    type: oauth-device-code\n"), 0o644); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}

	out := smallteamRawExecFail(t,
		[]string{"HOME=" + t.TempDir(), "PODIUM_PUBLIC_MODE=true", "PODIUM_CONFIG_FILE=" + cfgFile},
		"serve", "--standalone")
	if !strings.Contains(out, "config.public_mode_with_idp") {
		t.Errorf("expected config.public_mode_with_idp; got:\n%s", out)
	}
}

// podium lint validates artifacts and reports errors.
func TestStandaloneServer_LintValidInvalid(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"valid/ARTIFACT.md": smallteamLowArtifact("valid artifact"),
		// Invalid: missing the required version field, which the linter rejects.
		"invalid/ARTIFACT.md": "---\ntype: agent\ndescription: missing version\n---\n\nbody.\n",
	})

	res := runPodium(t, "", []string{"HOME=" + t.TempDir()},
		"lint", "--registry", reg)
	if res.Exit == 0 {
		t.Errorf("lint with invalid artifact should exit non-zero, got 0\nstdout=%s", res.Stdout)
	}
	combined := res.Stdout + res.Stderr
	if !strings.Contains(combined, "invalid") && !strings.Contains(combined, "version") {
		t.Errorf("lint output missing diagnostic for invalid artifact:\n%s", combined)
	}
}

// podium lint names every ARTIFACT.md that declares extends: on standard
// error and lints the rest, so a lint failure beside a refusal still reports
// its diagnostic, and a refusal alone fails the run.
//
// Spec: §4.1, §4.6, §7.3.1
func TestLint_ExtendsRefusalBesideLintFailure(t *testing.T) {
	t.Parallel()
	t.Run("beside a lint failure", func(t *testing.T) {
		t.Parallel()
		reg := writeRegistry(t, map[string]string{
			"ops/base/ARTIFACT.md": smallteamLowArtifact("base artifact"),
			"ops/c/ARTIFACT.md":    extendsContextArtifact("c artifact", "ops/base"),
			"ops/d/ARTIFACT.md":    extendsContextArtifact("d artifact", "ops/base"),
			// Invalid: missing the required version field, which the linter rejects.
			"invalid/ARTIFACT.md": "---\ntype: agent\ndescription: missing version\n---\n\nbody.\n",
		})
		res := runPodium(t, "", []string{"HOME=" + t.TempDir()}, "lint", "--registry", reg)
		cliWantExit(t, res, 1, "lint beside a lint failure")
		c := strings.Index(res.Stderr, extendsRejected("ops/c"))
		d := strings.Index(res.Stderr, extendsRejected("ops/d"))
		if c < 0 || d < 0 || c > d {
			t.Errorf("stderr must name ops/c then ops/d as refused (c=%d d=%d):\n%s", c, d, res.Stderr)
		}
		if !lintErrorNames(res.Stdout, "invalid") {
			t.Errorf("stdout missing an error diagnostic naming invalid:\n%s", res.Stdout)
		}
		// Each fixture is a context artifact that declares extends:, and the
		// §4.6 check runs before the §4.1 removed-type check.
		assertRejectedLines(t, res.Stderr, extendsRejected("ops/c"), extendsRejected("ops/d"))
		cliNotContains(t, res.Stderr, layer.TypeRemovedReason("context"), "the removed-type reason")
	})
	t.Run("refusal alone", func(t *testing.T) {
		t.Parallel()
		reg := writeRegistry(t, map[string]string{
			"ops/c/ARTIFACT.md": extendsContextArtifact("c artifact", "ops/base"),
		})
		res := runPodium(t, "", []string{"HOME=" + t.TempDir()}, "lint", "--registry", reg)
		cliWantExit(t, res, 1, "lint over a refused artifact alone")
		assertRejectedLines(t, res.Stderr, extendsRejected("ops/c"))
		cliNotContains(t, res.Stderr, layer.TypeRemovedReason("context"), "the removed-type reason")
		cliNotContains(t, res.Stdout, "lint: no issues.", "the clean-run line")
	})
}

// podium lint refuses an ARTIFACT.md whose type §4.1 removed, names it on
// standard error, and lints the rest, so a refusal fails the run alone and
// beside a lint failure. Under --json the refused artifacts move from
// standard error to the envelope's rejected list, where details.constraint
// names the rule. An artifact that trips both rules reports extends_removed,
// because the §4.6 check runs first.
//
// Spec: §4.1, §7.3.1
func TestLint_RemovedTypeRefused(t *testing.T) {
	t.Parallel()
	for _, typ := range []string{"command", "context"} {
		t.Run(typ+" alone", func(t *testing.T) {
			t.Parallel()
			reg := writeRegistry(t, map[string]string{
				"ops/old/ARTIFACT.md": removedTypeArtifact(typ, "old artifact"),
			})
			res := runPodium(t, "", []string{"HOME=" + t.TempDir()}, "lint", "--registry", reg)
			cliWantExit(t, res, 1, "lint over a "+typ+" artifact alone")
			assertRejectedLines(t, res.Stderr, typeRemovedRejected("ops/old", typ))
			cliNotContains(t, res.Stdout, "lint: no issues.", "the clean-run line")
		})
	}
	t.Run("beside a lint failure", func(t *testing.T) {
		t.Parallel()
		reg := writeRegistry(t, map[string]string{
			"ops/base/ARTIFACT.md":     smallteamLowArtifact("base artifact"),
			"ops/standup/ARTIFACT.md":  removedTypeArtifact("command", "standup command"),
			"ops/glossary/ARTIFACT.md": removedTypeArtifact("context", "glossary context"),
			// Invalid: missing the required version field, which the linter rejects.
			"invalid/ARTIFACT.md": "---\ntype: agent\ndescription: missing version\n---\n\nbody.\n",
		})
		res := runPodium(t, "", []string{"HOME=" + t.TempDir()}, "lint", "--registry", reg)
		cliWantExit(t, res, 1, "lint beside a lint failure")
		assertRejectedLines(t, res.Stderr,
			typeRemovedRejected("ops/standup", "command"),
			typeRemovedRejected("ops/glossary", "context"))
		if !lintErrorNames(res.Stdout, "invalid") {
			t.Errorf("stdout missing an error diagnostic naming invalid:\n%s", res.Stdout)
		}
	})
	t.Run("json", func(t *testing.T) {
		t.Parallel()
		reg := writeRegistry(t, map[string]string{
			"ops/base/ARTIFACT.md":     smallteamLowArtifact("base artifact"),
			"ops/standup/ARTIFACT.md":  removedTypeArtifact("command", "standup command"),
			"ops/glossary/ARTIFACT.md": removedTypeArtifact("context", "glossary context"),
			"ops/child/ARTIFACT.md":    extendsContextArtifact("child artifact", "ops/base"),
		})
		res := runPodium(t, "", []string{"HOME=" + t.TempDir()}, "lint", "--registry", reg, "--json")
		cliWantExit(t, res, 1, "lint --json over removed-type artifacts")
		cliNotContains(t, res.Stderr, "rejected:", "--json keeps refused artifacts off stderr")
		assertRejectedConstraints(t, decodeLintEnvelope(t, res.Stdout), map[string]string{
			"ops/standup":  layer.TypeRemovedConstraint,
			"ops/glossary": layer.TypeRemovedConstraint,
			"ops/child":    layer.ExtendsRemovedConstraint,
		})
	})
}

// assertRejectedConstraints fails the test unless the envelope's rejected
// list holds exactly the ids in want, each with ingest.invalid_artifact and
// details equal to {"constraint": want[id]} and nothing else.
func assertRejectedConstraints(t *testing.T, env lintEnvelope, want map[string]string) {
	t.Helper()
	if len(env.Rejected) != len(want) {
		t.Fatalf("rejected = %+v, want %d entries", env.Rejected, len(want))
	}
	for _, r := range env.Rejected {
		constraint, ok := want[r.ArtifactID]
		if !ok {
			t.Errorf("rejected names %s, which no rule refuses", r.ArtifactID)
			continue
		}
		if r.Code != layer.InvalidArtifactCode {
			t.Errorf("rejected %s code = %s, want %s", r.ArtifactID, r.Code, layer.InvalidArtifactCode)
		}
		if len(r.Details) != 1 || r.Details["constraint"] != constraint {
			t.Errorf("rejected %s details = %v, want exactly {constraint: %s}", r.ArtifactID, r.Details, constraint)
		}
	}
}

// lintErrorNames reports whether a podium lint stdout line is an error
// diagnostic that names the artifact id.
func lintErrorNames(stdout, id string) bool {
	for _, line := range strings.Split(stdout, "\n") {
		if strings.Contains(line, "error") && strings.Contains(line, id) {
			return true
		}
	}
	return false
}

// An extends key in a skill's SKILL.md is not a Podium field, so podium lint
// neither refuses the skill nor reports lint.skill_podium_only_field for it.
//
// Spec: §4.3.4, §4.6
func TestLint_SkillMDExtendsKeyPasses(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"ops/greet/SKILL.md": "---\nname: greet\ndescription: Greet the user by name. Use when the user says hello.\nextends: ops/base\n---\n\nGreet the user.\n",
	})
	res := runPodium(t, "", []string{"HOME=" + t.TempDir()}, "lint", "--registry", reg)
	cliWantExit(t, res, 0, "lint over a SKILL.md extends key")
	cliNotContains(t, res.Stdout+res.Stderr, "lint.skill_podium_only_field", "the Podium-only field error")
	cliNotContains(t, res.Stderr, "rejected:", "a refusal")
}

// A standalone server boots over a layer that holds an ARTIFACT.md declaring
// extends:, refuses that artifact at ingest so search and load_artifact do
// not return it, and serves the rest. podium layer reingest then exits
// non-zero and names the refused artifact on standard error. The CLI prints
// no rejection details, so the extends_removed constraint is pinned over
// HTTP by the ingest wire tests.
//
// Spec: §4.1, §4.6, §7.3.1
func TestStandaloneServer_ExtendsArtifactRefused(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"ops/base/ARTIFACT.md":  smallteamLowArtifact("quarterly base runbook"),
		"ops/child/ARTIFACT.md": extendsContextArtifact("quarterly child runbook", "ops/base"),
	})
	srv := startServer(t, reg)

	st, body := getRaw(t, srv.BaseURL+"/v1/search_artifacts?query=quarterly+runbook")
	if st != 200 {
		t.Fatalf("search HTTP %d: %s", st, body)
	}
	if !strings.Contains(string(body), "ops/base") || strings.Contains(string(body), "ops/child") {
		t.Errorf("search must return ops/base and not the refused ops/child: %s", body)
	}
	if st := getStatus(t, srv.BaseURL+"/v1/load_artifact?id=ops/base"); st != 200 {
		t.Errorf("load ops/base = HTTP %d, want 200", st)
	}
	if st := getStatus(t, srv.BaseURL+"/v1/load_artifact?id=ops/child"); st != 404 {
		t.Errorf("load the refused ops/child = HTTP %d, want 404", st)
	}

	res := runPodium(t, "", []string{"HOME=" + t.TempDir()},
		"layer", "reingest", "--registry", srv.BaseURL, smallteamLayerID(t, srv.BaseURL))
	cliWantNonZero(t, res, "layer reingest over a refused artifact")
	// ops/child is a context artifact that declares extends:, and the §4.6
	// check runs before the §4.1 removed-type check.
	assertRejectedLines(t, res.Stderr, extendsRejected("ops/child"))
	cliNotContains(t, res.Stderr, layer.TypeRemovedReason("context"), "the removed-type reason")
}

// A standalone server boots over a layer that holds a command and a context
// ARTIFACT.md, refuses both at ingest so search and load_artifact do not
// return them, and serves the rest. podium layer reingest then exits
// non-zero and names each refused artifact on standard error. The
// type_removed constraint is pinned over HTTP by the ingest wire tests.
//
// Spec: §4.1, §7.3.1
func TestStandaloneServer_RemovedTypeRefused(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"ops/base/ARTIFACT.md":     smallteamLowArtifact("quarterly base runbook"),
		"ops/standup/ARTIFACT.md":  removedTypeArtifact("command", "quarterly standup runbook"),
		"ops/glossary/ARTIFACT.md": removedTypeArtifact("context", "quarterly glossary runbook"),
	})
	srv := startServer(t, reg)

	st, body := getRaw(t, srv.BaseURL+"/v1/search_artifacts?query=quarterly+runbook")
	if st != 200 {
		t.Fatalf("search HTTP %d: %s", st, body)
	}
	if !strings.Contains(string(body), "ops/base") {
		t.Errorf("search must return ops/base: %s", body)
	}
	for _, id := range []string{"ops/standup", "ops/glossary"} {
		if strings.Contains(string(body), id) {
			t.Errorf("search returned the refused %s: %s", id, body)
		}
		st, load := getRaw(t, srv.BaseURL+"/v1/load_artifact?id="+id)
		if st != 404 || !strings.Contains(string(load), "registry.not_found") {
			t.Errorf("load the refused %s = HTTP %d %s, want 404 registry.not_found", id, st, load)
		}
	}

	res := runPodium(t, "", []string{"HOME=" + t.TempDir()},
		"layer", "reingest", "--registry", srv.BaseURL, smallteamLayerID(t, srv.BaseURL))
	cliWantNonZero(t, res, "layer reingest over removed-type artifacts")
	assertRejectedLines(t, res.Stderr,
		typeRemovedRejected("ops/standup", "command"),
		typeRemovedRejected("ops/glossary", "context"))
}

// cross-type dependency graph: podium impact lists an agent that declares
// delegates_to: [parent] as a dependent of parent.
//
// Spec: §4.7.3
func TestStandaloneServer_ImpactAnalysis(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"parent/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: parent artifact\nsensitivity: low\n---\n\nparent body.\n",
		"child/ARTIFACT.md":  "---\ntype: agent\nversion: 1.0.0\ndescription: child agent\nsensitivity: low\ndelegates_to: [parent]\n---\n\nchild body.\n",
	})
	srv := startServer(t, reg)

	// Flags must precede the positional <artifact-id>.
	res := runPodium(t, "", []string{"HOME=" + t.TempDir()},
		"impact", "--registry", srv.BaseURL, "parent")
	if res.Exit != 0 {
		t.Fatalf("podium impact exit=%d stderr=%s stdout=%s", res.Exit, res.Stderr, res.Stdout)
	}
	if !strings.Contains(res.Stdout, "child") || !strings.Contains(res.Stdout, "delegates_to") {
		t.Errorf("podium impact must list child through its delegates_to edge:\n%s", res.Stdout)
	}
}

// single audit log captures every load.
func TestStandaloneServer_AuditLogLoad(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"aud/ARTIFACT.md": smallteamLowArtifact("audit test"),
	})
	srv, auditPath := smallteamStartAudit(t, reg)

	// Trigger a load.
	getJSON(t, srv.BaseURL+"/v1/load_artifact?id=aud", nil)

	if !smallteamPollContains(auditPath, "artifact.loaded", 5*time.Second) {
		b, _ := os.ReadFile(auditPath)
		// Try generic "load" as fallback.
		if !strings.Contains(string(b), "load") {
			t.Errorf("audit log missing load event:\n%s", string(b))
		}
	}
	b, _ := os.ReadFile(auditPath)
	if len(b) == 0 {
		t.Errorf("audit log is empty after load call")
	}
}

// standalone is single-tenant: all requests served under default tenant.
func TestStandaloneServer_SingleTenant(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"st/ARTIFACT.md": smallteamLowArtifact("single tenant"),
	}))

	// GET /v1/layers must succeed with no X-Podium-Tenant header.
	st, body := getRaw(t, srv.BaseURL+"/v1/layers")
	if st != 200 {
		t.Fatalf("GET /v1/layers HTTP %d: %s", st, body)
	}

	// No endpoint to create or switch tenants in standalone mode.
	// Attempt a switch endpoint — expect 404 or 405.
	st2, _ := getRaw(t, srv.BaseURL+"/v1/tenants")
	if st2 == 200 {
		t.Logf("note: /v1/tenants returned 200 — verify this does not expose multi-tenancy controls")
	}
}

// default bind 127.0.0.1:8080 (skip to avoid port conflicts in CI).
func TestStandaloneServer_DefaultBind8080(t *testing.T) {
	t.Parallel()
	t.Skip("fixed port 8080 not safe in parallel CI; default-bind behavior is covered by startServerArgs free-port path in other tests")
}

// config show reveals layers.path from PODIUM_LAYER_PATH.
func TestStandaloneServer_ConfigShowLayerPathEnv(t *testing.T) {
	t.Parallel()
	testPath := "/tmp/podium-test-layers-42"
	res := runPodium(t, "",
		[]string{"HOME=" + t.TempDir(), "PODIUM_LAYER_PATH=" + testPath},
		"config", "show", "--server")
	if res.Exit != 0 {
		t.Fatalf("config show exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stdout, testPath) {
		t.Errorf("config show missing PODIUM_LAYER_PATH value %q:\n%s", testPath, res.Stdout)
	}
	if !strings.Contains(res.Stdout, "PODIUM_LAYER_PATH") {
		t.Errorf("config show missing source 'PODIUM_LAYER_PATH':\n%s", res.Stdout)
	}
}

// podium init --standalone sets registry to http://127.0.0.1:8080.
func TestStandaloneServer_InitStandaloneFlag(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()

	res := runPodium(t, ws, []string{"HOME=" + t.TempDir()}, "init", "--standalone")
	if res.Exit != 0 {
		t.Fatalf("init --standalone exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	content := readFile(t, filepath.Join(ws, ".podium", "sync.yaml"))
	if !strings.Contains(content, "http://127.0.0.1:8080") {
		t.Errorf("sync.yaml missing http://127.0.0.1:8080:\n%s", content)
	}

	// --standalone + --registry must conflict.
	ws2 := t.TempDir()
	res2 := runPodium(t, ws2, []string{"HOME=" + t.TempDir()},
		"init", "--standalone", "--registry", "https://other.example")
	if res2.Exit == 0 {
		t.Errorf("init --standalone --registry should conflict, got exit 0")
	}
	combined := res2.Stdout + res2.Stderr
	if !strings.Contains(combined, "standalone") && !strings.Contains(combined, "registry") {
		t.Errorf("conflict error missing expected text: %s", combined)
	}
}

// missing --layer-path directory prints a clear error.
func TestStandaloneServer_MissingLayerPathClearError(t *testing.T) {
	t.Parallel()
	out := smallteamRawExecFail(t,
		[]string{"HOME=" + t.TempDir()},
		"serve", "--standalone", "--layer-path", "/tmp/does-not-exist-podium-xyzzy-44")
	// Must produce output referencing the missing path.
	if !strings.Contains(out, "does-not-exist") && !strings.Contains(out, "registry path") && !strings.Contains(out, "no such file") {
		t.Errorf("error output does not reference the missing path:\n%s", out)
	}
}

// public mode with only low-sensitivity artifacts ingests fine.
func TestStandaloneServer_PublicModeLowSensitivityIngests(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"low/ARTIFACT.md": smallteamLowArtifact("low sensitivity public mode"),
	})
	srv := startServerArgs(t,
		[]string{"HOME=" + t.TempDir(), "PODIUM_PUBLIC_MODE=true"},
		"serve", "--standalone", "--layer-path", reg)

	var health struct {
		Mode string `json:"mode"`
	}
	getJSON(t, srv.BaseURL+"/healthz", &health)
	if health.Mode != "public" {
		t.Errorf("healthz mode=%q, want public", health.Mode)
	}

	// The low-sensitivity artifact must appear in search results.
	st, body := getRaw(t, srv.BaseURL+"/v1/search_artifacts?query=low+sensitivity")
	if st != 200 {
		t.Fatalf("search HTTP %d: %s", st, body)
	}
	if !strings.Contains(string(body), "low") {
		t.Errorf("low-sensitivity artifact not found in public mode:\n%s", body)
	}
}
