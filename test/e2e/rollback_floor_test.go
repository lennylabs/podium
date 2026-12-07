package e2e

import (
	"database/sql"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
)

// rfObjects lists the tables, indexes, and data-migration records of a store,
// read through db with the dialect's catalog queries, so the read writes
// nothing.
func rfObjects(t *testing.T, driver, dsn string) string {
	t.Helper()
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	queries := []string{`SELECT type || ':' || name FROM sqlite_master ORDER BY 1`, `SELECT name FROM data_migrations ORDER BY 1`}
	if driver == "postgres" {
		queries = []string{
			`SELECT 'table:' || tablename FROM pg_tables WHERE schemaname = 'public' UNION ALL SELECT 'index:' || indexname FROM pg_indexes WHERE schemaname = 'public' ORDER BY 1`,
			`SELECT name FROM public.data_migrations ORDER BY 1`,
		}
	}
	var out []string
	for _, q := range queries {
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

// rfExec runs stmt on the store at dsn.
func rfExec(t *testing.T, driver, dsn, stmt string) {
	t.Helper()
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(stmt); err != nil {
		t.Fatal(err)
	}
}

// rfAssertRefused checks that every run exited non-zero with the floor
// refusal naming floor, the build's floor level, and the restore.
func rfAssertRefused(t *testing.T, runs map[string]cliResult, floor string) {
	t.Helper()
	var names []string
	for name := range runs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		r := runs[name]
		out := r.Stdout + r.Stderr
		if r.Exit == 0 || !strings.Contains(out, "config.store_from_newer_release: ") || !strings.Contains(out, "rollback floor "+floor) ||
			!strings.Contains(out, "floor level "+store.FloorLevel) || !strings.Contains(out, "restore the backup taken before the upgrade") {
			t.Errorf("%s exit=%d, want config.store_from_newer_release naming %s, the floor level, and the restore\n%s", name, r.Exit, floor, out)
		}
	}
}

// Spec: §13.4 (Rollback floors), §13.10, §6.10 — a start of the registry on
// the SQLite store of the default single-node layout records this build's
// floor. Once the store records a floor above the build's floor level, a
// start, layer-keys migrate, sign-stored-rows and its dry run, and podium
// admin migrate-to-standard with that store as its source or as its target
// exit non-zero with config.store_from_newer_release naming the floor, the
// floor level, and the restore, and neither store changes.
//
// Matrix: §6.10 (config.store_from_newer_release)
func TestRollbackFloor_SQLiteStoreAboveTheFloorLevelIsRefused(t *testing.T) {
	keyDir := t.TempDir()
	db := filepath.Join(keyDir, "podium.db")
	env := []string{"HOME=" + t.TempDir(), "PODIUM_REGISTRY_STORE=sqlite", "PODIUM_SQLITE_PATH=" + db,
		"PODIUM_SIGN=none", "PODIUM_SIGN_KEY_PATH=" + filepath.Join(keyDir, "sign.key"), "PODIUM_IDENTITY_PROVIDER=",
		"PODIUM_NO_EMBEDDINGS=true"}
	srv := startServerArgs(t, env, "serve", "--standalone")
	stopProc(srv.cmd)
	if got := rfObjects(t, "sqlite3", db); !strings.Contains(got, ","+store.FloorRecord()) {
		t.Fatalf("the first start recorded no floor: %s\n%s", got, srv.log())
	}
	rfExec(t, "sqlite3", db, `INSERT INTO data_migrations (name, applied_at) VALUES ('rollback-floor/99.0.0', '2026-12-06T00:00:00Z')`)
	target := filepath.Join(t.TempDir(), "target.db")
	loadSQLiteDumpFile(t, lkFixture("sqlite-0.7.0.sql"), target)
	rfExec(t, "sqlite3", target, `INSERT INTO data_migrations (name, applied_at) VALUES ('rollback-floor/99.0.0', '2026-12-06T00:00:00Z')`)
	source := filepath.Join(t.TempDir(), "source.db")
	loadSQLiteDumpFile(t, lkFixture("sqlite-0.7.0.sql"), source)
	before, beforeTarget := rfObjects(t, "sqlite3", db), rfObjects(t, "sqlite3", target)

	rfAssertRefused(t, map[string]cliResult{
		"start":          runPodium(t, "", env, "serve", "--standalone", "--bind", "127.0.0.1:0"),
		"layer-keys":     runPodium(t, "", env, "admin", "layer-keys", "migrate"),
		"dry run":        runServerBin(t, env, "sign-stored-rows", "--dry-run"),
		"run":            runServerBin(t, env, "sign-stored-rows"),
		"migrate source": runPodium(t, "", nil, "admin", "migrate-to-standard", "--source-sqlite", db, "--target-store", "sqlite", "--target-sqlite", filepath.Join(t.TempDir(), "t.db")),
		"migrate target": runPodium(t, "", nil, "admin", "migrate-to-standard", "--source-sqlite", source, "--target-store", "sqlite", "--target-sqlite", target),
	}, "99.0.0")
	if after := rfObjects(t, "sqlite3", db); after != before {
		t.Errorf("the refused runs changed the store:\n%s\nwant:\n%s", after, before)
	}
	if after := rfObjects(t, "sqlite3", target); after != beforeTarget {
		t.Errorf("the refused migration changed its target:\n%s\nwant:\n%s", after, beforeTarget)
	}
}

// Spec: §13.4 (Rollback floors), §6.10 — over a Postgres store that records
// a floor above the build's floor level, a start, layer-keys migrate, and
// sign-stored-rows exit non-zero with config.store_from_newer_release before
// the schema setup, so the public schema keeps exactly its tables, indexes,
// and records.
//
// Matrix: §6.10 (config.store_from_newer_release)
func TestRollbackFloor_PostgresStoreAboveTheFloorLevelIsRefused(t *testing.T) {
	dsn := lkPostgres(t, "")
	rfExec(t, "postgres", dsn, `CREATE TABLE public.data_migrations (name TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL);
		INSERT INTO public.data_migrations VALUES ('rollback-floor/99.0.0', now())`)
	before := rfObjects(t, "postgres", dsn)
	env := lkEnv(t, dsn)
	rfAssertRefused(t, map[string]cliResult{
		"start":      lkRefusedStart(t, env),
		"layer-keys": runPodium(t, "", env, "admin", "layer-keys", "migrate"),
		"dry run":    runServerBin(t, env, "sign-stored-rows", "--dry-run"),
	}, "99.0.0")
	if after := rfObjects(t, "postgres", dsn); after != before {
		t.Errorf("the refused runs changed the schema:\n%s\nwant:\n%s", after, before)
	}
}
