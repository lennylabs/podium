package e2e

import (
	"strings"
	"testing"
)

// Spec: §13.12 — a PODIUM_SCIM_MAX_BODY_BYTES that is not a positive integer
// refuses startup with config.invalid naming the variable and the value.
// Before the fix the registry logged a warning and started with the default.
// Matrix: §6.10 (config.invalid)
func TestSCIMMaxBodyBytes_InvalidValueRefusesStart(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"0", "-1", "1MiB"} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			out := gwExpectStartupFailure(t, "config.invalid: PODIUM_SCIM_MAX_BODY_BYTES must be a positive integer",
				"PODIUM_SCIM_TOKENS=tok", "PODIUM_SCIM_MAX_BODY_BYTES="+value)
			if !strings.Contains(out, `"`+value+`"`) {
				t.Errorf("refusal does not quote the value %q:\n%s", value, out)
			}
		})
	}
}

// Spec: §13.12 — `podium config show --server` reports an invalid
// PODIUM_SCIM_MAX_BODY_BYTES as the value set, marked invalid, and warns with
// the config.invalid refusal.
func TestSCIMMaxBodyBytes_ConfigShowMarksInvalidValue(t *testing.T) {
	t.Parallel()
	out := runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_SCIM_MAX_BODY_BYTES=0"}, "config", "show", "--server")
	cliWantExit(t, out, 0, "config show --server with an invalid PODIUM_SCIM_MAX_BODY_BYTES")
	cliContains(t, out.Stderr, "warning: config.invalid: PODIUM_SCIM_MAX_BODY_BYTES must be a positive integer", "config show warning")
	cliContains(t, out.Stdout, "0 (invalid)", "config show settings")
}
