package cmdharness

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// buildDirPrefix names the directory each test process builds its binaries
// into, under the OS temp dir.
const buildDirPrefix = "podium-cmdharness-"

// lockName is the file inside a build directory whose lock the owning process
// holds for its lifetime. A directory whose lock file can be locked belongs to
// a process that has exited without removing it.
const lockName = "owner.lock"

// errNoSetup is the guard a build hits when the test binary's TestMain did not
// call RunMain or Setup. Without one of them nothing removes the binaries, and
// each `go test` run of the package leaves a compiled Podium binary, tens to
// hundreds of megabytes, in the temp dir.
var errNoSetup = errors.New("this test binary's TestMain does not call cmdharness.RunMain " +
	"or cmdharness.Setup, so nothing would remove the binaries the harness builds; " +
	"add `func TestMain(m *testing.M) { os.Exit(cmdharness.RunMain(m)) }` to the package")

// RunMain runs a package's tests with the harness set up and returns the
// suite's exit code. A package that builds binaries through Run, Bin, or
// ReleaseBin delegates its TestMain to it:
//
//	func TestMain(m *testing.M) { os.Exit(cmdharness.RunMain(m)) }
//
// It removes every binary the harness built once m.Run returns, which covers
// failed tests, t.Fatal, `-count=N`, and parallel tests sharing a binary.
func RunMain(m *testing.M) int {
	cleanup := Setup()
	code := m.Run()
	cleanup()
	return code
}

// Setup enables the harness for the test process and returns the function that
// removes every binary it built. A TestMain that composes several wrappers calls
// it directly and runs the cleanup after m.Run:
//
//	cleanup := cmdharness.Setup()
//	code := m.Run()
//	cleanup()
//	os.Exit(code)
//
// A process that dies before its cleanup runs, through a panic, a test timeout,
// or a signal, leaves its build directory behind. The first build of a later
// test process removes such a directory once no process holds its lock.
func Setup() func() {
	root.activate()
	return func() {
		root.release()
		// The cached paths point into the removed directory, so a later Setup in
		// the same process must build again.
		buildOnce.Clear()
		buildPath.Clear()
	}
}

// root is the build directory of this test process.
var root buildRoot

// buildRoot owns one test process's build directory. The directory is created
// on the first build, so a package whose tests never build creates none.
type buildRoot struct {
	// mu guards every field: concurrent first builds of different binaries
	// must create one directory between them.
	mu     sync.Mutex
	active bool
	dir    string
	lock   *os.File
}

func (r *buildRoot) activate() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.active = true
}

// path returns the build directory and its held lock file, creating both on
// the first call after activate. The lock is nil on a platform without advisory
// locks. It returns errNoSetup when the root is not active.
func (r *buildRoot) path() (string, *os.File, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.active {
		return "", nil, errNoSetup
	}
	if r.dir != "" {
		return r.dir, r.lock, nil
	}
	sweepAbandoned(os.TempDir())
	dir, err := os.MkdirTemp("", buildDirPrefix)
	if err != nil {
		return "", nil, fmt.Errorf("create the build directory: %w", err)
	}
	lock, err := holdLock(dir)
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, fmt.Errorf("lock the build directory %s: %w", dir, err)
	}
	r.dir, r.lock = dir, lock
	return dir, lock, nil
}

// release removes the build directory and deactivates the root. The lock is
// released after the removal, so no other process's sweep sees the directory
// unlocked while it still exists.
func (r *buildRoot) release() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.active = false
	if r.dir == "" {
		return
	}
	if err := os.RemoveAll(r.dir); err != nil {
		log.Printf("cmdharness: remove the build directory %s: %v", r.dir, err)
	}
	if r.lock != nil {
		_ = r.lock.Close()
	}
	r.dir, r.lock = "", nil
}

// holdLock creates dir's lock file and returns it locked. The file is locked
// under a temporary name and then renamed into place, so a sweep that finds the
// lock file always finds it locked while the owner runs. A platform without
// advisory locks gets no lock file, and the sweep leaves its directories alone.
func holdLock(dir string) (*os.File, error) {
	if !canLock {
		return nil, nil
	}
	tmp := filepath.Join(dir, lockName+".new")
	f, err := os.Create(tmp)
	if err != nil {
		return nil, err
	}
	if err := lockFile(f); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := os.Rename(tmp, filepath.Join(dir, lockName)); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// sweepAbandoned removes the build directories under tmp whose owning process
// exited without removing them. A directory is removed only when its lock file
// exists and this process can lock it: the kernel releases the lock when the
// owner exits, however it exits, so a running owner always keeps its
// directory. A directory with no lock file is left alone, because it is either
// being set up by its owner or was written by a harness version that took no
// lock, whose owner cannot be told apart from a running one.
func sweepAbandoned(tmp string) {
	if !canLock {
		return
	}
	// Glob fails only on a malformed pattern, and this pattern is constant.
	dirs, _ := filepath.Glob(filepath.Join(tmp, buildDirPrefix+"*"))
	for _, dir := range dirs {
		removeIfAbandoned(dir)
	}
}

// removeIfAbandoned removes dir when its lock file can be locked. The lock is
// checked to still be the file at the lock path, because a concurrent sweep may
// have removed dir after this one opened the file, and a name MkdirTemp reuses
// then belongs to a new owner.
func removeIfAbandoned(dir string) {
	path := filepath.Join(dir, lockName)
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	if lockFile(f) != nil {
		return
	}
	held, err := f.Stat()
	if err != nil {
		return
	}
	if cur, err := os.Stat(path); err != nil || !os.SameFile(held, cur) {
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		log.Printf("cmdharness: remove the abandoned build directory %s: %v", dir, err)
	}
}
