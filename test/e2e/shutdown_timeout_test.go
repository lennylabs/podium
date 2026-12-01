package e2e

import (
	"strings"
	"testing"
)

// Spec: §13.12 — through the binary, `podium config show --server` reports
// PODIUM_SHUTDOWN_TIMEOUT with its source, and a value the registry refuses to
// start with as the value set, marked invalid, with the config.invalid
// refusal as a warning.
func TestShutdownTimeout_ConfigShowReportsTheValue(t *testing.T) {
	t.Parallel()
	out := runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_SHUTDOWN_TIMEOUT=2m"}, "config", "show", "--server")
	cliWantExit(t, out, 0, "config show --server with PODIUM_SHUTDOWN_TIMEOUT=2m")
	cliContains(t, out.Stdout, "shutdown.timeout", "config show settings")
	cliContains(t, out.Stdout, "2m0s", "config show settings")
	cliContains(t, out.Stdout, "PODIUM_SHUTDOWN_TIMEOUT", "config show source")

	out = runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_SHUTDOWN_TIMEOUT=10ms"}, "config", "show", "--server")
	cliWantExit(t, out, 0, "config show --server with an invalid PODIUM_SHUTDOWN_TIMEOUT")
	cliContains(t, out.Stderr, "warning: config.invalid: PODIUM_SHUTDOWN_TIMEOUT must be a duration of at least 1s", "config show warning")
	cliContains(t, out.Stdout, "10ms (invalid)", "config show settings")
}

// Spec: §13.12 — a PODIUM_SHUTDOWN_TIMEOUT that does not parse, or that is
// shorter than 1s, refuses startup with config.invalid naming the variable.
func TestShutdownTimeout_StartupRefusesBadValues(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"10ms", "soon"} {
		out := runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_SHUTDOWN_TIMEOUT=" + v}, "serve", "--standalone")
		combined := out.Stderr + out.Stdout
		if out.Exit == 0 || !strings.Contains(combined, "config.invalid: PODIUM_SHUTDOWN_TIMEOUT") {
			t.Errorf("serve with PODIUM_SHUTDOWN_TIMEOUT=%s: exit=%d\n%s", v, out.Exit, combined)
		}
	}
}
