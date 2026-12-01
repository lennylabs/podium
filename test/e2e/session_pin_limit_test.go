package e2e

import (
	"net/url"
	"strings"
	"testing"
)

// Spec: §4.7.6, §13.12 — through the binary, `podium config show --server`
// reports the session-pin bounds with their source, and a value the registry
// refuses to start with as the value set, marked invalid, with the
// config.invalid refusal as a warning.
func TestSessionPinBounds_ConfigShowReportsTheValues(t *testing.T) {
	t.Parallel()
	out := runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_SESSION_PIN_LIMIT=500", "PODIUM_SESSION_PIN_IDLE_TIMEOUT=90m"}, "config", "show", "--server")
	cliWantExit(t, out, 0, "config show --server with the session-pin bounds set")
	cliContains(t, out.Stdout, "session_pins.limit", "config show settings")
	cliContains(t, out.Stdout, "session_pins.idle_timeout", "config show settings")
	cliContains(t, out.Stdout, "1h30m0s", "config show settings")
	cliContains(t, out.Stdout, "PODIUM_SESSION_PIN_LIMIT", "config show source")

	out = runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_SESSION_PIN_LIMIT=0"}, "config", "show", "--server")
	cliWantExit(t, out, 0, "config show --server with an invalid PODIUM_SESSION_PIN_LIMIT")
	cliContains(t, out.Stderr, "warning: config.invalid: PODIUM_SESSION_PIN_LIMIT must be a positive integer", "config show warning")
	cliContains(t, out.Stdout, "0 (invalid)", "config show settings")
}

// Spec: §4.7.6, §13.12 — a PODIUM_SESSION_PIN_LIMIT that is not a positive
// integer, and a PODIUM_SESSION_PIN_IDLE_TIMEOUT that does not parse or is
// shorter than 1s, refuse startup with config.invalid naming the variable.
// Matrix: §6.10 (config.invalid)
func TestSessionPinBounds_StartupRefusesBadValues(t *testing.T) {
	t.Parallel()
	for _, kv := range []string{"PODIUM_SESSION_PIN_LIMIT=0", "PODIUM_SESSION_PIN_LIMIT=lots", "PODIUM_SESSION_PIN_IDLE_TIMEOUT=10ms", "PODIUM_SESSION_PIN_IDLE_TIMEOUT=soon"} {
		out := runPodium(t, "", []string{"HOME=" + t.TempDir(), kv}, "serve", "--standalone")
		combined := out.Stderr + out.Stdout
		variable, _, _ := strings.Cut(kv, "=")
		if out.Exit == 0 || !strings.Contains(combined, "config.invalid: "+variable) {
			t.Errorf("serve with %s: exit=%d\n%s", kv, out.Exit, combined)
		}
	}
}

// Spec: §4.7.6, §13.12 — the registry the binary starts applies
// PODIUM_SESSION_PIN_LIMIT. With a limit of one, session s1 pins 1.0.0 and
// keeps it after 2.0.0 lands; session s2's lookup then evicts s1's pin, so
// s1's next `latest` lookup resolves afresh to 2.0.0.
func TestSessionPinBounds_LimitEvictsInTheRunningRegistry(t *testing.T) {
	t.Parallel()
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_SESSION_PIN_LIMIT=1"},
		"serve", "--standalone", "--layer-path", writeRegistry(t, map[string]string{
			"seed/ARTIFACT.md": agentArtifact("seed context keeps the boot non-empty here"),
		}))
	layer := newRepublishLayer(t, srv, "session-pin-limit")
	const id = "team/reports/pin-limit"
	layer.publishVersion(t, versionSpec{ID: id, Version: "1.0.0", Description: "probe the session pin limit"})
	load := func(session string) string {
		t.Helper()
		var res struct {
			Version string `json:"version"`
		}
		getJSON(t, srv.BaseURL+"/v1/load_artifact?id="+url.QueryEscape(id)+"&session_id="+session, &res)
		return res.Version
	}
	if v := load("s1"); v != "1.0.0" {
		t.Fatalf("s1 first load = %q, want 1.0.0", v)
	}
	layer.publishVersion(t, versionSpec{ID: id, Version: "2.0.0", Description: "probe the session pin limit"})
	if v := load("s1"); v != "1.0.0" {
		t.Fatalf("s1 pinned load = %q, want 1.0.0", v)
	}
	if v := load("s2"); v != "2.0.0" {
		t.Fatalf("s2 load = %q, want 2.0.0", v)
	}
	if v := load("s1"); v != "2.0.0" {
		t.Errorf("s1 load after its pin was evicted = %q, want 2.0.0", v)
	}
}
