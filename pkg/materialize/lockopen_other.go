//go:build !unix

package materialize

import (
	"errors"
	"fmt"
	"os"
)

// openLockFile opens p for reading after refusing anything but a regular
// file at p itself; Windows has no FIFO in a directory, and a reparse
// point reads as a link here.
func openLockFile(p string) (*os.File, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s", ErrLockNotRegular, p)
	}
	return os.Open(p)
}

// syscallELOOP matches no error here: openLockFile refuses a link itself.
var syscallELOOP = errors.New("no ELOOP on this platform")
