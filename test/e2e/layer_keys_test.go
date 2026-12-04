package e2e

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness/cmdharness"
	"github.com/lennylabs/podium/pkg/store"
)

// lkFixture is the path of a store dump under pkg/store/testdata/layerkeys.
func lkFixture(name string) string {
	return filepath.Join("..", "..", "pkg", "store", "testdata", "layerkeys", name)
}

// lkPostgres creates an empty database on the server of PODIUM_POSTGRES_DSN,
// runs the dump lkFixture(dump) in it unless dump is empty, and returns its
// DSN. It skips without PODIUM_POSTGRES_DSN and drops the database on cleanup.
func lkPostgres(t *testing.T, dump string) string {
	t.Helper()
	base := ruSkipIfNoPostgres(t)
	admin, err := sql.Open("postgres", base)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close() }()
	name := fmt.Sprintf("podium_e2e_lk_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		t.Skipf("create a database: %v", err)
	}
	t.Cleanup(func() {
		if a, err := sql.Open("postgres", base); err == nil {
			_, _ = a.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)")
			_ = a.Close()
		}
	})
	slash := strings.LastIndex(base, "/")
	rest := ""
	if q := strings.Index(base[slash:], "?"); q >= 0 {
		rest = base[slash+q:]
	}
	dsn := base[:slash+1] + name + rest
	if dump != "" {
		body, err := os.ReadFile(lkFixture(dump))
		if err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("postgres", dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		if _, err := db.Exec(string(body)); err != nil {
			t.Fatalf("load %s: %v", dump, err)
		}
	}
	return dsn
}

// lkRecords lists the key-migration records of the store at dsn.
func lkRecords(t *testing.T, dsn string) string {
	t.Helper()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Query(`SELECT name FROM public.data_migrations WHERE name LIKE 'layer-keys-%' OR name LIKE 'vector-keys-%' OR name LIKE 'layer-copies-%' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	return "[" + strings.Join(names, " ") + "]"
}

// lkEnv is the environment of a standard start over the Postgres store at
// dsn.
func lkEnv(t *testing.T, dsn string) []string {
	t.Helper()
	_, pemPath := injKeyPair(t)
	return ruUpgradedEnv(t, dsn, injSeedRuntimeKeys(t, pemPath))
}

// lkStart runs one start of the registry and returns its exit status and
// output; a start that serves is stopped once it reports its listener.
func lkRefusedStart(t *testing.T, env []string) cliResult {
	t.Helper()
	return runPodium(t, "", env, "serve", "--bind", "127.0.0.1:0")
}

// Spec: §13.4 (Key migrations), §6.10 — a start over a Postgres store that
// the v0.7.0 registry wrote, and over one that holds tenants and layers and no
// manifest row, exits before it serves with config.layer_keys_migration_required
// naming podium-server layer-keys migrate, and writes no record. podium-server
// layer-keys migrate migrates the store with no embedding configuration, a
// second run writes nothing, and a start then serves.
// Matrix: §6.10 (config.layer_keys_migration_required)
func TestLayerKeys_StartOver070PostgresStoreIsRefusedUntilMigrated(t *testing.T) {
	for _, dump := range []string{"postgres-0.7.0.sql", "postgres-main-no-manifests.sql"} {
		t.Run(dump, func(t *testing.T) {
			dsn := lkPostgres(t, dump)
			env := lkEnv(t, dsn)
			before := lkRecords(t, dsn)
			refused := lkRefusedStart(t, env)
			out := refused.Stdout + refused.Stderr
			if refused.Exit == 0 || !strings.Contains(out, "config.layer_keys_migration_required") ||
				!strings.Contains(out, "podium-server layer-keys migrate") || lkRecords(t, dsn) != before {
				t.Fatalf("start over %s exit=%d records %s (before %s); want the refusal naming the command and no record\n%s",
					dump, refused.Exit, lkRecords(t, dsn), before, out)
			}
			server := cmdharness.Bin(t, "podium-server")
			// The command runs without PODIUM_NO_EMBEDDINGS and without the API
			// key of the openai provider that a standard store defaults to,
			// which a start refuses, because it opens no embedding provider.
			migrateEnv := []string{"OPENAI_API_KEY="}
			for _, kv := range env {
				if !strings.HasPrefix(kv, "PODIUM_NO_EMBEDDINGS=") {
					migrateEnv = append(migrateEnv, kv)
				}
			}
			first := runBin(t, server, "", migrateEnv, nil, 90*time.Second, "layer-keys", "migrate")
			second := runBin(t, server, "", migrateEnv, nil, 90*time.Second, "layer-keys", "migrate")
			if first.Exit != 0 || !strings.Contains(first.Stdout, "manifests key") || second.Exit != 0 ||
				!strings.Contains(second.Stdout, "layer-keys: 0 part(s) committed") {
				t.Fatalf("migrate runs: first exit=%d\n%s%s\nsecond exit=%d\n%s%s", first.Exit, first.Stdout, first.Stderr,
					second.Exit, second.Stdout, second.Stderr)
			}
			srv := startServerArgs(t, env, "serve")
			stopProc(srv.cmd)
		})
	}
}

// Spec: §13.4 (Key migrations) — on a new Postgres store every part finds its
// tables in the per-layer form, so any start runs it and writes only its
// record: two starts at once both serve, and a start after a first start that
// wrote the default tenant and stopped before its records serves as well.
func TestLayerKeys_NewPostgresStoreStartsWriteOnlyRecords(t *testing.T) {
	dsn := lkPostgres(t, "")
	// Both processes start before either is awaited, so their starts
	// overlap; the test goroutine waits for each in turn.
	srvs := make([]*serverProc, 2)
	for i := range srvs {
		srvs[i] = spawnServer(t, lkEnv(t, dsn), "serve", "--bind", "127.0.0.1:0")
	}
	for _, s := range srvs {
		s.awaitReady(t)
	}
	for _, s := range srvs {
		stopProc(s.cmd)
	}
	got := lkRecords(t, dsn)
	want := fmt.Sprintf("[layer-copies-1/%[1]s layer-copies-1/public layer-keys-1/%[1]s layer-keys-1/public vector-keys-1/%[1]s vector-keys-1/key]", lcDefaultOrgID())
	if got != want {
		t.Errorf("records after two concurrent starts = %s, want %s", got, want)
	}

	failed := lkPostgres(t, "")
	pg, err := store.OpenPostgres(failed)
	if err != nil {
		t.Fatal(err)
	}
	if err := pg.CreateTenant(context.Background(), store.Tenant{ID: lcDefaultOrgID(), Name: "default"}); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.DB().Exec(`DELETE FROM public.data_migrations`); err != nil {
		t.Fatal(err)
	}
	_ = pg.Close()
	srv := startServerArgs(t, lkEnv(t, failed), "serve")
	stopProc(srv.cmd)
	if got := lkRecords(t, failed); got != want {
		t.Errorf("records after a start over the first start's tenant = %s, want %s", got, want)
	}
}

// Spec: §13.4 (Key migrations), §13.10, §6.10 — a store that records a key
// migration this build does not know is refused with
// config.store_from_newer_release by a start, by layer-keys migrate, and by
// podium admin migrate-to-standard on its target, and none of them writes.
// Matrix: §6.10 (config.store_from_newer_release)
func TestLayerKeys_StoreFromANewerReleaseIsRefused(t *testing.T) {
	dsn := lkPostgres(t, "")
	pg, err := store.OpenPostgres(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := pg.SetDataMigrationApplied(context.Background(), "layer-copies-2", true); err != nil {
		t.Fatal(err)
	}
	_ = pg.Close()
	env := lkEnv(t, dsn)
	source := filepath.Join(t.TempDir(), "podium.db")
	loadSQLiteDumpFile(t, lkFixture("sqlite-0.7.0.sql"), source)
	runs := map[string]cliResult{
		"start":   lkRefusedStart(t, env),
		"migrate": runPodium(t, "", env, "admin", "layer-keys", "migrate"),
		"migrate-to-standard": runPodium(t, "", nil, "admin", "migrate-to-standard",
			"--source-sqlite", source, "--target-store", "postgres", "--target-postgres-dsn", dsn),
	}
	var names []string
	for name := range runs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		r := runs[name]
		out := r.Stdout + r.Stderr
		if r.Exit == 0 || !strings.Contains(out, "config.store_from_newer_release") || !strings.Contains(out, "layer-copies-2") ||
			!strings.Contains(out, "restore the backup") {
			t.Errorf("%s exit=%d, want config.store_from_newer_release naming layer-copies-2 and the restore\n%s", name, r.Exit, out)
		}
	}
	if got := lkRecords(t, dsn); got != "[layer-copies-2]" {
		t.Errorf("records after the refusals = %s, want only layer-copies-2", got)
	}
}

// loadSQLiteDumpFile writes the SQL dump at dump into a new SQLite file at
// path.
func loadSQLiteDumpFile(t *testing.T, dump, path string) {
	t.Helper()
	body, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(string(body)); err != nil {
		t.Fatalf("load %s: %v", dump, err)
	}
}

// Spec: §13.4 (Key migrations), §13.10 — podium admin migrate-to-standard from
// a SQLite store that the v0.7.0 registry wrote runs the target's migrations
// before the first row, which on a new target writes only their records, and
// copies every row with its layer.
func TestLayerKeys_MigrateToStandardFrom070Source(t *testing.T) {
	dsn := lkPostgres(t, "")
	source := filepath.Join(t.TempDir(), "podium.db")
	loadSQLiteDumpFile(t, lkFixture("sqlite-0.7.0.sql"), source)
	res := runPodium(t, "", nil, "admin", "migrate-to-standard",
		"--source-sqlite", source, "--target-store", "postgres", "--target-postgres-dsn", dsn)
	if res.Exit != 0 {
		t.Fatalf("migrate-to-standard exit=%d\n%s%s", res.Exit, res.Stdout, res.Stderr)
	}
	pg, err := store.OpenPostgres(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pg.Close() }()
	rows, err := pg.ListLayerManifests(context.Background(), lcDefaultOrgID(), "team-finance", false)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("[layer-copies-1/%[1]s layer-copies-1/public layer-keys-1/%[1]s layer-keys-1/public vector-keys-1/%[1]s vector-keys-1/key]", lcDefaultOrgID())
	if got := lkRecords(t, dsn); got != want || len(rows) == 0 {
		t.Errorf("target records %s with %d team-finance rows, want %s and the source's rows under their layer", got, len(rows), want)
	}
}

// Spec: §13.4 (Key migrations) — on the default single-node layout, the
// SQLite store in the directory of the signing key file, a start migrates a
// store that the v0.7.0 registry wrote and serves; the same store outside that
// directory is refused with config.layer_keys_migration_required; and a start
// on that layout whose listener cannot bind, because another process holds the
// address, exits with the bind error and leaves the store unmigrated.
func TestLayerKeys_SQLiteStartMigratesOnlyInTheKeyDirectory(t *testing.T) {
	keyDir := t.TempDir()
	inDir := filepath.Join(keyDir, "podium.db")
	loadSQLiteDumpFile(t, lkFixture("sqlite-0.7.0.sql"), inDir)
	outside := filepath.Join(t.TempDir(), "podium.db")
	loadSQLiteDumpFile(t, lkFixture("sqlite-0.7.0.sql"), outside)
	env := func(db string) []string {
		return []string{"HOME=" + t.TempDir(), "PODIUM_REGISTRY_STORE=sqlite", "PODIUM_SQLITE_PATH=" + db,
			"PODIUM_SIGN=none", "PODIUM_SIGN_KEY_PATH=" + filepath.Join(keyDir, "sign.key"), "PODIUM_IDENTITY_PROVIDER=",
			"PODIUM_NO_EMBEDDINGS=true"}
	}
	refused := runPodium(t, "", env(outside), "serve", "--standalone", "--bind", "127.0.0.1:0")
	out := refused.Stdout + refused.Stderr
	if refused.Exit == 0 || !strings.Contains(out, "config.layer_keys_migration_required") {
		t.Errorf("start outside the key directory exit=%d, want config.layer_keys_migration_required\n%s", refused.Exit, out)
	}
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	unbound := runPodium(t, "", env(inDir), "serve", "--standalone", "--bind", held.Addr().String())
	unboundOut := unbound.Stdout + unbound.Stderr
	key, recorded := lkSQLiteState(t, inDir)
	if unbound.Exit != 1 || !strings.Contains(unboundOut, "serve: bind "+held.Addr().String()) ||
		key != "tenant_id,artifact_id,version" || recorded {
		t.Errorf("start in the key directory with the address held: exit=%d manifests key=%s layer-keys-1 recorded=%v; want exit 1 with the bind error, the old key, and no record\n%s",
			unbound.Exit, key, recorded, unboundOut)
	}
	srv := startServerArgs(t, env(inDir), "serve", "--standalone")
	stopProc(srv.cmd)
	if !strings.Contains(srv.log(), "key migration part layer-keys-1 migrated") {
		t.Errorf("start in the key directory did not migrate the store\n%s", srv.log())
	}
}

// lkSQLiteState returns the primary-key columns of the manifests table of
// the SQLite store at path and whether it records layer-keys-1.
func lkSQLiteState(t *testing.T, path string) (string, bool) {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Query(`SELECT name FROM pragma_table_info('manifests') WHERE pk > 0 ORDER BY pk`)
	if err != nil {
		t.Fatal(err)
	}
	var cols []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		cols = append(cols, c)
	}
	_ = rows.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM data_migrations WHERE name = 'layer-keys-1'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return strings.Join(cols, ","), n > 0
}
