package store

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"strings"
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

// runKeyFaults runs a migration on a fresh store from open for each
// statement of a clean run, failing that statement, and reports each
// faulted run that returned no error, and each store a clean run afterwards
// did not finish migrating.
func runKeyFaults(t *testing.T, open func(t *testing.T) Store, migrated func(t *testing.T, s Store) bool) (int, []string) {
	t.Helper()
	ctx := context.Background()
	t.Cleanup(func() { keyTxFault = nil })
	calls := 0
	keyTxFault = func(ex keyTx) keyTx { return keyFault{ex: ex, calls: &calls} }
	if _, err := open(t).MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
		t.Fatalf("clean run: %v", err)
	}
	total := calls
	var bad []string
	for at := 1; at <= total; at++ {
		s := open(t)
		calls = 0
		keyTxFault = func(ex keyTx) keyTx { return keyFault{ex: ex, calls: &calls, failAt: at} }
		_, err := s.MigrateKeys(ctx, true, VectorKeyTarget{})
		keyTxFault = nil
		if err == nil {
			bad = append(bad, fmt.Sprintf("statement %d: no error", at))
			continue
		}
		if _, err := s.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil || !migrated(t, s) {
			bad = append(bad, fmt.Sprintf("statement %d: resume %v", at, err))
		}
		if c, ok := s.(io.Closer); ok {
			_ = c.Close()
		}
	}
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
