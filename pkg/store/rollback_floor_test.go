package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// withBuildFloor stands in for a build of another release for the rest of
// the test. Tests that call it do not run in parallel, because the checks of
// every store read buildFloor.
func withBuildFloor(t *testing.T, floor, level string) {
	t.Helper()
	saved := buildFloor
	buildFloor.floor, buildFloor.level = floor, level
	t.Cleanup(func() { buildFloor = saved })
}

// Spec: §13.4 (Rollback floors) — the build's floor and floor level are
// versions written MAJOR.MINOR.PATCH, the floor never exceeds the level, and
// the record is named rollback-floor/ followed by the floor.
func TestRollbackFloor_BuildValues(t *testing.T) {
	floor, ferr := parseFloor(RollbackFloor)
	level, lerr := parseFloor(FloorLevel)
	if ferr != nil || lerr != nil {
		t.Fatalf("floor %q: %v, level %q: %v", RollbackFloor, ferr, FloorLevel, lerr)
	}
	if checkFloorRecords([]string{floorRecordPrefix + RollbackFloor}, FloorLevel) != nil {
		t.Errorf("floor %s exceeds floor level %s (%v, %v)", RollbackFloor, FloorLevel, floor, level)
	}
	if got := FloorRecord(); got != "rollback-floor/"+RollbackFloor || BuildFloorLevel() != FloorLevel {
		t.Errorf("record %q level %q", got, BuildFloorLevel())
	}
}

// Spec: §13.4 (Rollback floors), §6.10 — a store opens when it records no
// floor, or floors at or below the build's floor level, and is refused with
// config.store_from_newer_release naming the highest floor above the level
// and every record whose version is not MAJOR.MINOR.PATCH. Versions compare
// number by number.
func TestRollbackFloor_CheckRecords(t *testing.T) {
	cases := []struct {
		names []string
		level string
		want  string
	}{
		{nil, "0.8.0", "open"},
		{[]string{"layer-keys-1", "content-hash-framing"}, "0.8.0", "open"},
		{[]string{"rollback-floor/0.8.0"}, "0.8.0", "open"},
		{[]string{"rollback-floor/0.6.0", "rollback-floor/0.8.0"}, "0.8.0", "open"},
		{[]string{"rollback-floor/0.8.1"}, "0.8.0", "highest=0.8.1 unparsable=[]"},
		{[]string{"rollback-floor/0.9.0", "rollback-floor/0.10.0", "rollback-floor/0.9.9"}, "0.9.9", "highest=0.10.0 unparsable=[]"},
		{[]string{"rollback-floor/1.0.0", "rollback-floor/0.99.0"}, "0.8.0", "highest=1.0.0 unparsable=[]"},
		{[]string{"rollback-floor/v0.9.0", "rollback-floor/0.9", "rollback-floor/0.9.0-rc.1", "rollback-floor/0.9.0+b", "rollback-floor/08.0.0", "rollback-floor/"},
			"0.8.0", "highest= unparsable=[rollback-floor/ rollback-floor/0.9 rollback-floor/0.9.0+b rollback-floor/0.9.0-rc.1 rollback-floor/08.0.0 rollback-floor/v0.9.0]"},
		{[]string{"rollback-floor/next", "rollback-floor/2.0.0"}, "0.8.0", "highest=2.0.0 unparsable=[rollback-floor/next]"},
	}
	for _, c := range cases {
		err := checkFloorRecords(c.names, c.level)
		got := "open"
		var floor *FloorError
		if errors.As(err, &floor) {
			got = fmt.Sprintf("highest=%s unparsable=%v", floor.Highest, floor.Unparsable)
			if !errors.Is(err, ErrStoreFromNewerRelease) || floor.Level != c.level {
				t.Errorf("%v: %v does not unwrap to the sentinel or names level %q", c.names, err, floor.Level)
			}
		} else if err != nil {
			got = err.Error()
		}
		if got != c.want {
			t.Errorf("%v at level %s: %s, want %s", c.names, c.level, got, c.want)
		}
	}
	if err := checkFloorRecords(nil, "0.8"); err == nil || errors.Is(err, ErrStoreFromNewerRelease) {
		t.Errorf("a floor level that does not parse: %v, want a plain error", err)
	}
}

// Spec: §13.4 (Rollback floors) — the refusal names the floor or the records
// and the build's floor level, says "above" only of a floor that parsed, and
// Floor gives the version to reach.
func TestRollbackFloor_ErrorText(t *testing.T) {
	both := &FloorError{Highest: "0.9.0", Unparsable: []string{"rollback-floor/next"}, Level: "0.8.0"}
	only := &FloorError{Unparsable: []string{"rollback-floor/next"}, Level: "0.8.0"}
	got := strings.Join([]string{both.Error(), both.Floor(), only.Subject(), only.Floor()}, "\n")
	want := strings.Join([]string{
		"store: the store records a key migration or a rollback floor this build does not know: the rollback floor 0.9.0, above this build's floor level 0.8.0, and the floor record rollback-floor/next, whose version does not parse as MAJOR.MINOR.PATCH",
		"0.9.0",
		"the floor record rollback-floor/next, whose version does not parse as MAJOR.MINOR.PATCH; this build's floor level is 0.8.0",
		"rollback-floor/next",
	}, "\n")
	if got != want {
		t.Errorf("refusal texts:\n%s\nwant:\n%s", got, want)
	}
}

// sqliteFloorFile writes a SQLite file that holds only a table of completed
// data migrations with records, as a store that a later release wrote holds
// them, and returns its path.
func sqliteFloorFile(t *testing.T, records ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "podium.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`CREATE TABLE data_migrations (name TEXT PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		if _, err := db.Exec(`INSERT INTO data_migrations (name, applied_at) VALUES (?, '2026-12-06T00:00:00Z')`, r); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// sqliteObjects lists the tables and indexes of the SQLite file at path and
// its data-migration records, read without the store.
func sqliteObjects(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var out []string
	for _, q := range []string{`SELECT type || ':' || name FROM sqlite_master ORDER BY type, name`, `SELECT name FROM data_migrations ORDER BY name`} {
		rows, err := db.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		_ = rows.Close()
	}
	return strings.Join(out, ",")
}

// Spec: §13.4 (Rollback floors), §6.10 — an open of a SQLite store that
// records a floor above the build's floor level, or a floor record that does
// not parse, is refused before the schema setup, so the file keeps exactly
// its tables, indexes, and records; a floor equal to the level opens and
// runs the schema setup.
//
// Matrix: §6.10 (config.store_from_newer_release)
func TestRollbackFloor_SQLiteOpenRefusesBeforeTheSchemaSetup(t *testing.T) {
	for _, records := range [][]string{{"rollback-floor/0.8.0", "rollback-floor/99.0.0"}, {"rollback-floor/next"}} {
		path := sqliteFloorFile(t, records...)
		before := sqliteObjects(t, path)
		s, err := OpenSQLite(path)
		var floor *FloorError
		if s != nil || !errors.As(err, &floor) || !errors.Is(err, ErrStoreFromNewerRelease) {
			t.Fatalf("%v: open = %v, %v; want the floor refusal", records, s, err)
		}
		if after := sqliteObjects(t, path); after != before {
			t.Errorf("%v: the refused open changed the file:\n%s\nwant:\n%s", records, after, before)
		}
	}
	path := sqliteFloorFile(t, "rollback-floor/"+FloorLevel)
	s, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("a store at the build's floor level: %v", err)
	}
	_ = s.Close()
	if objects := sqliteObjects(t, path); !strings.Contains(objects, "table:manifests") {
		t.Errorf("the open at the floor level ran no schema setup: %s", objects)
	}
}

// pgPublicObjects lists the tables and indexes of the public schema of the
// database at dsn and its data-migration records.
func pgPublicObjects(t *testing.T, dsn string) string {
	t.Helper()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var out []string
	for _, q := range []string{
		`SELECT 'table:' || tablename FROM pg_tables WHERE schemaname = 'public' UNION ALL SELECT 'index:' || indexname FROM pg_indexes WHERE schemaname = 'public' ORDER BY 1`,
		`SELECT name FROM public.data_migrations ORDER BY name`,
	} {
		rows, err := db.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		_ = rows.Close()
	}
	return strings.Join(out, ",")
}

// Spec: §13.4 (Rollback floors), §6.10 — the Postgres open refuses a floor
// above the build's floor level before the schema setup, so the public
// schema keeps exactly its tables, indexes, and records; a floor equal to
// the level opens.
//
// Matrix: §6.10 (config.store_from_newer_release)
func TestRollbackFloor_PostgresOpenRefusesBeforeTheSchemaSetup(t *testing.T) {
	dsn := pgDatabase(t, "")
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`CREATE TABLE public.data_migrations (name TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL);
		INSERT INTO public.data_migrations VALUES ('rollback-floor/99.0.0', now()), ('layer-copies-9', now())`); err != nil {
		t.Fatal(err)
	}
	before := pgPublicObjects(t, dsn)
	p, err := OpenPostgres(dsn)
	var floor *FloorError
	if p != nil || !errors.As(err, &floor) || floor.Highest != "99.0.0" {
		t.Fatalf("open = %v, %v; want the floor refusal naming 99.0.0", p, err)
	}
	if after := pgPublicObjects(t, dsn); after != before {
		t.Errorf("the refused open changed the schema:\n%s\nwant:\n%s", after, before)
	}
	if _, err := db.Exec(`DELETE FROM public.data_migrations; INSERT INTO public.data_migrations VALUES ('rollback-floor/` + FloorLevel + `', now())`); err != nil {
		t.Fatal(err)
	}
	p, err = OpenPostgres(dsn)
	if err != nil {
		t.Fatalf("a store at the build's floor level: %v", err)
	}
	_ = p.Close()
}

// Spec: §13.4 (Rollback floors) — a key-migration part records the floor in
// its own transaction: a run refused because a part must change the store
// records none, and the run that migrates records it with its first part.
func TestRollbackFloor_KeyMigrationPartsRecordTheFloor(t *testing.T) {
	ctx := context.Background()
	stores := map[string]func(t *testing.T) Store{
		"sqlite": func(t *testing.T) Store {
			s, err := OpenSQLite(loadSQLiteDump(t, "sqlite-0.7.0.sql"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			return s
		},
		"postgres": func(t *testing.T) Store {
			p, err := OpenPostgres(pgDatabase(t, "postgres-0.7.0.sql"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = p.Close() })
			return p
		},
	}
	for name, open := range stores {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			_, refused := s.MigrateKeys(ctx, false, VectorKeyTarget{})
			afterRefusal, err1 := s.DataMigrationApplied(ctx, FloorRecord())
			_, err := s.MigrateKeys(ctx, true, VectorKeyTarget{})
			afterRun, err2 := s.DataMigrationApplied(ctx, FloorRecord())
			got := fmt.Sprintf("refused=%v floor=%v run=%v floor=%v reads=%v %v",
				errors.Is(refused, ErrLayerKeysMigrationRequired), afterRefusal, err, afterRun, err1, err2)
			if want := "refused=true floor=false run=<nil> floor=true reads=<nil> <nil>"; got != want {
				t.Errorf("%s, want %s", got, want)
			}
		})
	}
}

// Spec: §13.4 (Rollback floors) — a store that a build of a later floor
// release wrote is refused by this build, and the memory store records the
// floor with the parts it commits.
func TestRollbackFloor_LaterReleaseRefusesThisBuild(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "podium.db")
	func() {
		withBuildFloor(t, "0.8.1", "0.8.1")
		s, err := OpenSQLite(path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Close() }()
		if _, err := s.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
			t.Fatal(err)
		}
		m := NewMemory()
		if _, err := m.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
			t.Fatal(err)
		}
		if ok, _ := m.DataMigrationApplied(ctx, "rollback-floor/0.8.1"); !ok {
			t.Error("the memory store recorded no floor with its parts")
		}
	}()
	buildFloor.floor, buildFloor.level = RollbackFloor, FloorLevel
	_, err := OpenSQLite(path)
	var floor *FloorError
	if !errors.As(err, &floor) || floor.Highest != "0.8.1" || floor.Level != FloorLevel {
		t.Errorf("open by this build = %v; want the refusal naming 0.8.1", err)
	}
}

// Spec: §13.4 (Rollback floors) — a part in a vector database of its own
// records the floor in the metadata store before that database commits, and
// a floor that cannot be recorded stops the part.
func TestRollbackFloor_SeparateVectorPartRecordsTheFloorFirst(t *testing.T) {
	ctx := context.Background()
	s := openTestSQLite(t)
	keys := &scriptedKeys{index: true}
	changes, err := runCopiesTable(ctx, KeyMigrationLayerCopies, true, VectorTable{Migrator: keys}, s.recordFloorNow)
	recorded, rerr := s.DataMigrationApplied(ctx, FloorRecord())
	failing := &scriptedKeys{index: true}
	_, failed := runCopiesTable(ctx, KeyMigrationLayerCopies, true, VectorTable{Migrator: failing},
		func(context.Context) error { return errStatementFault })
	got := fmt.Sprintf("changes=%v err=%v floor=%v %v failed=%v", changes, err, recorded, rerr, errors.Is(failed, errStatementFault))
	if want := "changes=[" + changeVectorTransitionalIndex + "] err=<nil> floor=true <nil> failed=true"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
}

// Spec: §13.4 (Rollback floors) — an open whose floor read fails, and a
// floor record that cannot be written, report the failure rather than
// treating the store as unfloored.
func TestRollbackFloor_ReadAndWriteFailuresAreReported(t *testing.T) {
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	missing := refuseFloorAtOpen(db, `SELECT 1`, "no_such_table")
	_ = db.Close()
	closed := refuseFloorAtOpen(db, sqliteFloorTableExists, "data_migrations")
	write := recordFloor(context.Background(), scriptedTx{}, `?`, false)
	for name, err := range map[string]error{"missing table": missing, "closed handle": closed, "write": write} {
		if err == nil || errors.Is(err, ErrStoreFromNewerRelease) || !strings.Contains(err.Error(), "rollback floor") {
			t.Errorf("%s: %v; want a plain error naming the rollback floor", name, err)
		}
	}
}
