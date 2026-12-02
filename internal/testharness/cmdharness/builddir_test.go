package cmdharness

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// helperEnv selects the mode TestHelperProcess runs in when a test re-executes
// this test binary as a harness-using test process.
const helperEnv = "PODIUM_CMDHARNESS_HELPER"

const (
	helperBuild     = "build"
	helperBuildOnce = "build-once"
	helperCrash     = "crash"
	helperSweep     = "sweep"
	helperNoSetup   = "no-setup"
)

// TestRunMain_RemovesTheBuildDirectory runs a harness-using test process that
// builds podium from parallel tests sharing the cached binary, under -count=2,
// with a test that fails after its build, and asserts that no build directory
// survives the process. Before RunMain existed every process left one
// directory per binary, each holding a compiled binary.
func TestRunMain_RemovesTheBuildDirectory(t *testing.T) {
	tmp := t.TempDir()
	out, code := runHelper(t, tmp, helperBuild, "-test.count=2")
	if code == 0 {
		t.Fatalf("helper exit 0, want a failure from its deliberately failing test:\n%s", out)
	}
	bins := outputValues(out, "BIN=")
	if len(bins) == 0 {
		t.Fatalf("helper reported no built binary:\n%s", out)
	}
	for _, bin := range bins {
		if !strings.HasPrefix(bin, tmp+string(filepath.Separator)) {
			t.Fatalf("binary %s was built outside the helper's TMPDIR %s", bin, tmp)
		}
	}
	if left := buildDirs(t, tmp); len(left) != 0 {
		t.Fatalf("build directories left after the test process exited: %v\n%s", left, out)
	}
}

// TestRunMain_SweepsAbandonedDirectories covers a process that dies before its
// cleanup runs. The next test process that builds removes the dead process's
// directory, and keeps a directory whose owner still holds its lock and a
// directory with no lock file.
func TestRunMain_SweepsAbandonedDirectories(t *testing.T) {
	if !canLock {
		t.Skip("no advisory file locks on this platform, so the sweep is disabled")
	}
	tmp := t.TempDir()
	if out, code := runHelper(t, tmp, helperCrash); code != 3 {
		t.Fatalf("crash helper exit %d, want 3:\n%s", code, out)
	}
	crashed := buildDirs(t, tmp)
	if len(crashed) != 1 {
		t.Fatalf("crash helper left %v, want one build directory", crashed)
	}
	live := filepath.Join(tmp, buildDirPrefix+"live")
	mustMkdir(t, live)
	lock, err := holdLock(live)
	if err != nil {
		t.Fatalf("lock %s: %v", live, err)
	}
	defer func() { _ = lock.Close() }()
	unlocked := filepath.Join(tmp, buildDirPrefix+"unlocked")
	mustMkdir(t, unlocked)
	if err := os.WriteFile(filepath.Join(unlocked, "podium"), []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	out, code := runHelper(t, tmp, helperSweep)
	if code != 0 {
		t.Fatalf("sweep helper exit %d:\n%s", code, out)
	}
	got := buildDirs(t, tmp)
	want := []string{live, unlocked}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("build directories after the sweep = %v, want %v (crashed %s, helper's own %v)",
			got, want, crashed[0], outputValues(out, "DIR="))
	}
}

// TestBin_FailsWithoutSetup pins the guard: a test process whose TestMain does
// not set the harness up fails its first build with a message naming RunMain,
// and builds nothing it could leak.
func TestBin_FailsWithoutSetup(t *testing.T) {
	tmp := t.TempDir()
	out, code := runHelper(t, tmp, helperNoSetup)
	if code == 0 || !strings.Contains(out, "cmdharness.RunMain") {
		t.Fatalf("helper exit %d, want a failure naming cmdharness.RunMain:\n%s", code, out)
	}
	if left := buildDirs(t, tmp); len(left) != 0 {
		t.Fatalf("build directories created without setup: %v", left)
	}
}

// TestBuildRoot_Lifecycle checks the in-process contract: concurrent first
// builds share one directory, the owner's lock keeps the sweep away from it,
// and release removes it and deactivates the root.
func TestBuildRoot_Lifecycle(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	var r buildRoot
	if _, _, err := r.path(); !errors.Is(err, errNoSetup) {
		t.Fatalf("path before activate: err = %v, want errNoSetup", err)
	}
	r.activate()
	dirs := make([]string, 8)
	var wg sync.WaitGroup
	for i := range dirs {
		wg.Go(func() {
			d, _, err := r.path()
			if err != nil {
				t.Errorf("path: %v", err)
			}
			dirs[i] = d
		})
	}
	wg.Wait()
	for _, d := range dirs {
		if d != dirs[0] {
			t.Fatalf("concurrent first builds got %v, want one directory", dirs)
		}
	}
	if got := buildDirs(t, tmp); len(got) != 1 || got[0] != dirs[0] {
		t.Fatalf("build directories = %v, want [%s]", got, dirs[0])
	}
	if canLock {
		removeIfAbandoned(dirs[0])
		if _, err := os.Stat(dirs[0]); err != nil {
			t.Fatalf("sweep removed a directory its owner holds: %v", err)
		}
	}
	r.release()
	if left := buildDirs(t, tmp); len(left) != 0 {
		t.Fatalf("build directories after release: %v", left)
	}
	if _, _, err := r.path(); !errors.Is(err, errNoSetup) {
		t.Fatalf("path after release: err = %v, want errNoSetup", err)
	}
	r.release()
}

// TestSetup_CleanupRemovesTheBuildAndItsCache runs the cleanup Setup returns
// in process: it removes the build directory and drops the cached binary
// paths, which point into the removed directory. The test re-activates the
// harness afterwards for the rest of the package.
func TestSetup_CleanupRemovesTheBuildAndItsCache(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	cleanup := Setup()
	defer root.activate()
	dir, _, err := root.path()
	if err != nil {
		t.Fatalf("path: %v", err)
	}
	buildOnce.Store("podium", &sync.Once{})
	buildPath.Store("podium", filepath.Join(dir, "podium"))
	cleanup()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("build directory %s after cleanup: err = %v, want not exist", dir, err)
	}
	if _, ok := buildPath.Load("podium"); ok {
		t.Fatal("cleanup kept a cached path into the removed directory")
	}
	if _, ok := buildOnce.Load("podium"); ok {
		t.Fatal("cleanup kept a build guard, so a later Setup would not rebuild")
	}
}

// TestBuildRoot_ReportsCreationFailures covers the failures that stop a build
// directory from being created or locked.
func TestBuildRoot_ReportsCreationFailures(t *testing.T) {
	t.Run("temp dir missing", func(t *testing.T) {
		t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
		var r buildRoot
		r.activate()
		if _, _, err := r.path(); err == nil || !strings.Contains(err.Error(), "create the build directory") {
			t.Fatalf("path: err = %v, want a create failure", err)
		}
	})
	if !canLock {
		return
	}
	t.Run("directory missing", func(t *testing.T) {
		if _, err := holdLock(filepath.Join(t.TempDir(), "missing")); err == nil {
			t.Fatal("holdLock in a missing directory: err = nil")
		}
	})
	t.Run("lock already held", func(t *testing.T) {
		dir := t.TempDir()
		held, err := os.Create(filepath.Join(dir, lockName+".new"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = held.Close() }()
		if err := lockFile(held); err != nil {
			t.Fatal(err)
		}
		if _, err := holdLock(dir); err == nil {
			t.Fatal("holdLock over a held lock: err = nil")
		}
	})
	t.Run("rename blocked", func(t *testing.T) {
		dir := t.TempDir()
		mustMkdir(t, filepath.Join(dir, lockName))
		mustMkdir(t, filepath.Join(dir, lockName, "occupied"))
		if _, err := holdLock(dir); err == nil {
			t.Fatal("holdLock onto a non-empty directory: err = nil")
		}
	})
}

// TestSweepAbandoned_RemovesOnlyUnlockedOwners checks the sweep in process: a
// directory whose lock file nobody holds is removed, and one without a lock
// file stays.
func TestSweepAbandoned_RemovesOnlyUnlockedOwners(t *testing.T) {
	if !canLock {
		t.Skip("no advisory file locks on this platform, so the sweep is disabled")
	}
	tmp := t.TempDir()
	abandoned := filepath.Join(tmp, buildDirPrefix+"abandoned")
	mustMkdir(t, abandoned)
	lock, err := holdLock(abandoned)
	if err != nil {
		t.Fatalf("lock %s: %v", abandoned, err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	bare := filepath.Join(tmp, buildDirPrefix+"bare")
	mustMkdir(t, bare)
	sweepAbandoned(tmp)
	if got := buildDirs(t, tmp); len(got) != 1 || got[0] != bare {
		t.Fatalf("build directories after the sweep = %v, want [%s]", got, bare)
	}
}

// TestHelperProcess is the harness-using test process the tests above start.
// It runs only when helperEnv names a mode.
func TestHelperProcess(t *testing.T) {
	switch os.Getenv(helperEnv) {
	case "":
		t.Skip("helper process for the build-directory tests")
	case helperBuild:
		t.Run("fails after a build", func(t *testing.T) {
			Bin(t, "podium")
			t.Fatal("deliberate failure after a build")
		})
		for _, name := range []string{"parallel a", "parallel b"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				bin := Bin(t, "podium")
				if _, err := os.Stat(bin); err != nil {
					t.Fatalf("built binary: %v", err)
				}
				fmt.Printf("BIN=%s\n", bin)
			})
		}
	case helperBuildOnce:
		fmt.Printf("BIN=%s\n", Bin(t, "podium"))
	case helperCrash:
		// The build of a missing command fails after the build directory exists,
		// and the exit skips RunMain's cleanup as a crash would.
		t.Run("build", func(t *testing.T) { Bin(t, "does-not-exist") })
		os.Exit(3)
	case helperSweep:
		dir, _, err := root.path()
		if err != nil {
			t.Fatal(err)
		}
		fmt.Printf("DIR=%s\n", dir)
	case helperNoSetup:
		Bin(t, "podium")
	}
}

// runHelper re-executes this test binary as TestHelperProcess in mode, with
// TMPDIR pointed at tmp so the test can count the build directories it leaves.
func runHelper(t *testing.T, tmp, mode string, args ...string) (string, int) {
	t.Helper()
	out, err := helperCommand(tmp, mode, nil, args...).CombinedOutput()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return string(out), exitErr.ExitCode()
	}
	if err != nil {
		t.Fatalf("run the helper process: %v", err)
	}
	return string(out), 0
}

// helperCommand returns the command runHelper runs, with env appended to the
// helper's environment.
func helperCommand(tmp, mode string, env []string, args ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestHelperProcess$", "-test.v"}, args...)...)
	cmd.Env = append(append(os.Environ(), "TMPDIR="+tmp, helperEnv+"="+mode), env...)
	return cmd
}

// buildDirs lists the build directories under tmp, sorted.
func buildDirs(t *testing.T, tmp string) []string {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(tmp, buildDirPrefix+"*"))
	if err != nil {
		t.Fatal(err)
	}
	return dirs
}

// outputValues returns the rest of every output line that starts with prefix.
func outputValues(out, prefix string) []string {
	var vals []string
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok {
			vals = append(vals, v)
		}
	}
	return vals
}

// requireLocks skips a test of the sweep on a platform without flock.
func requireLocks(t *testing.T) {
	t.Helper()
	if !canLock {
		t.Skip("no advisory file locks on this platform, so the sweep is disabled")
	}
}

func mustMkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
}
