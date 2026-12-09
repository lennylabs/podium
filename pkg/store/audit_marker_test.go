package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

// markerFault fails the insert of the audit marker, so a test can confirm
// that the floor record written beside it rolls back with it.
type markerFault struct{ keyTx }

func (f markerFault) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if len(args) > 0 && args[0] == DeploymentMarkerAuditSchema2 {
		return nil, errStatementFault
	}
	return f.keyTx.ExecContext(ctx, query, args...)
}

// records reports the floor record and the audit marker of s.
func markerRecords(t *testing.T, s Store) string {
	t.Helper()
	ctx := context.Background()
	floor, err1 := s.DataMigrationApplied(ctx, FloorRecord())
	marker, err2 := s.DataMigrationApplied(ctx, DeploymentMarkerAuditSchema2)
	if err1 != nil || err2 != nil {
		t.Fatalf("read records: %v %v", err1, err2)
	}
	return fmt.Sprintf("floor=%v marker=%v", floor, marker)
}

// sqliteDumpWith loads the named dump and runs stmts on it, and returns its
// path.
func sqliteDumpWith(t *testing.T, dump string, stmts ...string) string {
	t.Helper()
	path := loadSQLiteDump(t, dump)
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// Spec: §8.6 (Audit schema version), §13.4 (Rollback floors) — a new SQLite
// store writes the audit marker in the transaction of its first floor
// record, and a reopened store is no longer new and keeps the marker.
func TestAuditMarker_NewSQLiteStore(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "podium.db")
	s, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	newAtOpen := s.NewAtOpen()
	if _, err := s.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	first := markerRecords(t, s)
	_ = s.Close()
	s, err = OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	got := fmt.Sprintf("new=%v %s reopened new=%v %s", newAtOpen, first, s.NewAtOpen(), markerRecords(t, s))
	if want := "new=true floor=true marker=true reopened new=false floor=true marker=true"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
}

// Spec: §8.6 (Audit schema version) — a store that holds a data-migration
// record or a manifest row is not new, even with no artifact, and its floor
// record carries no marker; an empty store of a release before 0.5.0, which
// recorded no data migration, is new.
func TestAuditMarker_SQLiteNewness(t *testing.T) {
	ctx := context.Background()
	cases := map[string]struct {
		path string
		want bool
	}{
		"0.7.0 store":           {loadSQLiteDump(t, "sqlite-0.7.0.sql"), false},
		"empty store of 0.5.0":  {sqliteFloorFile(t, "content-hash-framing"), false},
		"rows, no records":      {sqliteDumpWith(t, "sqlite-0.7.0.sql", `DELETE FROM data_migrations`), false},
		"pre-0.5.0 empty store": {sqliteDumpWith(t, "sqlite-0.7.0.sql", `DELETE FROM data_migrations`, `DELETE FROM manifests`), true},
	}
	for name, c := range cases {
		s, err := OpenSQLite(c.path)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := s.NewAtOpen(); got != c.want {
			t.Errorf("%s: NewAtOpen = %v, want %v", name, got, c.want)
		}
		if err := s.RecordRollbackFloor(ctx, false); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got, want := markerRecords(t, s), fmt.Sprintf("floor=true marker=%v", c.want); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
		_ = s.Close()
	}
}

// Spec: §8.6 (Audit schema version) — an upgraded store records the marker
// only when the run asks for it, and the memory store, which keeps nothing
// across restarts, records it with its first floor.
func TestAuditMarker_RecordRollbackFloor(t *testing.T) {
	ctx := context.Background()
	s, err := OpenSQLite(loadSQLiteDump(t, "sqlite-0.7.0.sql"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if _, err := s.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	upgraded := markerRecords(t, s)
	if err := s.RecordRollbackFloor(ctx, true); err != nil {
		t.Fatal(err)
	}
	asked := markerRecords(t, s)
	m := NewMemory()
	if _, err := m.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	memMigrated := markerRecords(t, m)
	m2 := NewMemory()
	_ = m2.RecordRollbackFloor(ctx, false)
	got := fmt.Sprintf("upgraded %s; asked %s; memory %s new=%v; memory floor %s", upgraded, asked, memMigrated, m.NewAtOpen(), markerRecords(t, m2))
	if want := "upgraded floor=true marker=false; asked floor=true marker=true; memory floor=true marker=true new=true; memory floor floor=true marker=true"; got != want {
		t.Errorf("%s\nwant %s", got, want)
	}
}

// Spec: §8.6 (Audit schema version) — the marker and the first floor record
// commit in one transaction: a marker that cannot be written leaves no floor
// record, from a key-migration part and from RecordRollbackFloor.
func TestAuditMarker_SameTransactionAsTheFloor(t *testing.T) {
	ctx := context.Background()
	s := openTestSQLite(t)
	s.keyTxFault = func(ex keyTx) keyTx { return markerFault{ex} }
	_, migrateErr := s.MigrateKeys(ctx, true, VectorKeyTarget{})
	afterParts := markerRecords(t, s)
	floorErr := s.RecordRollbackFloor(ctx, false)
	got := fmt.Sprintf("migrate=%v %s floor=%v %s", errors.Is(migrateErr, errStatementFault), afterParts, errors.Is(floorErr, errStatementFault), markerRecords(t, s))
	if want := "migrate=true floor=false marker=false floor=true floor=false marker=false"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
}

// Spec: §8.6 (Audit schema version) — a newness read that fails refuses the
// open rather than deciding a version.
func TestAuditMarker_NewnessReadFailure(t *testing.T) {
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if _, err := sqliteNewAtOpen(db); err == nil {
		t.Error("newness read on a closed handle succeeded")
	}
	if _, err := tableHoldsRow(db, "data_migrations"); err == nil {
		t.Error("row read on a closed handle succeeded")
	}
}

// Spec: §8.6 (Audit schema version), §13.4 (Rollback floors) — on Postgres,
// a new database writes the marker with its first floor record, an upgraded
// one does not, and a database with a manifest row in an org schema and no
// data-migration record is not new.
func TestAuditMarker_Postgres(t *testing.T) {
	ctx := context.Background()
	fresh, err := OpenPostgres(pgDatabase(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fresh.Close() })
	if _, err := fresh.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	upgraded, err := OpenPostgres(pgDatabase(t, "postgres-0.7.0.sql"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	if _, err := upgraded.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	legacyDSN := pgDatabase(t, "")
	db, err := sql.Open("postgres", legacyDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`CREATE SCHEMA org_acme; CREATE TABLE org_acme.manifests (artifact_id TEXT); INSERT INTO org_acme.manifests VALUES ('a')`); err != nil {
		t.Fatal(err)
	}
	legacy, err := OpenPostgres(legacyDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = legacy.Close() })
	if err := legacy.RecordRollbackFloor(ctx, false); err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprintf("fresh new=%v %s; upgraded new=%v %s; legacy new=%v %s",
		fresh.NewAtOpen(), markerRecords(t, fresh), upgraded.NewAtOpen(), markerRecords(t, upgraded), legacy.NewAtOpen(), markerRecords(t, legacy))
	if want := "fresh new=true floor=true marker=true; upgraded new=false floor=true marker=false; legacy new=false floor=true marker=false"; got != want {
		t.Errorf("%s\nwant %s", got, want)
	}
}

// Spec: §8.6 (Audit schema version) — a floor write that cannot begin its
// transaction, or whose marker insert fails, records neither record, on
// SQLite and on Postgres; a Postgres newness read that fails refuses.
func TestAuditMarker_FloorWriteFailures(t *testing.T) {
	ctx := context.Background()
	closed := openTestSQLite(t)
	_ = closed.Close()
	if err := closed.RecordRollbackFloor(ctx, true); err == nil {
		t.Error("SQLite floor write on a closed store succeeded")
	}
	p, err := OpenPostgres(pgDatabase(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	p.keyTxFault = func(ex keyTx) keyTx { return markerFault{ex} }
	faulted := p.RecordRollbackFloor(ctx, true)
	got := fmt.Sprintf("fault=%v %s", errors.Is(faulted, errStatementFault), markerRecords(t, p))
	if want := "fault=true floor=false marker=false"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
	db, err := sql.Open("postgres", pgDatabase(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if _, err := postgresNewAtOpen(db); err == nil {
		t.Error("Postgres newness read on a closed handle succeeded")
	}
	_ = p.Close()
	if err := p.RecordRollbackFloor(ctx, true); err == nil {
		t.Error("Postgres floor write on a closed store succeeded")
	}
}

// Spec: §8.6 (Audit schema version), §13.4 (Rollback floors) — the floor a
// part in a vector database of its own records outside its part
// transaction commits in one transaction with the audit marker of a store
// that was new at open: a marker that cannot be written leaves no floor
// record either.
func TestAuditMarker_FloorOutsideAPartIsOneTransaction(t *testing.T) {
	ctx := context.Background()
	s := openTestSQLite(t)
	if !s.NewAtOpen() {
		t.Fatal("a fresh store is not new at open")
	}
	s.keyTxFault = func(ex keyTx) keyTx { return markerFault{ex} }
	err := s.recordFloorNow(ctx)
	got := fmt.Sprintf("fault=%v %s", errors.Is(err, errStatementFault), markerRecords(t, s))
	s.keyTxFault = nil
	err = s.recordFloorNow(ctx)
	got += fmt.Sprintf("; retry=%v %s", err, markerRecords(t, s))
	if want := "fault=true floor=false marker=false; retry=<nil> floor=true marker=true"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
	// The Postgres form, on a database of the test's own; it skips without
	// PODIUM_POSTGRES_DSN.
	t.Run("postgres", func(t *testing.T) {
		p, err := OpenPostgres(pgDatabase(t, ""))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = p.Close() })
		p.keyTxFault = func(ex keyTx) keyTx { return markerFault{ex} }
		err = p.recordFloorNow(ctx)
		if got := fmt.Sprintf("fault=%v %s", errors.Is(err, errStatementFault), markerRecords(t, p)); got != "fault=true floor=false marker=false" {
			t.Errorf("%s, want fault=true floor=false marker=false", got)
		}
	})
}
