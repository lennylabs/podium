package store

import (
	"strings"
	"sync"
	"testing"
)

// Spec: §13.4 — several processes that open one new Postgres store at once,
// as the pods of a new install start, each complete the schema setup: the
// setup of public is serialized, so none fails on the catalog race of two
// CREATE TABLE IF NOT EXISTS statements for one table.
func TestPostgres_ConcurrentOpensOfANewStore(t *testing.T) {
	const rounds, opens = 5, 8
	for range rounds {
		dsn := pgDatabase(t, "")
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
	p, err := OpenPostgres(pgDatabase(t, ""))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	_ = p.Close()
	if err := p.applySchema(); err == nil || !strings.HasPrefix(err.Error(), "schema: ") {
		t.Fatalf("applySchema on a closed pool = %v, want a schema: error", err)
	}
}
