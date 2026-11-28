//go:build unix

package materialize

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestRecordLock_FIFOFailsWithinTheDeadline: a FIFO (or a symlink, which Git
// commits, to a FIFO or to /dev/stdin) at .podium/outputs.json.lock makes
// readLock block in os.Open/Read, so LockOutputRecord never returns, whatever
// the deadline of its call. §6.6.2 says a waiter fails with the constraint
// record when the lock outlasts the deadline. The lock is opened without following a link and without
// blocking, and a lock that is not a regular file fails the call at once.
func TestRecordLock_FIFOFailsWithinTheDeadline(t *testing.T) {
	for _, viaLink := range []bool{false, true} {
		dest := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dest, ".podium"), 0o755); err != nil {
			t.Fatal(err)
		}
		lock := filepath.Join(dest, ".podium", "outputs.json.lock")
		fifo := lock
		if viaLink {
			fifo = filepath.Join(t.TempDir(), "fifo")
			if err := os.Symlink(fifo, lock); err != nil {
				t.Fatal(err)
			}
		}
		if err := syscall.Mkfifo(fifo, 0o644); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_, err := LockOutputRecord(ctx, dest, 0)
			done <- err
		}()
		select {
		case err := <-done:
			if !errors.Is(err, ErrLockNotRegular) {
				t.Errorf("viaLink=%v: %v, want ErrLockNotRegular", viaLink, err)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("viaLink=%v: LockOutputRecord with a 1s deadline has not returned after 5s (blocked opening the lock)", viaLink)
			// unblock the goroutine
			if w, err := os.OpenFile(fifo, os.O_WRONLY, 0); err == nil {
				_ = w.Close()
			}
		}
	}
}

// TestRecordLock_SymlinkReadsNoProcessInput: Git commits a symbolic link, so
// a repository can hold .podium/outputs.json.lock -> /dev/stdin. podium-mcp
// speaks MCP on its standard input, and readLock opens the lock through the
// link and reads up to 64 bytes per poll from it, consuming the client's
// messages, then blocks past the deadline of the call once the input is
// drained. A pipe stands in for standard input (/dev/fd/N). The consumer reads nothing through
// the link and fails its call.
func TestRecordLock_SymlinkReadsNoProcessInput(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	msg := strings.Repeat(`{"jsonrpc":"2.0","id":1,"method":"tools/call"}`+"\n", 4)
	if _, err := w.WriteString(msg); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dest, ".podium"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(fmt.Sprintf("/dev/fd/%d", r.Fd()), filepath.Join(dest, ".podium", "outputs.json.lock")); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if l, _ := LockOutputRecord(ctx, dest, 0); l != nil {
			l.Release()
		}
	}()
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Error("LockOutputRecord with a 1s deadline is still blocked after 4s reading the process input")
	}
	_ = w.Close() // EOF unblocks a blocked read
	<-done
	rest, _ := io.ReadAll(r)
	if len(rest) < len(msg) {
		t.Errorf("the lock read consumed %d of %d bytes of the process input", len(msg)-len(rest), len(msg))
	}
}
