package sync_test

import (
	"os"
	"testing"

	"github.com/lennylabs/podium/internal/testharness/homeguard"
)

// Spec: §7.5.4 — `podium sync --watch` subscribes to registry change events and
// runs a watcher goroutine for the lifetime of the context. Every watch loop in
// pkg/sync exits on ctx.Done(), and the server-source watcher tears down its
// nested event-stream goroutine when the request context is canceled. This
// goroutine-leak guard asserts that the package's tests leave no goroutine
// running past their context, so a regression that drops a ctx.Done() exit (a
// genuine leak) fails the test binary instead of silently surviving.
//
// The tests run under homeguard.Run, which points HOME at a temporary
// directory for the test binary and fails the run when the real ~/.podium
// changed, because the package's defaults resolve paths under the home.
func TestMain(m *testing.M) {
	os.Exit(homeguard.Run(func() int { return homeguard.RunWithoutLeaks(m) }))
}
