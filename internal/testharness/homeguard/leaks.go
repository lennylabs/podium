package homeguard

import (
	"fmt"
	"os"

	"go.uber.org/goleak"
)

// findLeaks is goleak.Find; a test replaces it to reach the leak report.
var findLeaks = func() error { return goleak.Find() }

// RunWithoutLeaks runs m and, when the tests pass, fails the run when a
// goroutine outlives them, as goleak.VerifyTestMain does. goleak's own
// helper exits the process, so a package that keeps its goroutine-leak
// check under Run composes this one instead:
//
//	os.Exit(homeguard.Run(func() int { return homeguard.RunWithoutLeaks(m) }))
func RunWithoutLeaks(m runner) int {
	code := m.Run()
	if code != 0 {
		return code
	}
	if err := findLeaks(); err != nil {
		fmt.Fprintf(os.Stderr, "goleak: Errors on successful test run: %v\n", err)
		return 1
	}
	return 0
}
