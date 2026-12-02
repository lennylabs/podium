package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// newPostgresDatabase creates an empty database on the server of
// PODIUM_POSTGRES_DSN and returns its DSN. The test skips without
// PODIUM_POSTGRES_DSN. The database is dropped on cleanup.
func newPostgresDatabase(t *testing.T) string {
	t.Helper()
	base := os.Getenv("PODIUM_POSTGRES_DSN")
	if base == "" {
		t.Skip("PODIUM_POSTGRES_DSN unset")
	}
	admin, err := sql.Open("postgres", base)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close() }()
	name := fmt.Sprintf("podium_open_%d", time.Now().UnixNano())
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
	return base[:slash+1] + name + rest
}

// Spec: §13.4 — several processes that open one new Postgres store at once,
// as the pods of a new install start, each complete the schema setup: the
// setup of public is serialized, so none fails on the catalog race of two
// CREATE TABLE IF NOT EXISTS statements for one table.
func TestPostgres_ConcurrentOpensOfANewStore(t *testing.T) {
	const rounds, opens = 5, 8
	for range rounds {
		dsn := newPostgresDatabase(t)
		var wg sync.WaitGroup
		errs := make([]error, opens)
		for i := range opens {
			wg.Add(1)
			go func() {
				defer wg.Done()
				p, err := OpenPostgres(dsn)
				if err == nil {
					_ = p.Close()
				}
				errs[i] = err
			}()
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("open %d of %d on a new store: %v", i+1, opens, err)
			}
		}
	}
}

// Spec: §13.4 — a setup that cannot take a connection for its lock fails
// with the schema prefix and runs no statement unlocked.
func TestPostgres_ApplySchemaWithoutAConnection(t *testing.T) {
	p, err := OpenPostgres(newPostgresDatabase(t))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	_ = p.Close()
	if err := p.applySchema(); err == nil || !strings.HasPrefix(err.Error(), "schema: ") {
		t.Fatalf("applySchema on a closed pool = %v, want a schema: error", err)
	}
}

// Spec: §13.4 — a setup that cannot take the lock of public, here because
// another session holds it past the open's lock_timeout, fails with the
// schema prefix and runs no statement unlocked.
func TestPostgres_ApplySchemaWithoutTheLock(t *testing.T) {
	dsn := newPostgresDatabase(t)
	holder, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Close() }()
	ctx := context.Background()
	conn, err := holder.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(hashtext('podium.provision'), hashtext('public'))`); err != nil {
		t.Fatal(err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	p, err := OpenPostgres(dsn + sep + "lock_timeout=200")
	if err == nil {
		_ = p.Close()
		t.Fatal("open while another session holds the public setup lock succeeded")
	}
	if !strings.HasPrefix(err.Error(), "schema: lock the public setup: ") || !strings.Contains(err.Error(), "55P03") {
		t.Fatalf("open while another session holds the lock = %v, want a lock_not_available schema error", err)
	}
}

// Spec: §13.4 — a public setup statement that fails, at each stage of the
// setup, fails the open with the schema prefix and the cause. Each case
// leaves an object in public that one stage cannot get past: an enum that
// takes the name of a shared table, a view where the additive columns need
// a table, and a vector_pending table without the column its index names.
func TestPostgres_ApplySchemaStatementFailures(t *testing.T) {
	cases := []struct {
		name, setup, want string
	}{
		{"table", `CREATE TYPE public.tenants AS ENUM ('a')`, `type "tenants" already exists`},
		{"additive column", `CREATE VIEW public.tenants AS SELECT ''::text AS tenant_id`, `ALTER TABLE tenants ADD COLUMN`},
		{"index", `CREATE TABLE public.vector_pending (tenant_id TEXT)`, `"next_retry_at" does not exist`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dsn := newPostgresDatabase(t)
			db, err := sql.Open("postgres", dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			if _, err := db.Exec(tc.setup); err != nil {
				t.Fatal(err)
			}
			p, err := OpenPostgres(dsn)
			if err == nil {
				_ = p.Close()
				t.Fatalf("open after %s succeeded", tc.setup)
			}
			if !strings.HasPrefix(err.Error(), "schema: ") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("open after %s = %v, want a schema error with %q", tc.setup, err, tc.want)
			}
		})
	}
}
