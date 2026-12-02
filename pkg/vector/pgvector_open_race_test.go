package vector_test

import (
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/vector"
)

// newPgVectorDatabase creates an empty database on the server of the pgvector
// test DSN and returns its DSN; it drops the database on cleanup and skips
// without a DSN.
func newPgVectorDatabase(t *testing.T) string {
	t.Helper()
	base, ok := pgVectorDSN()
	if !ok {
		t.Skip("PODIUM_POSTGRES_DSN_VECTOR and PODIUM_POSTGRES_DSN unset")
	}
	admin, err := sql.Open("postgres", base)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close() }()
	name := fmt.Sprintf("podium_vec_%d", time.Now().UnixNano())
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

// Spec: §13.4 — several processes that open one new pgvector database at
// once, as the pods of a new install start, each complete the setup: the
// setup is serialized by a session advisory lock of its own, so none fails on
// the catalog race of two CREATE EXTENSION or CREATE TABLE IF NOT EXISTS
// statements (a unique violation of pg_type_typname_nsp_index).
func TestPgVector_ConcurrentOpensOfANewDatabase(t *testing.T) {
	const rounds, opens = 5, 8
	for range rounds {
		dsn := newPgVectorDatabase(t)
		var wg sync.WaitGroup
		errs := make([]error, opens)
		for i := range opens {
			wg.Add(1)
			go func() {
				defer wg.Done()
				v, err := vector.OpenPgVector(vector.PgVectorConfig{DSN: dsn, Dimensions: 4})
				if err == nil {
					_ = v.Close()
				}
				errs[i] = err
			}()
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("open %d of %d on a new database: %v", i+1, opens, err)
			}
		}
	}
}

// Spec: §13.4 — a setup that cannot take a connection for its lock fails
// and runs no statement unlocked.
func TestPgVector_OpenOnAnUnreachableServerFails(t *testing.T) {
	_, err := vector.OpenPgVector(vector.PgVectorConfig{DSN: "postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=1", Dimensions: 4})
	if err == nil {
		t.Fatal("open on an unreachable server succeeded")
	}
}

// Spec: §13.4 — the setup waits for another process's setup only up to its
// bound: an open that finds the setup lock held for longer than
// SetupTimeout fails rather than hanging the start, and an open after the
// lock is released completes.
func TestPgVector_SetupWaitIsBounded(t *testing.T) {
	dsn := newPgVectorDatabase(t)
	holder, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close() })
	conn, err := holder.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(t.Context(), `SELECT pg_advisory_lock(hashtext('podium.provision'), hashtext('vec_artifacts'))`); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, waitErr := vector.OpenPgVector(vector.PgVectorConfig{DSN: dsn, Dimensions: 4, SetupTimeout: 300 * time.Millisecond})
	waited := time.Since(start)
	if _, err := conn.ExecContext(t.Context(), `SELECT pg_advisory_unlock(hashtext('podium.provision'), hashtext('vec_artifacts'))`); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	p, err := vector.OpenPgVector(vector.PgVectorConfig{DSN: dsn, Dimensions: 4, SetupTimeout: 5 * time.Second})
	if err == nil {
		_ = p.Close()
	}
	if waitErr == nil || !strings.Contains(waitErr.Error(), "pgvector schema: lock the setup") || waited > 5*time.Second || err != nil {
		t.Errorf("held lock: %v after %v; released: %v; want a setup error within the bound and an open", waitErr, waited, err)
	}
}
