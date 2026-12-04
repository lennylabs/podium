package audit

import (
	"os"
	"testing"

	"github.com/lennylabs/podium/internal/testharness/homeguard"
)

// Spec: §8.3 — every HTTP and OTLP destination runs one sender goroutine
// that Close stops and waits for, and the retention and integrity
// schedulers exit when their context ends. This guard fails the test
// binary when a test leaves any of them running, so a regression that
// drops a sender's exit or a scheduler's ctx.Done() case surfaces as a
// leak instead of passing silently.
//
// The tests run under homeguard.Run, which points HOME at a temporary
// directory for the test binary and fails the run when the real ~/.podium
// changed, because the package's defaults resolve paths under the home.
func TestMain(m *testing.M) {
	os.Exit(homeguard.Run(func() int { return homeguard.RunWithoutLeaks(m) }))
}
