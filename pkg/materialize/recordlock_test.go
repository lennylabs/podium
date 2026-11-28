package materialize

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// lockPath returns the lock file of dest.
func lockPath(dest string) string { return filepath.Join(dest, filepath.FromSlash(OutputLockPath)) }

// Spec: §6.6.2 (Locking), §13.12 — PODIUM_LOCK_STALE_AFTER is trimmed, an
// empty value takes the default of 10 seconds, and a value below 10 seconds
// or that is not a duration fails with config.invalid naming the variable.
func TestReadLockStaleAfter(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]time.Duration{"": 10 * time.Second, "  ": 10 * time.Second, " 65s ": 65 * time.Second, "10s": 10 * time.Second} {
		got, err := ReadLockStaleAfter(func(string) string { return raw })
		if err != nil || got != want {
			t.Errorf("%q = %v, %v", raw, got, err)
		}
	}
	for _, raw := range []string{"9s", "soon", "-1m", "10"} {
		if _, err := ReadLockStaleAfter(func(string) string { return raw }); err == nil || !strings.Contains(err.Error(), "config.invalid") || !strings.Contains(err.Error(), LockStaleAfterSetting) {
			t.Errorf("%q = %v", raw, err)
		}
	}
}

// Spec: §6.6.2 (Locking) — a holder's lock holds exactly its token of 32
// hexadecimal characters, a second consumer waits for it and fails at the
// deadline of its call, and the lock is removed at release.
func TestRecordLock_HoldWaitRelease(t *testing.T) {
	t.Parallel()
	dest := t.TempDir()
	l, err := LockOutputRecord(context.Background(), dest, 0)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(lockPath(dest))
	if len(b) != 32 || string(b) != l.token || l.Check() != nil {
		t.Fatalf("lock = %q, token %q", b, l.token)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	if _, err := LockOutputRecord(ctx, dest, 0); !errors.Is(err, ErrLockTimeout) {
		t.Fatalf("second consumer = %v, want a timeout", err)
	}
	l.Release()
	if _, err := os.Stat(lockPath(dest)); !os.IsNotExist(err) {
		t.Fatalf("lock after release: %v", err)
	}
}

// Spec: §6.6.2 (Locking) — a lock whose modification time is older than
// the staleness limit, by the times of the destination's file system, is
// taken over by the next consumer at the default and under a raised limit,
// and a lock younger than a raised limit is not.
func TestRecordLock_StaleTakeover(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		limit, age time.Duration
		taken      bool
	}{{0, 20 * time.Second, true}, {65 * time.Second, 70 * time.Second, true}, {65 * time.Second, 30 * time.Second, false}} {
		dest := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dest, ".podium"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lockPath(dest), []byte(newToken()), 0o644); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-tc.age)
		if err := os.Chtimes(lockPath(dest), old, old); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		l, err := LockOutputRecord(ctx, dest, tc.limit)
		cancel()
		if (err == nil) != tc.taken {
			t.Fatalf("limit %s age %s: %v", tc.limit, tc.age, err)
		}
		if l != nil {
			l.Release()
		}
	}
}

// Spec: §6.6.2 (Locking) — a holder whose lock another consumer took finds
// another token at its next read, fails with ErrLockLost, and leaves the
// lock of the other consumer in place at release; a holder whose lock was
// deleted fails the same way.
func TestRecordLock_LostLock(t *testing.T) {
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
	if err := l.Check(); !errors.Is(err, ErrLockLost) {
		t.Fatalf("check = %v", err)
	}
	if err := l.refresh(); !errors.Is(err, ErrLockLost) {
		t.Fatalf("refresh = %v", err)
	}
	l.Release()
	if b, _ := os.ReadFile(lockPath(dest)); string(b) != other {
		t.Fatalf("the other consumer's lock = %q", b)
	}

	dest = t.TempDir()
	l, err = LockOutputRecord(context.Background(), dest, 0)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(lockPath(dest))
	if err := l.Check(); !errors.Is(err, ErrLockLost) {
		t.Fatalf("deleted lock: %v", err)
	}
	l.Release()
}

// Spec: §6.6.2 (Locking) — a holder refreshes its lock every 2 seconds by a
// write and a flush through its descriptor, so a lock that a clock behind
// the file system would have left old stays fresh, and it still holds
// exactly the token; a refresh needs the token, so a lock replaced under
// the holder is not refreshed.
func TestRecordLock_RefreshKeepsTheLockFresh(t *testing.T) {
	t.Parallel()
	dest := t.TempDir()
	l, err := LockOutputRecord(context.Background(), dest, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	old := time.Now().Add(-30 * time.Second)
	if err := os.Chtimes(lockPath(dest), old, old); err != nil {
		t.Fatal(err)
	}
	time.Sleep(lockRefreshEvery + 700*time.Millisecond)
	fi, err := os.Stat(lockPath(dest))
	if err != nil || time.Since(fi.ModTime()) > 5*time.Second {
		t.Fatalf("lock mtime after a refresh: %v, %v", fi.ModTime(), err)
	}
	if b, _ := os.ReadFile(lockPath(dest)); string(b) != l.token {
		t.Fatalf("lock = %q", b)
	}
	if !l.stale(time.Now().Add(-time.Hour)) || l.stale(fi.ModTime()) {
		t.Fatal("stale judgment")
	}
}

// Spec: §6.6.2 (Locking) — a consumer that judges a lock stale and renames
// it puts back a lock that is not stale or that holds another token, and
// two consumers that wait on one lock both proceed in turn; the holders
// never overlap.
func TestRecordLock_PutBackAndConcurrentConsumers(t *testing.T) {
	t.Parallel()
	dest := t.TempDir()
	l, err := LockOutputRecord(context.Background(), dest, 0)
	if err != nil {
		t.Fatal(err)
	}
	probe := &RecordLock{dir: l.dir, path: l.path, staleAfter: DefaultLockStaleAfter}
	probe.takeIfStale()
	if l.Check() != nil {
		t.Fatal("a fresh lock was taken")
	}
	l.Release()

	var mu sync.Mutex
	holders, maxHolders := 0, 0
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			l, err := LockOutputRecord(ctx, dest, 0)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			holders++
			maxHolders = max(maxHolders, holders)
			mu.Unlock()
			time.Sleep(50 * time.Millisecond)
			if err := l.Check(); err != nil {
				t.Error(err)
			}
			mu.Lock()
			holders--
			mu.Unlock()
			l.Release()
		}()
	}
	wg.Wait()
	if maxHolders != 1 {
		t.Fatalf("%d holders at once", maxHolders)
	}
}
