package serverboot

import (
	"os"
	"testing"

	"github.com/lennylabs/podium/internal/testharness/homeguard"
)

// TestMain runs the tests under homeguard.Run, which points HOME at a
// temporary directory for the test binary and fails the run when the real
// ~/.podium changed, because the package's defaults resolve paths under the
// home.
func TestMain(m *testing.M) { os.Exit(homeguard.RunMain(m)) }
