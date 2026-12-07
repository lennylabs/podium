package testpg

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

// Isolate is a no-op when PODIUM_POSTGRES_DSN is unset: it returns a no-op
// cleanup and leaves the variable empty, so a hermetic run is unaffected.
func TestIsolate_NoopWhenDSNUnset(t *testing.T) {
	t.Setenv(dsnEnv, "")
	cleanup := Isolate()
	if got := os.Getenv(dsnEnv); got != "" {
		t.Errorf("%s = %q, want empty (unchanged)", dsnEnv, got)
	}
	cleanup() // must not panic
}

// An unparsable DSN cannot be rewritten, so Isolate logs and leaves it unchanged.
func TestIsolate_FallsBackOnUnparsableDSN(t *testing.T) {
	const bad = "postgres://[::1" // unterminated IPv6 host, rejected by url.Parse
	t.Setenv(dsnEnv, bad)
	cleanup := Isolate()
	if got := os.Getenv(dsnEnv); got != bad {
		t.Errorf("%s = %q, want %q unchanged after a parse error", dsnEnv, got, bad)
	}
	cleanup()
}

// When the base server is unreachable, CREATE DATABASE fails; Isolate logs and
// falls back to the shared DSN so the suite still runs and self-skips on the
// unreachable backend.
func TestIsolate_FallsBackWhenCreateFails(t *testing.T) {
	const dsn = "postgres://podium:podium@127.0.0.1:1/podium?sslmode=disable"
	t.Setenv(dsnEnv, dsn)
	cleanup := Isolate()
	if got := os.Getenv(dsnEnv); got != dsn {
		t.Errorf("%s = %q, want the base DSN unchanged after CREATE failed", dsnEnv, got)
	}
	cleanup() // a best-effort drop against the unreachable server must not panic
}

// recordingTB stands in for a test that Database skips or registers a cleanup
// on. Skip records the reason and stops the call with errSkipped, as
// testing.T's Skip stops the test.
type recordingTB struct {
	testing.TB
	skipped  string
	logged   string
	cleanups []func()
}

var errSkipped = errors.New("skipped")

func (r *recordingTB) Helper()          {}
func (r *recordingTB) Skip(args ...any) { r.skipped = fmt.Sprint(args...); panic(errSkipped) }
func (r *recordingTB) Skipf(f string, args ...any) {
	r.skipped = fmt.Sprintf(f, args...)
	panic(errSkipped)
}
func (r *recordingTB) Logf(f string, args ...any) { r.logged = fmt.Sprintf(f, args...) }
func (r *recordingTB) Cleanup(f func())           { r.cleanups = append(r.cleanups, f) }
func (r *recordingTB) database() (dsn string) {
	defer func() {
		if p := recover(); p != nil && p != errSkipped {
			panic(p)
		}
	}()
	return Database(r)
}

// Database skips the test when PODIUM_POSTGRES_DSN is unset, is not a URL,
// or names a server that cannot create the database; otherwise it returns
// the new database's DSN and drops it at cleanup, logging a drop that fails.
func TestDatabase_SkipsAndDrops(t *testing.T) {
	prev := databaseExec
	t.Cleanup(func() { databaseExec = prev })
	cases := []struct {
		dsn  string
		exec func(string, string) error
		skip string
	}{
		{"", nil, "is not set"},
		{"postgres://[::1", nil, "is not a URL"},
		{"postgres://podium:podium@127.0.0.1:1/podium?sslmode=disable", func(string, string) error { return errors.New("unreachable") }, "create a database"},
	}
	for _, c := range cases {
		t.Setenv(dsnEnv, c.dsn)
		databaseExec = c.exec
		r := &recordingTB{TB: t}
		if dsn := r.database(); dsn != "" || !strings.Contains(r.skipped, c.skip) {
			t.Errorf("DSN %q: returned %q, skipped %q; want a skip naming %q", c.dsn, dsn, r.skipped, c.skip)
		}
	}
	t.Setenv(dsnEnv, "postgres://podium:podium@127.0.0.1:5432/podium?sslmode=disable")
	var stmts []string
	databaseExec = func(_ string, stmt string) error {
		stmts = append(stmts, stmt)
		if strings.HasPrefix(stmt, "DROP") {
			return errors.New("drop refused")
		}
		return nil
	}
	r := &recordingTB{TB: t}
	dsn := r.database()
	for _, f := range r.cleanups {
		f()
	}
	if !strings.Contains(dsn, "/podium_test_") || len(stmts) != 2 || !strings.HasPrefix(stmts[0], "CREATE DATABASE") ||
		!strings.Contains(r.logged, "DROP DATABASE") || r.skipped != "" {
		t.Errorf("returned %q, statements %q, logged %q, skipped %q; want a new database's DSN, CREATE then DROP, and the failed drop logged", dsn, stmts, r.logged, r.skipped)
	}
}
