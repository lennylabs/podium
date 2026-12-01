package cmdharness

import (
	"os"
	"testing"
)

// TestMain sets the harness up, as every package that builds binaries does.
// The no-setup helper process skips Setup so TestBin_FailsWithoutSetup can
// observe the guard a package without it hits.
func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == helperNoSetup {
		os.Exit(m.Run())
	}
	os.Exit(RunMain(m))
}
