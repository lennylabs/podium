package e2e

import (
	"strings"
	"testing"
)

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
