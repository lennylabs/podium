package cmdharness

import (
	"errors"
	"fmt"
	"io/fs"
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
	if err := removeBuildDir(r.dir); err != nil {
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
	// canLock is a constant, so this arm runs only in a build without flock.
	if !canLock {
		return nil, nil
	}
	tmp := filepath.Join(dir, lockName+".new")
	f, err := os.Create(tmp)
	if err != nil {
		return nil, err
	}
	if afterLockCreate != nil {
		afterLockCreate(dir)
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
	// canLock is a constant, so this arm runs only in a build without flock,
	// where an abandoned directory cannot be told from a live one.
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
	// MkdirTemp makes a real directory, so an entry of another kind, such as a
	// symlink, is not one of the harness's and is left alone.
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return
	}
	path := filepath.Join(dir, lockName)
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	if lockFile(f) != nil {
		return
	}
	if afterSweepLock != nil {
		afterSweepLock(dir)
	}
	// Stat of the open descriptor fails only on an I/O error, which takes the
	// same skip as a replaced lock file.
	held, heldErr := f.Stat()
	cur, curErr := os.Stat(path)
	if heldErr != nil || curErr != nil || !os.SameFile(held, cur) {
		return
	}
	if err := removeBuildDir(dir); err != nil {
		log.Printf("cmdharness: remove the abandoned build directory %s: %v", dir, err)
	}
}

// removeBuildDir removes dir and removes its lock file last. A process killed
// partway through therefore leaves the lock file beside whatever remains, and a
// later sweep still recognizes the directory and removes the rest. A plain
// os.RemoveAll deletes entries in directory order and can strand a binary in
// a directory whose lock file is already gone. A missing dir is not an error,
// because a concurrent sweep may have removed it first.
//
// The temp dir can be shared with other users, who can replace a name with a
// symlink at any moment. dir is removed only when it is a real directory, and
// its entries are removed through an os.Root opened on it and checked to be
// that directory, so a symlink swapped in at dir cannot redirect the removal
// to the directory it points to.
func removeBuildDir(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory, so it is not a build directory", dir)
	}
	if beforeBuildDirOpen != nil {
		beforeBuildDirOpen(dir)
	}
	r, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	if opened, err := r.Stat("."); err != nil || !os.SameFile(info, opened) {
		return fmt.Errorf("%s was replaced while being removed", dir)
	}
	if afterBuildDirOpen != nil {
		afterBuildDirOpen(dir)
	}
	if err := removeEntriesExceptLock(r); err != nil {
		return err
	}
	if err := r.Remove(lockName); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if beforeBuildDirUnlink != nil {
		beforeBuildDirUnlink(dir)
	}
	// The directory is empty now and is removed by name, so the name is checked
	// against the same directory again. A name swapped in after this check loses
	// at most an empty directory or a symlink, never the target's contents.
	if cur, err := os.Lstat(dir); err != nil || !os.SameFile(info, cur) {
		return nil
	}
	return os.Remove(dir)
}

// removeEntriesExceptLock removes every entry of the build directory r except
// the lock file. Root.RemoveAll removes a symlink entry without following it.
func removeEntriesExceptLock(r *os.Root) error {
	entries, err := fs.ReadDir(r.FS(), ".")
	if err != nil {
		// OpenRoot already opened the directory for reading, so this runs only
		// when its permissions change after that.
		return err
	}
	var errs []error
	for _, e := range entries {
		if e.Name() == lockName {
			continue
		}
		if err := r.RemoveAll(e.Name()); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Test hooks that force the interleavings the lock protocol guards against.
// They are nil outside the package's tests.
var (
	// afterLockCreate runs in holdLock after the lock file exists and before it
	// is locked, where a sweep must not take the directory for abandoned.
	afterLockCreate func(dir string)
	// afterSweepLock runs in removeIfAbandoned after the sweep locks a lock file
	// and before it checks that the file is still the one at the lock path.
	afterSweepLock func(dir string)
	// beforeBuildDirOpen runs in removeBuildDir after it checks that dir is a
	// real directory and before it opens it, where a swapped-in symlink must
	// not redirect the removal. release runs it while it still holds the lock.
	beforeBuildDirOpen func(dir string)
	// afterBuildDirOpen runs in removeBuildDir after it checks that the opened
	// Root is dir and before it removes the entries, where a symlink swapped in
	// at dir must not receive the removals that belong to the opened directory.
	afterBuildDirOpen func(dir string)
	// beforeBuildDirUnlink runs in removeBuildDir after the directory is emptied
	// and before its name is removed.
	beforeBuildDirUnlink func(dir string)
)
