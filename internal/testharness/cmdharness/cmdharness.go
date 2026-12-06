// Package cmdharness builds and runs the Podium binaries during tests so
// integration and end-to-end tests exercise the real CLI rather than the
// internal library APIs.
//
// The harness compiles each binary once per test process into a build
// directory under the OS temp dir; subsequent calls reuse the build. A package
// that builds binaries calls RunMain (or Setup) from its TestMain, which
// removes the build directory when the tests end. Tests get a small Run helper
// that captures stdout, stderr, and exit code from a single subprocess
// invocation.
package cmdharness

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Result captures the outcome of one Run invocation.
type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// Run builds the named binary (e.g., "podium") and invokes it with args
// from cwd. The binary is rebuilt only on the first call per test
// process; subsequent calls reuse the cached path. A podium-mcp invocation
// gets MCPSeamArgs ahead of args, so its account home is the test's
// temporary home too, and PODIUM_MATERIALIZE_ROOT=none through MCPEnv.
func Run(t testing.TB, binary, cwd string, args ...string) Result {
	t.Helper()
	bin := buildBinary(t, binary)
	var extra []string
	if binary == "podium-mcp" {
		args = append(MCPSeamArgs(t), args...)
		extra = MCPEnv(nil)
	}

	cmd := exec.Command(bin, args...)
	// HOME (and USERPROFILE on Windows) and the working directory are both
	// pinned to a per-test temp dir so neither §7.5.2 config scope leaks the
	// developer's real ~/.podium into a test that assumes none: HOME isolates
	// the user-global scope, and running in an empty temp dir keeps workspace
	// discovery from walking up out of the repo into ~/.podium and reading it
	// as a project-shared config. The dir is stable across Run calls in one
	// test, so global config a test writes in one call is visible to the next.
	home := IsolatedHome(t)
	if cwd == "" {
		cwd = home
	}
	cmd.Dir = cwd
	// PODIUM_NO_BROWSER suppresses the login command's verification-URL
	// browser auto-open so a device-code test never launches the system
	// browser; PODIUM_NO_AUTOSTANDALONE keeps a CLI path from spawning a daemon.
	cmd.Env = append(os.Environ(), IsolatedEnv(t, append(extra, "PODIUM_NO_AUTOSTANDALONE=1", "PODIUM_NO_BROWSER=1")...)...)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	res := Result{Stdout: stdout.String(), Stderr: StripCoverageNoise(stderr.String())}
	if exitErr, ok := err.(*exec.ExitError); ok {
		res.ExitCode = exitErr.ExitCode()
	} else if err != nil {
		t.Fatalf("running %s %s: %v\nstderr:\n%s", binary, strings.Join(args, " "), err, stderr.String())
	}
	return res
}

// Bin builds the named binary once per test process and returns its
// path. Callers that need custom environment, stdin, or their own
// process lifecycle (background servers, MCP stdio, SIGINT teardown)
// construct their own exec.Command from this path; Run covers the
// common single-shot case.
//
// The binary is built with the TestBuildTag build tag, which compiles the
// hidden test flags, such as the podium flag that redirects the GitHub API
// to an in-process server. No environment variable of a release build
// replaces such a value.
func Bin(t testing.TB, binary string) string {
	t.Helper()
	return buildBinary(t, binary)
}

// ReleaseBin builds the named binary without TestBuildTag, as the release
// workflow builds it, and returns its path. A test runs it to confirm that a
// release build refuses the hidden test flags.
func ReleaseBin(t testing.TB, binary string) string {
	t.Helper()
	return buildBinaryTagged(t, binary, false)
}

// TestBuildTag is the build tag the harness builds binaries with. The
// release workflow refuses a binary whose build settings carry it.
const TestBuildTag = "podiumtest"

var (
	buildOnce sync.Map // map[string]*sync.Once
	buildPath sync.Map // map[string]string
	testHome  sync.Map // map[testing.TB]string: running test -> its temp HOME
)

// IsolatedHome returns a temporary HOME for the calling test, stable across the
// test's Run calls and isolated from the developer's real ~/.podium and from
// other tests. This keeps the §7.5.2 user-global config scope empty for the
// subprocess unless the test itself populates it under this HOME.
//
// The cache keeps the directory stable because Run calls IsolatedHome on every
// invocation, and a test reads in one Run call the global config it wrote in an
// earlier one. The key is the test value rather than its name: under
// `go test -count=N` every run of a test has the same name, and a name key
// handed the second run the directory t.TempDir removed after the first. The
// entry is dropped when the test ends for the same reason.
func IsolatedHome(t testing.TB) string {
	if v, ok := testHome.Load(t); ok {
		return v.(string)
	}
	h := t.TempDir()
	actual, loaded := testHome.LoadOrStore(t, h)
	if !loaded {
		t.Cleanup(func() { testHome.Delete(t) })
	}
	return actual.(string)
}

func buildBinary(t testing.TB, binary string) string {
	t.Helper()
	return buildBinaryTagged(t, binary, true)
}

// buildBinaryTagged builds binary once per test process for each value of
// tagged, which selects TestBuildTag. It fails the test when the package's
// TestMain did not set the harness up, because nothing would remove the build.
func buildBinaryTagged(t testing.TB, binary string, tagged bool) string {
	t.Helper()
	dir, lock, err := root.path()
	if err != nil {
		t.Fatalf("cmdharness: %v", err)
	}
	key := binary
	out := filepath.Join(dir, binary)
	if !tagged {
		key += " (release)"
		out += "-release"
	}
	once, _ := buildOnce.LoadOrStore(key, &sync.Once{})
	once.(*sync.Once).Do(func() {
		path, err := compileBinary(binary, out, tagged, lock)
		if err != nil {
			t.Fatalf("compile %s: %v", binary, err)
		}
		buildPath.Store(key, path)
	})
	v, ok := buildPath.Load(key)
	if !ok {
		t.Fatalf("compile %s: cached path missing", binary)
	}
	return v.(string)
}

// compileBinary builds ./cmd/<binary> into out, inside the build directory
// whose held lock file is lock.
func compileBinary(binary, out string, tagged bool, lock *os.File) (string, error) {
	repo, err := repoRoot()
	if err != nil {
		return "", err
	}
	pkg := "./cmd/" + binary
	args := []string{"build"}
	if tagged {
		args = append(args, "-tags", TestBuildTag)
	}
	// When the test run requests subprocess coverage (GOCOVERDIR is set), build
	// the binary instrumented so its execution writes coverage data into that
	// directory. This lets end-to-end tests that drive the real binary (the
	// server boot path and the identity-provider wiring among them) contribute
	// to coverage, which a single-process `go test` profile cannot capture across
	// the process boundary. A plain run leaves GOCOVERDIR unset and builds an
	// uninstrumented binary, so local test runs are not slowed.
	if os.Getenv("GOCOVERDIR") != "" {
		args = append(args, "-cover", "-coverpkg=./...")
	}
	args = append(args, "-o", out, pkg)
	cmd := exec.Command("go", args...)
	cmd.Dir = repo
	// GOTMPDIR keeps the go command's work directory inside the build
	// directory, and TMPDIR does the same for the temp directory the linker
	// creates, so a build cut short by a killed test process leaves its work
	// files where the sweep removes them. The lock is passed to the go command
	// as an extra descriptor, so the directory stays locked while a build
	// outlives a killed test process. Without it a sweep could remove the
	// directory under the orphaned build, which then writes its binary into a
	// recreated directory with no lock file that no sweep removes.
	cmd.Env = append(os.Environ(), "GOTMPDIR="+filepath.Dir(out), "TMPDIR="+filepath.Dir(out))
	if lock != nil {
		cmd.ExtraFiles = []*os.File{lock}
	}
	if buf, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build %s: %v\n%s", binary, err, buf)
	}
	return out, nil
}

func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("repo root not found from %s", dir)
		}
		dir = parent
	}
}
