//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package cmdharness

import (
	"os"
	"syscall"
)

// canLock reports that this platform has flock, so build directories carry a
// lock file and the sweep can tell an abandoned directory from a live one.
const canLock = true

// lockFile takes an exclusive flock on f without blocking. It fails when
// another open file description holds the lock. Go opens files close-on-exec,
// so a binary the test process spawns never inherits the lock, and a spawned
// process that outlives its test cannot keep the directory alive.
func lockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}
