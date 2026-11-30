package materialize

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	mrand "math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/lennylabs/podium/internal/duration"
)

// This file holds the lock of the output record (§6.6.2 Locking). Several
// consumers, podium sync, podium-mcp, and the SDKs, can write one
// destination, and each reads the record, writes its output, and replaces
// the record. The lock is a file created with an exclusive create that
// holds a random token; its holder refreshes it every 2 seconds by a write
// and a flush through the descriptor that created it, so the file system
// stamps the time, and another consumer takes it over once its modification
// time is more than the staleness limit behind that of a probe file it
// creates beside it. No clock of a consumer enters the comparison.

// OutputLockPath is the lock of the output record below a destination root.
const OutputLockPath = ".podium/outputs.json.lock"

// LockStaleAfterSetting raises the staleness limit of the lock.
const LockStaleAfterSetting = "PODIUM_LOCK_STALE_AFTER"

// DefaultLockStaleAfter is the staleness limit, and the floor of
// PODIUM_LOCK_STALE_AFTER.
const DefaultLockStaleAfter = 10 * time.Second

// lockRefreshEvery is the interval of a holder's refresh, whatever the
// staleness limit, so the lock of a holder that keeps refreshing is never
// stale.
const lockRefreshEvery = 2 * time.Second

// ErrLockLost reports a holder that found no lock or another token at one of
// its reads, or whose refresh failed. It writes nothing further.
var ErrLockLost = errors.New("the lock of the output record was taken by another consumer")

// ErrLockNotRegular reports a lock path that holds something other than a
// regular file: a symbolic link, which a repository can commit, a FIFO, or
// a device. The consumer reads nothing through it and fails its call.
var ErrLockNotRegular = errors.New("the lock of the output record is not a regular file")

// ErrLockTimeout reports a lock that outlasted the deadline of the call.
var ErrLockTimeout = errors.New("the lock of the output record outlasted the deadline")

// ReadLockStaleAfter reads PODIUM_LOCK_STALE_AFTER: surrounding white space
// is removed, an empty value is the default of 10 seconds, and a value that
// does not parse as a duration of at least 10 seconds is an error that a
// consumer reports with config.invalid at its start, naming the variable.
// Every consumer validates it, also one whose policy takes no lock.
//
// Spec: §6.6.2 (Locking), §13.12
func ReadLockStaleAfter(getenv func(string) string) (time.Duration, error) {
	raw := strings.TrimSpace(getenv(LockStaleAfterSetting))
	if raw == "" {
		return DefaultLockStaleAfter, nil
	}
	d, err := duration.Parse(raw)
	if err != nil || d < DefaultLockStaleAfter {
		return 0, fmt.Errorf("config.invalid: %s must be a duration of at least %s, got %q", LockStaleAfterSetting, DefaultLockStaleAfter, raw)
	}
	return d, nil
}

// RecordLock is a held lock of the output record of one destination.
type RecordLock struct {
	dir, path, token string
	staleAfter       time.Duration
	// mu guards f and lost. f is the descriptor that created the lock, held
	// open while the lock is held, so on Windows no other process can
	// rename or delete the lock of a living holder.
	mu   sync.Mutex
	f    *os.File
	lost error
	stop chan struct{}
	done chan struct{}
}

// LockOutputRecord takes the lock of the output record of destination. It
// waits for a lock that another consumer holds, polling every 200 to 500
// milliseconds, takes over a lock whose modification time is more than
// staleAfter behind that of a fresh probe file, and returns ErrLockTimeout
// when ctx ends first.
//
// Spec: §6.6.2 (Locking)
func LockOutputRecord(ctx context.Context, destination string, staleAfter time.Duration) (*RecordLock, error) {
	if staleAfter < DefaultLockStaleAfter {
		staleAfter = DefaultLockStaleAfter
	}
	if err := CheckStateFile(destination, OutputLockPath); err != nil {
		return nil, err
	}
	dir := filepath.Join(destination, ".podium")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	l := &RecordLock{dir: dir, path: filepath.Join(destination, filepath.FromSlash(OutputLockPath)), staleAfter: staleAfter}
	for {
		ok, err := l.tryCreate()
		if err != nil {
			return nil, err
		}
		if ok {
			l.stop, l.done = make(chan struct{}), make(chan struct{})
			go l.refreshLoop()
			return l, nil
		}
		// Spec: §6.6.2 (Locking) — a lock that is not a regular file is
		// never read through, and fails the call.
		if _, _, err := readLock(l.path); errors.Is(err, ErrLockNotRegular) {
			return nil, err
		}
		l.takeIfStale()
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: %s", ErrLockTimeout, l.path)
		case <-time.After(time.Duration(200+mrand.IntN(301)) * time.Millisecond):
		}
	}
}

// tryCreate creates the lock with an exclusive create and writes a new
// token. It reports false when the lock exists.
func (l *RecordLock) tryCreate() (bool, error) {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	token := newToken()
	// A write and a flush to a regular file this call just created fail
	// only on an I/O error of the destination, which no test arranges.
	if _, err := f.WriteAt([]byte(token), 0); err != nil {
		_ = f.Close()
		_ = os.Remove(l.path)
		return false, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(l.path)
		return false, err
	}
	l.f, l.token = f, token
	return true, nil
}

// newToken returns 32 lowercase hexadecimal characters.
func newToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// readLock reads the token and the modification time of the file at p
// through an open descriptor, which revalidates the attributes on NFS and
// queries the server on SMB, and closes it before returning.
func readLock(p string) (string, time.Time, error) {
	f, err := openLockFile(p)
	if err != nil {
		if errors.Is(err, syscallELOOP) {
			return "", time.Time{}, fmt.Errorf("%w: %s", ErrLockNotRegular, p)
		}
		return "", time.Time{}, err
	}
	defer func() { _ = f.Close() }()
	// Stat and a bounded read of an open descriptor fail only on an I/O
	// error, which no test arranges.
	fi, err := f.Stat()
	if err != nil {
		return "", time.Time{}, err
	}
	if !fi.Mode().IsRegular() {
		return "", time.Time{}, fmt.Errorf("%w: %s", ErrLockNotRegular, p)
	}
	b, err := io.ReadAll(io.LimitReader(f, 64))
	if err != nil {
		return "", time.Time{}, err
	}
	return string(b), fi.ModTime(), nil
}

// probeTime creates a probe file in the directory of the lock and returns
// the modification time that the file system gave it.
func (l *RecordLock) probeTime() (time.Time, error) {
	p := filepath.Join(l.dir, "outputs.json.probe-"+newToken())
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if err != nil {
		return time.Time{}, err
	}
	defer func() { _ = os.Remove(p) }()
	// The write, flush, and Stat of the probe this call created fail only
	// on an I/O error, which no test arranges.
	_, werr := f.Write([]byte{'p'})
	serr := f.Sync()
	fi, err := f.Stat()
	_ = f.Close()
	if err := errors.Join(werr, serr, err); err != nil {
		return time.Time{}, err
	}
	return fi.ModTime(), nil
}

// stale reports whether a lock last stamped at mtime is more than the
// staleness limit behind a fresh probe file.
func (l *RecordLock) stale(mtime time.Time) bool {
	now, err := l.probeTime()
	return err == nil && now.Sub(mtime) > l.staleAfter
}

// takeIfStale takes over a stale lock: it reads the token, renames the lock
// to a name of its own, and reads the renamed file against a new probe.
// Where the token is the one judged stale and the file is still stale, it
// deletes the renamed file, and the caller creates the lock. Otherwise it
// moved the fresh lock of another consumer, or a holder refreshed the lock
// after the judgment, and it puts the lock back with a hard link, which
// replaces no file, and deletes the renamed file. A rename that fails, as
// it does on Windows while a holder or a reader has the lock open, means
// that the lock is in use.
func (l *RecordLock) takeIfStale() {
	token, mtime, err := readLock(l.path)
	if err != nil || !l.stale(mtime) {
		return
	}
	l.takeOver(token)
}

// takeOver renames the lock that takeIfStale judged stale with token, and
// deletes it where the renamed file still holds token and is still stale;
// otherwise it puts the lock back with a hard link, which replaces no file.
func (l *RecordLock) takeOver(token string) {
	moved := filepath.Join(l.dir, "outputs.json.lock.take-"+newToken())
	// A rename fails when another consumer took or removed the lock since
	// it was read, or on Windows while a holder or a reader has it open;
	// either way the lock is in use, and the caller waits.
	if err := os.Rename(l.path, moved); err != nil {
		return
	}
	got, mtime2, err := readLock(moved)
	if err == nil && got == token && l.stale(mtime2) {
		_ = os.Remove(moved)
		return
	}
	_ = os.Link(moved, l.path)
	_ = os.Remove(moved)
}

// refreshLoop refreshes the lock every 2 seconds until Release stops it.
func (l *RecordLock) refreshLoop() {
	defer close(l.done)
	t := time.NewTicker(lockRefreshEvery)
	defer t.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-t.C:
			if err := l.refresh(); err != nil {
				return
			}
		}
	}
}

// refresh reads the token and writes it again at offset 0 through the
// descriptor that created the lock, then flushes that descriptor, so the
// file system stamps the time. Any error counts as a lost lock.
func (l *RecordLock) refresh() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lost != nil {
		return l.lost
	}
	if err := l.checkTokenLocked(); err != nil {
		return err
	}
	if _, err := l.f.WriteAt([]byte(l.token), 0); err != nil {
		l.lost = fmt.Errorf("%w: refresh: %v", ErrLockLost, err)
		return l.lost
	}
	// A flush after a successful write fails only on an I/O error, which
	// no test arranges.
	if err := l.f.Sync(); err != nil {
		l.lost = fmt.Errorf("%w: refresh: %v", ErrLockLost, err)
		return l.lost
	}
	return nil
}

// checkTokenLocked reads the token of the lock; l.mu is held.
func (l *RecordLock) checkTokenLocked() error {
	got, _, err := readLock(l.path)
	if err != nil || got != l.token {
		l.lost = fmt.Errorf("%w: %s", ErrLockLost, l.path)
		return l.lost
	}
	return nil
}

// Check reads the token of the lock. A holder calls it before each output
// file it writes, before each removal, and before it replaces the record;
// a holder that finds no lock or another token has lost the lock, writes
// nothing further, and fails its call.
//
// Spec: §6.6.2 (Locking)
func (l *RecordLock) Check() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lost != nil {
		return l.lost
	}
	return l.checkTokenLocked()
}

// Release stops the refresh, and deletes the lock when it still holds the
// token. A holder that lost the lock leaves the lock of the other consumer
// in place. A delete that fails because another process holds the file
// open, as a Windows reader does, is retried after 50 to 200 milliseconds,
// with a refresh every 2 seconds, until it succeeds or the staleness limit
// has passed since the first failure; the lock is then left to become
// stale, and the call keeps its outcome.
//
// Spec: §6.6.2 (Locking)
func (l *RecordLock) Release() {
	close(l.stop)
	<-l.done
	l.mu.Lock()
	lost := l.lost != nil || l.checkTokenLocked() != nil
	_ = l.f.Close()
	l.mu.Unlock()
	if lost {
		return
	}
	deadline := time.Now().Add(l.staleAfter)
	lastRefresh := time.Now()
	for {
		err := os.Remove(l.path)
		if err == nil || errors.Is(err, fs.ErrNotExist) || time.Now().After(deadline) {
			return
		}
		time.Sleep(time.Duration(50+mrand.IntN(151)) * time.Millisecond)
		if time.Since(lastRefresh) >= lockRefreshEvery {
			// The lock read just above held the token; a refresh of it
			// fails only when another process removes it in between.
			if refreshByOpen(l.path, l.token) != nil {
				return
			}
			lastRefresh = time.Now()
		}
		if got, _, err := readLock(l.path); err != nil || got != l.token {
			return
		}
	}
}

// refreshByOpen refreshes the lock through a descriptor that it opens for
// the refresh and closes after it, which a holder uses while its delete is
// retried.
func refreshByOpen(p, token string) error {
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	// A write to a regular file opened for writing fails only on an I/O
	// error, which no test arranges.
	if _, err := f.WriteAt([]byte(token), 0); err != nil {
		return err
	}
	return f.Sync()
}
