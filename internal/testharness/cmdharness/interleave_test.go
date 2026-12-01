package cmdharness

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestHoldLock_SweepBeforeTheLockKeepsTheDirectory forces a sweep into the
// window between creating the lock file and locking it. The lock file is still
// under its temporary name there, so the sweep finds no lock file and keeps the
// directory. A lock file created under its final name would be unlocked in that
// window, and the sweep would remove the directory of an owner that is setting
// it up.
func TestHoldLock_SweepBeforeTheLockKeepsTheDirectory(t *testing.T) {
	requireLocks(t)
	dir := filepath.Join(t.TempDir(), buildDirPrefix+"new")
	mustMkdir(t, dir)
	setHook(t, &afterLockCreate, func(d string) { removeIfAbandoned(d) })
	lock, err := holdLock(dir)
	if err != nil {
		t.Fatalf("holdLock: %v", err)
	}
	defer func() { _ = lock.Close() }()
	if _, err := os.Stat(filepath.Join(dir, lockName)); err != nil {
		t.Fatalf("a sweep between create and lock removed the owner's directory: %v", err)
	}
}

// TestRemoveIfAbandoned_ReplacedLockKeepsTheDirectory forces the lock file to
// be replaced between the sweep locking it and the sweep removing the
// directory, as when a concurrent sweep removed the directory and a new owner
// created one under the same name. The sweep holds the lock of a file that is no
// longer at the lock path, so it keeps the new owner's directory.
func TestRemoveIfAbandoned_ReplacedLockKeepsTheDirectory(t *testing.T) {
	requireLocks(t)
	dir := filepath.Join(t.TempDir(), buildDirPrefix+"reused")
	mustMkdir(t, dir)
	stale, err := holdLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := stale.Close(); err != nil {
		t.Fatal(err)
	}
	var owner *os.File
	setHook(t, &afterSweepLock, func(d string) {
		if err := os.Remove(filepath.Join(d, lockName)); err != nil {
			t.Errorf("remove the stale lock file: %v", err)
		}
		if owner, err = holdLock(d); err != nil {
			t.Errorf("new owner's lock: %v", err)
		}
	})
	removeIfAbandoned(dir)
	if owner != nil {
		defer func() { _ = owner.Close() }()
	}
	if _, err := os.Stat(filepath.Join(dir, lockName)); err != nil {
		t.Fatalf("the sweep removed the directory of the owner that replaced the lock file: %v", err)
	}
}

// TestRemoveBuildDir_RemovesTheLockFileLast pins the removal order: when an
// entry cannot be removed, the lock file stays beside it, so the directory is
// still one a later sweep recognizes and finishes removing.
func TestRemoveBuildDir_RemovesTheLockFileLast(t *testing.T) {
	requireLocks(t)
	dir := filepath.Join(t.TempDir(), buildDirPrefix+"stuck")
	mustMkdir(t, dir)
	lock, err := holdLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, "podium"))
	stuck := makeStuck(t, dir)

	if err := removeBuildDir(dir); err == nil {
		t.Fatal("removeBuildDir with an entry it cannot remove: err = nil")
	}
	if _, err := os.Stat(filepath.Join(dir, lockName)); err != nil {
		t.Fatalf("the lock file went before the rest of the directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "podium")); !os.IsNotExist(err) {
		t.Fatalf("removable entry: err = %v, want removed", err)
	}
	unstick(t, stuck)
	if err := removeBuildDir(dir); err != nil {
		t.Fatalf("removeBuildDir: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("directory after removal: err = %v, want removed", err)
	}
	if err := removeBuildDir(dir); err != nil {
		t.Fatalf("removeBuildDir of a missing directory: %v", err)
	}
}

// TestRemoveBuildDir_ReportsAnUnreadableDirectory covers a directory whose
// entries cannot be listed.
func TestRemoveBuildDir_ReportsAnUnreadableDirectory(t *testing.T) {
	requireLocks(t)
	requireNonRoot(t)
	dir := filepath.Join(t.TempDir(), buildDirPrefix+"unreadable")
	mustMkdir(t, dir)
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if err := removeBuildDir(dir); err == nil {
		t.Fatal("removeBuildDir of an unreadable directory: err = nil")
	}
}

// TestRelease_FailedRemovalLeavesASweepableDirectory covers a release that
// cannot remove everything: the directory keeps its lock file, the sweep of a
// later process retries, and once the entry is removable the sweep removes the
// directory.
func TestRelease_FailedRemovalLeavesASweepableDirectory(t *testing.T) {
	requireLocks(t)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	var r buildRoot
	r.activate()
	dir, _, err := r.path()
	if err != nil {
		t.Fatal(err)
	}
	stuck := makeStuck(t, dir)
	r.release()
	if _, err := os.Stat(filepath.Join(dir, lockName)); err != nil {
		t.Fatalf("lock file after a failed release: %v", err)
	}
	sweepAbandoned(tmp)
	if _, err := os.Stat(filepath.Join(dir, lockName)); err != nil {
		t.Fatalf("lock file after a failed sweep: %v", err)
	}
	unstick(t, stuck)
	sweepAbandoned(tmp)
	if left := buildDirs(t, tmp); len(left) != 0 {
		t.Fatalf("build directories after the retried sweep: %v", left)
	}
}

// TestBuildRoot_LockFailureRemovesTheDirectory covers a lock file that cannot
// be renamed into place: path reports the failure and removes the directory it
// created.
func TestBuildRoot_LockFailureRemovesTheDirectory(t *testing.T) {
	requireLocks(t)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	setHook(t, &afterLockCreate, func(d string) {
		mustMkdir(t, filepath.Join(d, lockName))
		mustMkdir(t, filepath.Join(d, lockName, "occupied"))
	})
	var r buildRoot
	r.activate()
	if _, _, err := r.path(); err == nil || !strings.Contains(err.Error(), "lock the build directory") {
		t.Fatalf("path: err = %v, want a lock failure", err)
	}
	if left := buildDirs(t, tmp); len(left) != 0 {
		t.Fatalf("build directories after a lock failure: %v", left)
	}
}

// TestBuildBinaryTagged_FailsTheTest covers the failures buildBinaryTagged
// reports through the test: the harness not set up, a failed compile, and a
// later call for the binary whose compile failed.
func TestBuildBinaryTagged_FailsTheTest(t *testing.T) {
	isolateRoot(t)
	root.release()
	msg := fatalOf(t, func(tb testing.TB) { buildBinaryTagged(tb, "podium", true) })
	root.activate()
	if !strings.Contains(msg, "cmdharness.RunMain") {
		t.Fatalf("build without setup: Fatalf %q, want the guard naming cmdharness.RunMain", msg)
	}
	msg = fatalOf(t, func(tb testing.TB) { buildBinaryTagged(tb, "does-not-exist", true) })
	if !strings.HasPrefix(msg, "compile does-not-exist: go build does-not-exist") {
		t.Fatalf("failed compile: Fatalf %q, want a compile failure", msg)
	}
	msg = fatalOf(t, func(tb testing.TB) { buildBinaryTagged(tb, "does-not-exist", true) })
	if msg != "compile does-not-exist: cached path missing" {
		t.Fatalf("call after a failed compile: Fatalf %q, want the missing cached path", msg)
	}
}

// fatalRecorder stands in for a test whose Fatalf the caller observes. Fatalf
// records the message and ends the goroutine, as testing.T's does.
type fatalRecorder struct {
	testing.TB
	msg string
}

func (r *fatalRecorder) Fatalf(format string, args ...any) {
	r.msg = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// fatalOf runs f in its own goroutine with a fatalRecorder and returns the
// message f failed with, or "" when it did not fail.
func fatalOf(t *testing.T, f func(testing.TB)) string {
	rec := &fatalRecorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		f(rec)
	}()
	<-done
	return rec.msg
}

// isolateRoot points the process's build root at a per-test TMPDIR and an
// empty cache, and restores an active, empty root when the test ends.
func isolateRoot(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	reset := Setup()
	reset()
	root.activate()
	t.Cleanup(func() {
		reset()
		root.activate()
	})
}

// setHook sets a test hook for the duration of the test.
func setHook(t *testing.T, hook *func(string), f func(string)) {
	*hook = f
	t.Cleanup(func() { *hook = nil })
}

// makeStuck creates an entry in dir that os.RemoveAll cannot remove: a
// directory without write permission that holds a file.
func makeStuck(t *testing.T, dir string) string {
	t.Helper()
	requireNonRoot(t)
	stuck := filepath.Join(dir, "stuck")
	mustMkdir(t, stuck)
	mustWrite(t, filepath.Join(stuck, "file"))
	if err := os.Chmod(stuck, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stuck, 0o700) })
	return stuck
}

func unstick(t *testing.T, stuck string) {
	t.Helper()
	if err := os.Chmod(stuck, 0o700); err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// requireNonRoot skips a test that relies on a permission failure, which root
// does not get.
func requireNonRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root bypasses the directory permissions this test relies on")
	}
}
