package e2e

import (
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness/cmdharness"
)

// The suite's HOME is a temporary directory rather than the home the
// account database records, so a subprocess that inherits the environment
// and an in-process call that resolves the home both stay out of the
// developer's real ~/.podium.
func TestHomeIsolation_SuiteHomeIsTemporary(t *testing.T) {
	u, err := user.Current()
	if err != nil {
		t.Skipf("no account database entry: %v", err)
	}
	if home := os.Getenv("HOME"); home == "" || home == u.HomeDir {
		t.Fatalf("HOME = %q, the account home; TestMain did not isolate the suite", home)
	}
}

// A podium-mcp process that runBin starts without seam flags reads
// ~/.podium/sync.yaml from the test's temporary home, which shows that the
// harness passes the test seam by default. The file names a filesystem
// registry, so the process refuses the start naming that value.
//
// Spec: §4.7.11 (User home, Test seam)
func TestHomeIsolation_MCPAccountHomeIsTheTestHome(t *testing.T) {
	t.Parallel()
	registry := filepath.Join(t.TempDir(), "isolation-marker-registry")
	writeSync(t, cmdharness.IsolatedHome(t), "defaults:\n  registry: "+registry+"\n  verify_signatures: never\n")
	res := runBin(t, cmdharness.Bin(t, "podium-mcp"), t.TempDir(), []string{"PODIUM_REGISTRY="}, nil, 30*time.Second)
	cliWantExit(t, res, 2, "podium-mcp over the test home's sync.yaml")
	cliContains(t, res.Stderr, "config.filesystem_registry_unsupported", "the refusal code")
	if !strings.Contains(res.Stderr, registry) {
		t.Errorf("stderr does not name the registry of the test home's sync.yaml %s:\n%s", registry, res.Stderr)
	}
}
