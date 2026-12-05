package e2e

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness/cmdharness"
)

// ipvServe runs `podium serve --standalone` over a seed layer with env and the
// extra arguments, waits for it to exit, and returns its combined output and
// exit code. Each environment sets PODIUM_IDENTITY_PROVIDER, PODIUM_PUBLIC_MODE,
// PODIUM_MULTI_TENANT, and PODIUM_ALLOW_PUBLIC_BIND explicitly, because
// mergeEnv inherits the test process environment and an inherited value would
// change which refusal the boot reaches.
func ipvServe(t *testing.T, env []string, args ...string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	reg := writeRegistry(t, map[string]string{"seed/ARTIFACT.md": agentArtifact("seed")})
	argv := append([]string{"serve", "--standalone", "--layer-path", reg}, args...)
	cmd := exec.CommandContext(ctx, cmdharness.Bin(t, "podium"), argv...)
	// An empty working directory keeps §7.5.2 workspace discovery from
	// climbing out of the checkout into the real ~/.podium.
	cmd.Dir = cmdharness.IsolatedHome(t)
	cmd.Env = isolatedEnv(t, env...)
	cmd.Stdin = bytes.NewReader(nil)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return out.String(), 0
	case errors.As(err, &exitErr):
		return out.String(), exitErr.ExitCode()
	default:
		t.Fatalf("run podium serve: %v\noutput:\n%s", err, out.String())
		return "", -1
	}
}

// ipvEnv returns a hermetic identity environment with HOME set and
// PODIUM_IDENTITY_PROVIDER set to provider.
func ipvEnv(t *testing.T, provider string, extra ...string) []string {
	t.Helper()
	return append([]string{
		"HOME=" + t.TempDir(),
		"PODIUM_IDENTITY_PROVIDER=" + provider,
		"PODIUM_PUBLIC_MODE=",
		"PODIUM_MULTI_TENANT=",
		"PODIUM_ALLOW_PUBLIC_BIND=",
	}, extra...)
}

// Spec: §6.3 / §13.10 (External authentication) / §13.12 — a
// PODIUM_IDENTITY_PROVIDER value that names no provider the registry
// recognizes, and is neither external nor none, stops the registry at startup
// with config.identity_provider_unverified and exit code 1. The refusal names
// the value, the providers the registry verifies, and external, and it is
// reported ahead of the bind and multi-tenant checks the misread value would
// otherwise reach. The registry binds no listener.
func TestIdentityProviderValue_UnknownValueRefusesStartup(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		value string
		extra []string
		args  []string
	}{
		{name: "typo of a verified provider", value: "oidc-jwy"},
		{name: "free-form label", value: "oidc"},
		{name: "non-loopback bind", value: "oidc-jwy", args: []string{"--bind", "0.0.0.0:0"}},
		{name: "multi-tenant", value: "oidc-jwy", extra: []string{"PODIUM_MULTI_TENANT=true"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, code := ipvServe(t, ipvEnv(t, tc.value, tc.extra...), tc.args...)
			if code != 1 {
				t.Errorf("exit code = %d, want 1\noutput:\n%s", code, out)
			}
			for _, want := range []string{
				"config.identity_provider_unverified",
				`PODIUM_IDENTITY_PROVIDER="` + tc.value + `"`,
				"injected-session-token", "oidc-jwt", "trusted-headers",
				"PODIUM_IDENTITY_PROVIDER=external",
			} {
				if !strings.Contains(out, want) {
					t.Errorf("output missing %q:\n%s", want, out)
				}
			}
			if listeningAddr.MatchString(out) {
				t.Errorf("the refused start bound a listener:\n%s", out)
			}
		})
	}
}

// Spec: §13.12, §6.3, §6.3.1, §6.3.2, §6.3.3, §13.10 — identity_provider.type
// and public_mode in registry.yaml are read under the same rules as
// PODIUM_IDENTITY_PROVIDER and PODIUM_PUBLIC_MODE, and each startup refusal a
// file value causes names the file key it came from, as `podium config show
// --server` reports its source, rather than the variable, which holds no
// value: an unrecognized type and an unverified provider
// (config.identity_provider_unverified), external and public mode on a
// multi-tenant registry (config.multitenant_no_verifier), oidc-jwt without an
// https issuer (config.invalid_issuer_scheme, which names the issuer's file key
// when the file set it), oidc-jwt without an audience
// (config.oidc_jwt_audience_unset), injected-session-token without
// an audience (config.injected_token_audience_unset), and external on a
// non-loopback bind (config.public_bind_refused).
func TestIdentityProviderValue_FileValueRefusalsNameTheFileKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		yaml        string
		code        string
		multiTenant string
		args        []string
		want        []string
		notWant     string
	}{
		{name: "unknown type", yaml: "  identity_provider:\n    type: trusted-header\n", code: "config.identity_provider_unverified",
			want: []string{`registry.yaml:identity_provider.type="trusted-header"`, "identity_provider.type to external"}, notWant: "PODIUM_IDENTITY_PROVIDER"},
		{name: "unverified provider", yaml: "  identity_provider:\n    type: oauth-device-code\n", code: "config.identity_provider_unverified",
			want: []string{`registry.yaml:identity_provider.type="oauth-device-code"`, "unset registry.yaml:identity_provider.type"}, notWant: "PODIUM_IDENTITY_PROVIDER"},
		{name: "external multi-tenant", yaml: "  identity_provider:\n    type: external\n", code: "config.multitenant_no_verifier", multiTenant: "true",
			want: []string{`registry.yaml:identity_provider.type="external"`, "set registry.yaml:identity_provider.type to one of"}, notWant: "PODIUM_IDENTITY_PROVIDER"},
		{name: "oidc-jwt without an issuer", yaml: "  identity_provider:\n    type: oidc-jwt\n", code: "config.invalid_issuer_scheme",
			want: []string{"registry.yaml:identity_provider.type=oidc-jwt requires"}, notWant: "PODIUM_IDENTITY_PROVIDER"},
		{name: "oidc-jwt with an http issuer from the file", yaml: "  identity_provider:\n    type: oidc-jwt\n    issuer: http://idp.acme.com\n", code: "config.invalid_issuer_scheme",
			want: []string{"registry.yaml:identity_provider.type=oidc-jwt requires registry.yaml:identity_provider.issuer to be an https URL", `got "http://idp.acme.com"`}, notWant: "PODIUM_OAUTH_ISSUER"},
		{name: "oidc-jwt without an audience", yaml: "  identity_provider:\n    type: oidc-jwt\n    issuer: https://idp.acme.com\n", code: "config.oidc_jwt_audience_unset",
			want: []string{"registry.yaml:identity_provider.type=oidc-jwt requires PODIUM_OAUTH_AUDIENCE or registry.yaml:identity_provider.audience"}, notWant: "PODIUM_IDENTITY_PROVIDER"},
		{name: "injected-session-token without an audience", yaml: "  identity_provider:\n    type: injected-session-token\n", code: "config.injected_token_audience_unset",
			want: []string{"registry.yaml:identity_provider.type=injected-session-token requires PODIUM_OAUTH_AUDIENCE or registry.yaml:identity_provider.audience"}, notWant: "PODIUM_IDENTITY_PROVIDER"},
		{name: "external on a public bind", yaml: "  identity_provider:\n    type: external\n", code: "config.public_bind_refused", args: []string{"--bind", "0.0.0.0:0"},
			want: []string{"registry.yaml:identity_provider.type=external verifies no caller"}, notWant: "PODIUM_IDENTITY_PROVIDER"},
		{name: "public mode multi-tenant", yaml: "  public_mode: true\n", code: "config.multitenant_no_verifier", multiTenant: "true",
			want: []string{"public mode (registry.yaml:public_mode) verifies no caller", "unset registry.yaml:public_mode"}, notWant: "PODIUM_PUBLIC_MODE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			cfgPath := filepath.Join(home, "registry.yaml")
			if err := os.WriteFile(cfgPath, []byte("registry:\n"+tc.yaml), 0o644); err != nil {
				t.Fatalf("write registry.yaml: %v", err)
			}
			env := []string{
				"HOME=" + home,
				"PODIUM_CONFIG_FILE=" + cfgPath,
				"PODIUM_IDENTITY_PROVIDER=",
				"PODIUM_PUBLIC_MODE=",
				"PODIUM_OAUTH_ISSUER=",
				"PODIUM_OAUTH_AUDIENCE=",
				"PODIUM_ALLOW_PUBLIC_BIND=",
				"PODIUM_MULTI_TENANT=" + tc.multiTenant,
			}
			out, code := ipvServe(t, env, tc.args...)
			if code != 1 {
				t.Errorf("exit code = %d, want 1\noutput:\n%s", code, out)
			}
			for _, w := range append([]string{tc.code}, tc.want...) {
				if !strings.Contains(out, w) {
					t.Errorf("output missing %q:\n%s", w, out)
				}
			}
			if strings.Contains(out, tc.notWant) {
				t.Errorf("the refusal names %s for a value registry.yaml set:\n%s", tc.notWant, out)
			}
		})
	}
}

// Spec: §4.6 (No-identity bypass) / §13.10 (External authentication) — a
// registry started with PODIUM_IDENTITY_PROVIDER=external on a loopback bind
// starts, wires no request-time verifier, and resolves every caller as
// anonymous-public, so an anonymous caller loads an artifact from a layer whose
// declared visibility names a group.
func TestIdentityProviderValue_ExternalStartsWithVisibilityBypassed(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	engRoot := writeRegistry(t, map[string]string{"secret/ARTIFACT.md": agentArtifact("engineering secret")})
	cfg := "" +
		"registry:\n" +
		"  layers:\n" +
		"    - id: eng-layer\n" +
		"      source:\n" +
		"        local:\n" +
		"          path: " + engRoot + "\n" +
		"      visibility:\n" +
		"        groups: [engineering]\n"
	cfgPath := filepath.Join(home, "registry.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}
	srv := startServerArgs(t, []string{
		"HOME=" + home,
		"PODIUM_CONFIG_FILE=" + cfgPath,
		"PODIUM_INGEST_OFFLINE=true",
		"PODIUM_IDENTITY_PROVIDER=external",
		"PODIUM_PUBLIC_MODE=",
		"PODIUM_MULTI_TENANT=",
	}, "serve", "--standalone")

	if st, body := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id=secret", nil); st != 200 {
		t.Errorf("anonymous load of the group-gated artifact = %d, want 200\nbody: %s\nlog:\n%s", st, body, srv.log())
	}
	var health struct {
		Mode string `json:"mode"`
	}
	getJSON(t, srv.BaseURL+"/healthz", &health)
	if health.Mode == "public" {
		t.Errorf("healthz mode = %q, want a non-public registry", health.Mode)
	}
}

// Spec: §13.10 (External authentication) — external verifies no caller, so a
// non-loopback bind is refused at startup with config.public_bind_refused and
// exit code 1, naming the value and the address, and --allow-public-bind lets
// the registry bind there.
func TestIdentityProviderValue_ExternalNonLoopbackBind(t *testing.T) {
	t.Parallel()
	out, code := ipvServe(t, ipvEnv(t, "external"), "--bind", "0.0.0.0:0")
	if code != 1 {
		t.Errorf("exit code = %d, want 1\noutput:\n%s", code, out)
	}
	for _, want := range []string{"config.public_bind_refused", "PODIUM_IDENTITY_PROVIDER=external", `"0.0.0.0:0"`} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if listeningAddr.MatchString(out) {
		t.Errorf("the refused start bound a listener:\n%s", out)
	}

	srv := launchServer(t, ipvEnv(t, "external"),
		"serve", "--standalone", "--allow-public-bind", "--bind", "0.0.0.0:0")
	if st := getStatus(t, srv.BaseURL+"/healthz"); st != 200 {
		t.Errorf("/healthz on the allowed non-loopback bind = %d, want 200\nlog:\n%s", st, srv.log())
	}
}
