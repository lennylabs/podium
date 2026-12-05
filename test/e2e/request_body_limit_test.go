package e2e

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// Spec: §13.12 — a PODIUM_REQUEST_MAX_BODY_BYTES that is not a positive
// integer refuses startup with config.invalid naming the variable and the
// value.
// Matrix: §6.10 (config.invalid)
func TestRequestMaxBodyBytes_InvalidValueRefusesStart(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"0", "-1", "4MiB"} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			out := gwExpectStartupFailure(t, "config.invalid: PODIUM_REQUEST_MAX_BODY_BYTES must be a positive integer",
				"PODIUM_REQUEST_MAX_BODY_BYTES="+value)
			if !strings.Contains(out, `"`+value+`"`) {
				t.Errorf("refusal does not quote the value %q:\n%s", value, out)
			}
		})
	}
}

// Spec: §13.12 — `podium config show --server` reports
// PODIUM_REQUEST_MAX_BODY_BYTES with its source, and reports an invalid value
// as the value set, marked invalid, with the config.invalid refusal as a
// warning.
func TestRequestMaxBodyBytes_ConfigShow(t *testing.T) {
	t.Parallel()
	out := runPodium(t, "", []string{"HOME=" + t.TempDir()}, "config", "show", "--server")
	cliWantExit(t, out, 0, "config show --server")
	cliContains(t, settingLine(t, out.Stdout, "request.max_body_bytes"), "4194304", "the default limit")

	out = runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_REQUEST_MAX_BODY_BYTES=8388608"}, "config", "show", "--server")
	cliWantExit(t, out, 0, "config show --server with a limit set")
	line := settingLine(t, out.Stdout, "request.max_body_bytes")
	cliContains(t, line, "8388608", "the configured limit")
	cliContains(t, line, "PODIUM_REQUEST_MAX_BODY_BYTES", "the source of the limit")

	out = runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_REQUEST_MAX_BODY_BYTES=0"}, "config", "show", "--server")
	cliWantExit(t, out, 0, "config show --server with an invalid PODIUM_REQUEST_MAX_BODY_BYTES")
	cliContains(t, out.Stderr, "warning: config.invalid: PODIUM_REQUEST_MAX_BODY_BYTES must be a positive integer", "config show warning")
	cliContains(t, settingLine(t, out.Stdout, "request.max_body_bytes"), "0 (invalid)", "config show settings")
}

// settingLine returns the line of config show output that names key.
func settingLine(t *testing.T, stdout, key string) string {
	t.Helper()
	for _, line := range strings.Split(stdout, "\n") {
		if strings.Contains(line, key) {
			return line
		}
	}
	t.Fatalf("config show names no %s:\n%s", key, stdout)
	return ""
}

// Spec: §7.2.1 (Request body limit), §7.3.1, §13.12 — the registry binary
// reads PODIUM_REQUEST_MAX_BODY_BYTES: a batchLoad body and an inbound
// webhook delivery over the configured limit are refused with 413
// registry.request_too_large carrying the limit, and a batch within it loads.
func TestRequestMaxBodyBytes_RefusesLargerBodies(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"team/seed/ARTIFACT.md": agentArtifact("seed")})
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_REQUEST_MAX_BODY_BYTES=1024"},
		"serve", "--standalone", "--layer-path", reg)
	post := func(path, body string) (int, map[string]any) {
		t.Helper()
		resp, err := httpClient.Post(srv.BaseURL+path, "application/json", bytes.NewReader([]byte(body)))
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		var env map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&env)
		return resp.StatusCode, env
	}
	big := `{"ids":["team/seed"]` + strings.Repeat(" ", 2048) + `}`
	for _, path := range []string{"/v1/artifacts:batchLoad", "/v1/ingest/webhook/seed"} {
		status, env := post(path, big)
		details, _ := env["details"].(map[string]any)
		if status != http.StatusRequestEntityTooLarge || env["code"] != "registry.request_too_large" || details["limit_bytes"] != float64(1024) {
			t.Errorf("%s with a 2 KiB body: %d %v, want 413 registry.request_too_large with limit_bytes 1024\nlog:\n%s", path, status, env, srv.log())
		}
	}
	resp, err := httpClient.Post(srv.BaseURL+"/v1/artifacts:batchLoad", "application/json", strings.NewReader(`{"ids":["team/seed"]}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("small batch: %d, want 200", resp.StatusCode)
	}
}
