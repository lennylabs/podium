package homeguard

import (
	"fmt"
	"os"
	"testing"

	"go.uber.org/goleak"
)

// RunWithoutLeaks runs m and, when the tests pass, fails the run when a
// goroutine outlives them, as goleak.VerifyTestMain does. goleak's own
// helper exits the process, so a package that keeps its goroutine-leak
// check under Run composes this one instead:
//
//	os.Exit(homeguard.Run(func() int { return homeguard.RunWithoutLeaks(m) }))
//
// Its failure branches run only when a package's tests fail or leak a
// goroutine, which a passing suite never does.
func RunWithoutLeaks(m *testing.M) int {
	code := m.Run()
	if code != 0 {
		return code
	}
	if err := goleak.Find(); err != nil {
		fmt.Fprintf(os.Stderr, "goleak: Errors on successful test run: %v\n", err)
		return 1
	}
	return 0
}
