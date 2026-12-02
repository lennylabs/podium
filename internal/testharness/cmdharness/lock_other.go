//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd)

package cmdharness

import (
	"errors"
	"os"
)

// canLock reports that this platform has no flock. Build directories carry no
// lock file, and the sweep of abandoned directories does nothing, because it
// cannot tell an abandoned directory from one a running process owns.
const canLock = false

func lockFile(*os.File) error {
	return errors.New("cmdharness: advisory file locks are unavailable on this platform")
}
