//go:build unix

package materialize

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// readOnlyDir makes dir unwritable for the test and restores it after.
func readOnlyDir(t *testing.T, dir string) {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("root writes into a read-only directory")
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
}

// Spec: §6.6.2 (Locking) — a destination where the lock cannot be created
// fails the call: a .podium that cannot be created, a .podium where the
// lock cannot be created, and a probe that cannot be created, which judges
// no lock stale, so the waiter fails at its deadline.
func TestRecordLock_UnwritableDestination(t *testing.T) {
	t.Parallel()
	dest := t.TempDir()
	readOnlyDir(t, dest)
	if _, err := LockOutputRecord(context.Background(), dest, 0); err == nil {
		t.Fatal("a destination where .podium cannot be created")
	}
	dest = t.TempDir()
	if err := os.Mkdir(filepath.Join(dest, ".podium"), 0o755); err != nil {
		t.Fatal(err)
	}
	readOnlyDir(t, filepath.Join(dest, ".podium"))
	if _, err := LockOutputRecord(context.Background(), dest, 0); err == nil {
		t.Fatal("a .podium where the lock cannot be created")
	}
	dest = t.TempDir()
	if err := os.Mkdir(filepath.Join(dest, ".podium"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockPath(dest), []byte(newToken()), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(lockPath(dest), old, old); err != nil {
		t.Fatal(err)
	}
	readOnlyDir(t, filepath.Join(dest, ".podium"))
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	if _, err := LockOutputRecord(ctx, dest, 0); !errors.Is(err, ErrLockTimeout) {
		t.Fatalf("no probe = %v, want a timeout", err)
	}
}

// Spec: §6.6.2 (Locking) — a consumer that renamed a lock and finds another
// token in the renamed file puts the lock back with a hard link.
func TestRecordLock_TakeOverPutsBackAnotherToken(t *testing.T) {
	t.Parallel()
	dest := t.TempDir()
	if err := os.Mkdir(filepath.Join(dest, ".podium"), 0o755); err != nil {
		t.Fatal(err)
	}
	other := newToken()
	if err := os.WriteFile(lockPath(dest), []byte(other), 0o644); err != nil {
		t.Fatal(err)
	}
	l := &RecordLock{dir: filepath.Join(dest, ".podium"), path: lockPath(dest), staleAfter: DefaultLockStaleAfter}
	l.takeOver(newToken())
	if b, err := os.ReadFile(lockPath(dest)); err != nil || string(b) != other {
		t.Fatalf("lock after put-back = %q, %v", b, err)
	}
	entries, _ := os.ReadDir(filepath.Join(dest, ".podium"))
	if len(entries) != 1 {
		t.Fatalf(".podium holds %d entries", len(entries))
	}
}

// Spec: §6.6.2 (Locking) — the refresh timer of a holder whose lock another
// consumer replaced finds the other token and stops; a refresh through a
// closed descriptor counts as a lost lock; and a lost lock stays lost at
// each later check.
func TestRecordLock_RefreshLosesTheLock(t *testing.T) {
	t.Parallel()
	dest := t.TempDir()
	l, err := LockOutputRecord(context.Background(), dest, 0)
	if err != nil {
		t.Fatal(err)
	}
	other := newToken()
	if err := os.Remove(lockPath(dest)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockPath(dest), []byte(other), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(lockRefreshEvery + 500*time.Millisecond)
	if err := l.Check(); !errors.Is(err, ErrLockLost) {
		t.Fatalf("check after the timer's refresh = %v", err)
	}
	if err := l.Check(); !errors.Is(err, ErrLockLost) {
		t.Fatalf("second check = %v", err)
	}
	l.Release()

	dest = t.TempDir()
	l, err = LockOutputRecord(context.Background(), dest, 0)
	if err != nil {
		t.Fatal(err)
	}
	l.mu.Lock()
	_ = l.f.Close()
	l.mu.Unlock()
	if err := l.refresh(); !errors.Is(err, ErrLockLost) {
		t.Fatalf("refresh through a closed descriptor = %v", err)
	}
	l.Release()
}

// Spec: §6.6.2 (Locking) — a holder whose delete fails, as a delete in a
// directory it cannot write fails, retries it and refreshes the lock
// through a descriptor of its own every 2 seconds, and stops once the lock
// holds another token.
func TestRecordLock_ReleaseRetriesAFailedDelete(t *testing.T) {
	t.Parallel()
	dest := t.TempDir()
	l, err := LockOutputRecord(context.Background(), dest, 0)
	if err != nil {
		t.Fatal(err)
	}
	readOnlyDir(t, filepath.Join(dest, ".podium"))
	go func() {
		time.Sleep(lockRefreshEvery + 600*time.Millisecond)
		_ = os.WriteFile(lockPath(dest), []byte(newToken()), 0o644)
	}()
	done := make(chan struct{})
	go func() { l.Release(); close(done) }()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("release did not stop once the lock held another token")
	}
	if _, err := os.Stat(lockPath(dest)); err != nil {
		t.Fatalf("the other token's lock was removed: %v", err)
	}
}
