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

// Spec: §6.6.2 (Locking) — review round 2 of #272: the lock path holds a symlink to
// a regular file, a FIFO, a directory, or a hardlink to a file outside the
// target. Each call returns within its deadline, and the file outside keeps
// its bytes.
func TestRecordLock_SpecialFilesReturnWithinTheDeadline(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret")
	secret := []byte("0123456789abcdef0123456789abcdef-secret")
	old := time.Now().Add(-time.Hour)
	setup := map[string]func(lock string) error{
		"symlink": func(l string) error { _ = os.WriteFile(outside, secret, 0o600); return os.Symlink(outside, l) },
		"fifo":    func(l string) error { return syscall.Mkfifo(l, 0o644) },
		"dir":     func(l string) error { return os.Mkdir(l, 0o755) },
		"hardlink-stale": func(l string) error {
			_ = os.WriteFile(outside, secret, 0o600)
			_ = os.Chtimes(outside, old, old)
			return os.Link(outside, l)
		},
	}
	for name, mk := range setup {
		dest := t.TempDir()
		_ = os.MkdirAll(filepath.Join(dest, ".podium"), 0o755)
		lock := filepath.Join(dest, ".podium", "outputs.json.lock")
		if err := mk(lock); err != nil {
			t.Fatal(name, err)
		}
		done := make(chan error, 1)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			l, err := LockOutputRecord(ctx, dest, 0)
			if l != nil {
				l.Release()
			}
			done <- err
		}()
		select {
		case err := <-done:
			if (name == "symlink" || name == "fifo") && !errors.Is(err, ErrLockNotRegular) || name == "dir" && err == nil {
				t.Errorf("%s: %v, want ErrLockNotRegular", name, err)
			}
		case <-time.After(6 * time.Second):
			t.Errorf("%s: no return within 6s", name)
		}
		if b, err := os.ReadFile(outside); err == nil && string(b) != string(secret) {
			t.Errorf("%s: the file outside the target changed: %q", name, b)
		}
		_ = os.Remove(outside)
	}
}
