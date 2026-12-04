package cmdharness

import (
	"os"
	"testing"

	"github.com/lennylabs/podium/internal/testharness/homeguard"
)

// TestMain sets the harness up, as every package that builds binaries does.
// The no-setup helper process skips Setup so TestBin_FailsWithoutSetup can
// observe the guard a package without it hits. The tests run under
// homeguard.Run, because TestRun_PodiumMCPReadsTheTemporaryAccountHome
// starts podium-mcp.
func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == helperNoSetup {
		os.Exit(m.Run())
	}
	os.Exit(homeguard.Run(func() int { return RunMain(m) }))
}
