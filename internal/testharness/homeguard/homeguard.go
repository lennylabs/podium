// Package homeguard keeps a test binary away from the .podium directory of
// the developer's or the CI runner's real home.
//
// A Podium binary writes its content cache, its resolution index, its
// standalone store, its Sigstore root copy, and its local audit log under
// ~/.podium, and podium-mcp reads ~/.podium/sync.yaml from the home that the
// account database records (§4.7.11 User home). A test that spawns a binary
// without pointing those paths at a temporary directory, or that calls such
// code in process, reads the developer's own files and writes fixture
// entries into them. Run closes both channels for the process and fails the
// run when the real .podium changed anyway.
package homeguard

import (
	"fmt"
	"os"
	"os/user"
	"strconv"
	"strings"
	"testing"
)

// DisableVar names the environment variable that turns the guard's check
// off when it is set to "0". The process home is isolated either way. A
// developer sets it when a Podium process outside the test run, such as an
// MCP server that a harness keeps running, writes the real ~/.podium while
// the tests run.
const DisableVar = "PODIUM_TEST_HOME_GUARD"

// RunMain runs a package's tests under Run.
//
//	func TestMain(m *testing.M) { os.Exit(homeguard.RunMain(m)) }
func RunMain(m *testing.M) int { return Run(m.Run) }

// RunMainInHome runs a package's tests under RunInHome.
func RunMainInHome(m *testing.M) int { return RunInHome(m.Run) }

// Run records the .podium directory of every real home, points the home of
// the test process at a temporary directory, runs fn, restores the
// environment, and returns fn's exit code. It returns 1 instead of 0 when
// any real .podium was created, removed, or changed while fn ran, and names
// each changed path on standard error.
//
// The check reads metadata only: it walks each real .podium with Lstat and
// directory listings, never opens a file for writing, and never creates the
// directory when it is absent.
func Run(fn func() int) int { return run(RealHomes(), false, fn) }

// RunInHome is Run that also makes the temporary home the working directory
// of the process while fn runs. §7.5.2 workspace discovery walks up from the
// working directory to the first directory that holds a .podium, so code a
// test calls in process from a package directory inside a checkout under
// the real home reads ~/.podium/sync.yaml as a project file. A package
// whose tests resolve no path against the package directory uses it.
func RunInHome(fn func() int) int { return run(RealHomes(), true, fn) }

// run is Run over the given real homes; chdir selects RunInHome.
func run(homes []string, chdir bool, fn func() int) int {
	before := make([]tree, 0, len(homes))
	for _, h := range homes {
		s, err := snapshot(podiumDir(h))
		if err != nil {
			fmt.Fprintf(os.Stderr, "homeguard: record %s: %v\n", podiumDir(h), err)
			return 1
		}
		before = append(before, s)
	}
	restore, err := isolate(homes, chdir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "homeguard: isolate the process home: %v\n", err)
		return 1
	}
	code := fn()
	restore()
	if os.Getenv(DisableVar) == "0" {
		return code
	}
	var changes []string
	for _, b := range before {
		after, err := snapshot(b.root)
		if err != nil {
			fmt.Fprintf(os.Stderr, "homeguard: record %s: %v\n", b.root, err)
			return failed(code)
		}
		changes = append(changes, diff(b, after)...)
	}
	if len(changes) == 0 {
		return code
	}
	fmt.Fprintf(os.Stderr, "homeguard: the tests changed the real home's .podium directory:\n  %s\n"+
		"A test spawned a binary, or called code in process, without a temporary home. "+
		"Point HOME (cmdharness.IsolatedEnv) and, for podium-mcp, the account home "+
		"(cmdharness.MCPSeamArgs) at temporary directories. If a Podium process outside "+
		"the test run made the change, rerun with %s=0.\n",
		strings.Join(changes, "\n  "), DisableVar)
	return failed(code)
}

// failed turns a passing exit code into a failing one.
func failed(code int) int {
	if code == 0 {
		return 1
	}
	return code
}

// RealHomes returns the home directories a Podium binary could resolve for
// the test process, deduplicated: the platform home, which HOME (or
// USERPROFILE) names, and the home the account database records for the
// user, which podium-mcp reads and which no environment variable changes.
func RealHomes() []string {
	var homes []string
	add := func(h string) {
		if h == "" {
			return
		}
		for _, seen := range homes {
			if seen == h {
				return
			}
		}
		homes = append(homes, h)
	}
	if h, err := os.UserHomeDir(); err == nil {
		add(h)
	}
	if h, err := accountHome(); err == nil {
		add(h)
	}
	return homes
}

// accountHome returns the home the account database records for the user ID
// of the process, as podium-mcp resolves it on Unix, and the profile
// directory of the current user where the platform has no user ID. The
// failure branches need a user that the account database does not list, and
// the user.Current branch runs only on Windows, so a Unix test reaches
// neither.
func accountHome() (string, error) {
	if uid := os.Getuid(); uid >= 0 {
		u, err := user.LookupId(strconv.Itoa(uid))
		if err != nil {
			return "", err
		}
		return u.HomeDir, nil
	}
	u, err := user.Current()
	if err != nil {
		return "", err
	}
	return u.HomeDir, nil
}
