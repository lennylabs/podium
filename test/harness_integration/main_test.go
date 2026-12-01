//go:build harness_integration

package harness_integration

import (
	"os"
	"testing"

	"github.com/lennylabs/podium/internal/testharness/cmdharness"
)

// TestMain sets up cmdharness so the podium binary the suite builds is removed
// once the suite returns.
func TestMain(m *testing.M) { os.Exit(cmdharness.RunMain(m)) }
