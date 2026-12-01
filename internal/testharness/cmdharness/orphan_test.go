package cmdharness

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// goShimEnv names the directory the go shim records into and waits on.
const goShimEnv = "PODIUM_CMDHARNESS_GO_SHIM"

// goShimScript stands in for `go build`. It records its GOTMPDIR and TMPDIR, signals that
// it started, waits for the test to open its gate, and then writes the -o
// output, creating the output's directory as go build does. Its own output goes
// to /dev/null, as a Linux build prints nothing, so a killed parent's closed
// pipe cannot end it early. The wait is bounded so a failed test cannot leave
// it running.
const goShimScript = `#!/bin/sh
exec >/dev/null 2>&1
printf '%s' "$GOTMPDIR" > "$` + goShimEnv + `/gotmpdir"
printf '%s' "$TMPDIR" > "$` + goShimEnv + `/tmpdir"
: > "$` + goShimEnv + `/started"
i=0
while [ ! -e "$` + goShimEnv + `/gate" ] && [ $i -lt 1200 ]; do sleep 0.05; i=$((i+1)); done
out=""
while [ $# -gt 0 ]; do
	if [ "$1" = "-o" ]; then out="$2"; fi
	shift
done
mkdir -p "$(dirname "$out")" && printf binary > "$out"
`

// goShim is a fake go command on a private PATH entry.
type goShim struct {
	dir string // records and gate
	env []string
}

func newGoShim(t *testing.T) goShim {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(goShimScript), 0o755); err != nil {
		t.Fatal(err)
	}
	s := goShim{dir: t.TempDir()}
	s.env = []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"), goShimEnv + "=" + s.dir}
	t.Cleanup(s.open)
	return s
}

// open lets a waiting shim finish its build.
func (s goShim) open() { _ = os.WriteFile(filepath.Join(s.dir, "gate"), nil, 0o600) }

// waitFor polls until cond holds, failing the test after 60s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// TestCompileBinary_OrphanedBuildKeepsItsDirectoryLocked kills a test process
// while its build runs. The build outlives it, as a go build does when its
// parent is SIGKILLed or exits on a test timeout. A sweep while the orphaned
// build runs keeps the directory, because the build holds the lock it
// inherited, and a sweep after the build ends removes the directory with the
// binary the build wrote into it. Without the inherited lock the first sweep
// removed the directory, and the build then wrote its binary into a recreated
// directory with no lock file that no sweep removed.
func TestCompileBinary_OrphanedBuildKeepsItsDirectoryLocked(t *testing.T) {
	requireLocks(t)
	tmp := t.TempDir()
	shim := newGoShim(t)
	a := helperCommand(tmp, helperBuildOnce, shim.env)
	if err := a.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the build to start", func() bool { return exists(filepath.Join(shim.dir, "started")) })
	if err := a.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = a.Wait()
	dirs := buildDirs(t, tmp)
	if len(dirs) != 1 {
		t.Fatalf("build directories after the kill = %v, want the killed process's one", dirs)
	}
	orphaned := dirs[0]

	if out, code := runHelper(t, tmp, helperSweep); code != 0 {
		t.Fatalf("sweep helper exit %d:\n%s", code, out)
	}
	if !exists(filepath.Join(orphaned, lockName)) {
		t.Fatalf("a sweep removed %s while its orphaned build still ran", orphaned)
	}

	shim.open()
	waitFor(t, "the orphaned build to end", func() bool { return !lockHeld(t, orphaned) })
	if !exists(filepath.Join(orphaned, "podium")) {
		t.Fatalf("the orphaned build wrote no binary into %s", orphaned)
	}
	if out, code := runHelper(t, tmp, helperSweep); code != 0 {
		t.Fatalf("sweep helper exit %d:\n%s", code, out)
	}
	if left := buildDirs(t, tmp); len(left) != 0 {
		t.Fatalf("build directories after the orphaned build ended: %v", left)
	}
}

// TestCompileBinary_WorkDirInsideTheBuildDirectory pins GOTMPDIR and TMPDIR:
// the go command's go-build work directory and the linker's go-link temp
// directory land inside the build directory, so a build cut short leaves its
// work files where the sweep removes them rather than in the shared temp dir.
func TestCompileBinary_WorkDirInsideTheBuildDirectory(t *testing.T) {
	tmp := t.TempDir()
	shim := newGoShim(t)
	shim.open()
	cmd := helperCommand(tmp, helperBuildOnce, shim.env)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper: %v\n%s", err, out)
	}
	bins := outputValues(string(out), "BIN=")
	if len(bins) != 1 {
		t.Fatalf("helper reported binaries %v, want one:\n%s", bins, out)
	}
	got, err := os.ReadFile(filepath.Join(shim.dir, "gotmpdir"))
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Dir(bins[0])
	if string(got) != want {
		t.Fatalf("go build ran with GOTMPDIR=%q, want the build directory %q", got, want)
	}
	got, err = os.ReadFile(filepath.Join(shim.dir, "tmpdir"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("go build ran with TMPDIR=%q, want the build directory %q", got, want)
	}
}

// lockHeld reports whether some process holds dir's lock file.
func lockHeld(t *testing.T, dir string) bool {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, lockName))
	if err != nil {
		t.Fatalf("open the lock file: %v", err)
	}
	defer func() { _ = f.Close() }()
	return lockFile(f) != nil
}
