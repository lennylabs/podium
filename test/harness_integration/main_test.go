//go:build harness_integration

package harness_integration

import (
	"os"
	"testing"

	"github.com/lennylabs/podium/internal/testharness/cmdharness"
	"github.com/lennylabs/podium/internal/testharness/homeguard"
)

// TestMain sets up cmdharness so the podium binary the suite builds is removed
// once the suite returns, under homeguard.Run, which points HOME at a
// temporary directory and fails the run when the real ~/.podium changed.
func TestMain(m *testing.M) {
	os.Exit(homeguard.Run(func() int { return cmdharness.RunMain(m) }))
}
