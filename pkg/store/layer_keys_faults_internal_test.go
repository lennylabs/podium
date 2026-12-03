package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// keyFault fails the failAt-th statement, counting from 1, of every handle a
// key-migration run issues statements through, and passes the others on. A
// failed QueryRow runs under a cancelled context, so its Scan reports the
// failure. A failAt of 0 fails nothing and counts the statements.
type keyFault struct {
	ex     keyTx
	calls  *int
	failAt int
}

func (f keyFault) fail() bool {
	*f.calls++
	return *f.calls == f.failAt
}

func (f keyFault) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	if f.fail() {
		return nil, errStatementFault
	}
	return f.ex.ExecContext(ctx, q, args...)
}

func (f keyFault) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	if f.fail() {
		return nil, errStatementFault
	}
	return f.ex.QueryContext(ctx, q, args...)
}

func (f keyFault) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	if f.fail() {
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		return f.ex.QueryRowContext(cancelled, q, args...)
	}
	return f.ex.QueryRowContext(ctx, q, args...)
}

// setKeyTxFault sets the statement hook of s, a *SQLite or a *Postgres, or
// clears it when fault is nil.
func setKeyTxFault(t *testing.T, s Store, fault func(keyTx) keyTx) {
	t.Helper()
	switch st := s.(type) {
	case *SQLite:
		st.keyTxFault = fault
	case *Postgres:
		st.keyTxFault = fault
	default:
		t.Fatalf("no statement hook on %T", s)
	}
}

// sweepSlots bounds how many positions of the fault sweeps run at once, so a
// sweep over Postgres holds at most that many of its databases and stores
// open together. PODIUM_TEST_PG_PARALLEL sets the bound, which defaults to
// GOMAXPROCS.
var sweepSlots = make(chan struct{}, sweepParallelism())

func sweepParallelism() int {
	if n, err := strconv.Atoi(os.Getenv("PODIUM_TEST_PG_PARALLEL")); err == nil && n > 0 {
		return n
	}
	return runtime.GOMAXPROCS(0)
}

// sweepPositions runs check for each position from 1 to total, each in a
// parallel subtest that holds one of sweepSlots until its cleanups finish,
// and returns the non-empty reports of check in position order. Each
// position opens its own store and sets that store's statement hook, so the
// positions share no state. A position that does not run check to its end, as
// a skipped or a failed subtest does not, fails t, so no position drops out
// of the sweep unnoticed.
func sweepPositions(t *testing.T, total int, check func(t *testing.T, at int) string) []string {
	t.Helper()
	reports := make([]string, total+1)
	var finished atomic.Int64
	t.Run("positions", func(t *testing.T) {
		for at := 1; at <= total; at++ {
			t.Run(strconv.Itoa(at), func(t *testing.T) {
				t.Parallel()
				sweepSlots <- struct{}{}
				// Registered first, so it runs after the cleanups that close
				// the position's store and drop its databases.
				t.Cleanup(func() { <-sweepSlots })
				reports[at] = check(t, at)
				finished.Add(1)
			})
		}
	})
	if n := finished.Load(); n != int64(total) {
		t.Errorf("%d of %d positions ran to the end", n, total)
	}
	var out []string
	for _, r := range reports[1:] {
		if r != "" {
			out = append(out, r)
		}
	}
	return out
}

// runKeyFaults runs a migration on a fresh store from open for each
// statement of a clean run, failing that statement, and reports each
// faulted run that returned no error, and each store a clean run afterwards
// did not finish migrating.
func runKeyFaults(t *testing.T, open func(t *testing.T) Store, migrated func(t *testing.T, s Store) bool) (int, []string) {
	t.Helper()
	ctx := context.Background()
	calls := 0
	clean := open(t)
	setKeyTxFault(t, clean, func(ex keyTx) keyTx { return keyFault{ex: ex, calls: &calls} })
	if _, err := clean.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
		t.Fatalf("clean run: %v", err)
	}
	total := calls
	bad := sweepPositions(t, total, func(t *testing.T, at int) string {
		s := open(t)
		calls := 0
		setKeyTxFault(t, s, func(ex keyTx) keyTx { return keyFault{ex: ex, calls: &calls, failAt: at} })
		_, err := s.MigrateKeys(ctx, true, VectorKeyTarget{})
		setKeyTxFault(t, s, nil)
		if err == nil {
			return fmt.Sprintf("statement %d: no error", at)
		}
		if _, err := s.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil || !migrated(t, s) {
			return fmt.Sprintf("statement %d: resume %v", at, err)
		}
		return ""
	})
	return total, bad
}

// Spec: §13.4 (Key migrations) — a run that fails at any statement, a read
// of the records, a check of a table's form, or a change of a key, reports
// the failure, records no part it did not commit, and the next run finishes
// the migration.
func TestLayerKeys_EveryStatementFailureIsReportedSQLite(t *testing.T) {
	for _, dump := range []string{"sqlite-0.7.0.sql", "sqlite-main.sql"} {
		t.Run(dump, func(t *testing.T) {
			open := func(t *testing.T) Store {
				s, err := OpenSQLite(loadSQLiteDump(t, dump))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = s.Close() })
				return s
			}
			migrated := func(t *testing.T, s Store) bool {
				return strings.HasPrefix(sqliteForm(t, s.(*SQLite)), newSQLiteForm+" records=[layer-copies-1,layer-keys-1,vector-keys-1]")
			}
			total, bad := runKeyFaults(t, open, migrated)
			if total < 10 || len(bad) != 0 {
				t.Errorf("%d statements; failures not reported or not resumed: %v", total, bad)
			}
		})
	}
}

// Spec: §13.4 (Key migrations) — the Postgres form of
// TestLayerKeys_EveryStatementFailureIsReportedSQLite, over the store with
// two tenants, attestation links, outbox rows, and overlap records.
func TestLayerKeys_EveryStatementFailureIsReportedPostgres(t *testing.T) {
	if os.Getenv("PODIUM_POSTGRES_DSN") == "" {
		t.Skip("PODIUM_POSTGRES_DSN unset")
	}
	open := func(t *testing.T) Store { return openPG(t, pgDatabase(t, "postgres-main.sql")) }
	migrated := func(t *testing.T, s Store) bool {
		return pgForm(t, s.(*Postgres)) == "layer-keys-1/acme=[] layer-keys-1/globex=[] layer-keys-1/public=[] transitional=[] "+
			"records=[layer-copies-1/acme,layer-copies-1/globex,layer-copies-1/public,layer-keys-1/acme,layer-keys-1/globex,layer-keys-1/public,"+
			"vector-keys-1/acme,vector-keys-1/globex,vector-keys-1/key]"
	}
	total, bad := runKeyFaults(t, open, migrated)
	if total < 20 || len(bad) != 0 {
		t.Errorf("%d statements; failures not reported or not resumed: %v", total, bad)
	}
}
