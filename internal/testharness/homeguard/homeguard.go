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
//
// The check runs after the tests return. When a test panics, or go test's
// -timeout fires, the testing package exits the process from inside the
// tests, so the check does not run and the temporary home stays behind. The
// run fails in both cases, so a leak in such a run goes unreported rather
// than passing; the next run that completes reports a change the leak left.
package homeguard

import (
	"fmt"
	"os"
	"os/user"
	"strconv"
	"strings"
)

// DisableVar names the environment variable that turns the guard's check
// off when it is set to "0": the guard then records nothing before or after
// the tests, so an entry it cannot read does not fail the run. The process
// home is isolated either way. A developer sets it when a Podium process
// outside the test run, such as an MCP server that a harness keeps running,
// writes the real ~/.podium while the tests run.
const DisableVar = "PODIUM_TEST_HOME_GUARD"

// runner is the method of *testing.M that RunMain calls.
type runner interface{ Run() int }

// realHomes resolves the homes the guard watches. A test of this package
// replaces it, so no test records the real home.
var realHomes = RealHomes

// RunMain runs a package's tests under Run.
//
//	func TestMain(m *testing.M) { os.Exit(homeguard.RunMain(m)) }
func RunMain(m runner) int { return Run(m.Run) }

// RunMainInHome runs a package's tests under RunInHome.
func RunMainInHome(m runner) int { return RunInHome(m.Run) }

// Run records the .podium directory of every real home, points the home of
// the test process at a temporary directory, runs fn, restores the
// environment, and returns fn's exit code. It returns 1 instead of 0 when
// any real .podium was created, removed, or changed while fn ran, and names
// each changed path on standard error.
//
// The check reads metadata only: it walks each real .podium with Lstat and
// directory listings, never opens a file for writing, and never creates the
// directory when it is absent. A .podium that is a symbolic link is
// followed to its target, which the check walks.
func Run(fn func() int) int { return run(realHomes(), false, fn) }

// RunInHome is Run that also makes the temporary home the working directory
// of the process while fn runs. §7.5.2 workspace discovery walks up from the
// working directory to the first directory that holds a .podium, so code a
// test calls in process from a package directory inside a checkout under
// the real home reads ~/.podium/sync.yaml as a project file. A package
// whose tests resolve no path against the package directory uses it.
func RunInHome(fn func() int) int { return run(realHomes(), true, fn) }

// run is Run over the given real homes; chdir selects RunInHome.
func run(homes []string, chdir bool, fn func() int) int {
	check := os.Getenv(DisableVar) != "0"
	var before []tree
	if check {
		var err error
		if before, err = snapshotAll(homes); err != nil {
			unreadable(err)
			return 1
		}
	}
	restore, err := isolate(homes, chdir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "homeguard: isolate the process home: %v\n", err)
		return 1
	}
	code := fn()
	restore()
	if !check {
		return code
	}
	var changes []string
	for _, b := range before {
		after, err := snapshot(b.root)
		if err != nil {
			unreadable(err)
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

// snapshotAll records the .podium directory of each home.
func snapshotAll(homes []string) ([]tree, error) {
	out := make([]tree, 0, len(homes))
	for _, h := range homes {
		s, err := snapshot(podiumDir(h))
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// unreadable reports an entry of a real .podium that the guard cannot read.
// The guard fails closed, because it cannot tell whether the tests change
// such an entry.
func unreadable(err error) {
	fmt.Fprintf(os.Stderr, "homeguard: cannot read the real home's .podium directory: %v\n"+
		"The check fails closed because it cannot tell whether the tests change an entry it cannot read. "+
		"Make the entry readable by this user, or rerun with %s=0 to run without the check.\n", err, DisableVar)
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

// getuid is os.Getuid; a test replaces it to reach the lookup failure and
// the branch of a platform with no user ID.
var getuid = os.Getuid

// accountHome returns the home the account database records for the user ID
// of the process, as podium-mcp resolves it on Unix, and the profile
// directory of the current user where the platform has no user ID.
func accountHome() (string, error) {
	if uid := getuid(); uid >= 0 {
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
