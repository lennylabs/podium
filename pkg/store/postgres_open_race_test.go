package store

import (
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
