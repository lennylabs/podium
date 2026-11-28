//go:build unix

package materialize

import (
	"os"
	"syscall"
)

// openLockFile opens p for reading without following a symbolic link at p
// and without blocking, so a FIFO or a device there neither waits for a
// writer nor reads another process's input. The caller checks that the
// descriptor names a regular file.
func openLockFile(p string) (*os.File, error) {
	return os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

// syscallELOOP is the error of O_NOFOLLOW at a symbolic link.
var syscallELOOP error = syscall.ELOOP
