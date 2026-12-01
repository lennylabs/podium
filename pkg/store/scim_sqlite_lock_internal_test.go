package store

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
)

// Spec: §6.3.1 — the SQLite store runs a locked update as BEGIN IMMEDIATE,
// which takes the database write lock before the read and waits for another
// writer. A deferred transaction reads under a snapshot and fails with
// SQLITE_BUSY when it upgrades to a write after another connection wrote, so
// concurrent locked updates through several handles on one database, as
// several replicas hold, all succeed only under BEGIN IMMEDIATE.
func TestSQLiteSCIM_LockedUpdatesAcrossHandlesWait(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "podium.db")
	const handles, writers = 4, 48
	dbs := make([]*SQLite, handles)
	for i := range dbs {
		db, err := OpenSQLite(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		dbs[i] = db
	}
	ctx := context.Background()
	if _, err := dbs[0].CreateSCIMGroup(ctx, SCIMGroup{TenantID: "a", ID: "g-1", DisplayName: "eng"}); err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, writers)
	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			_, err := dbs[w%handles].UpdateSCIMGroupLocked(ctx, "a", "g-1", func(g SCIMGroup) (SCIMGroup, error) {
				g.MemberIDs = append(g.MemberIDs, fmt.Sprintf("u-%d", w))
				return g, nil
			})
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	failed := 0
	var first error
	for err := range errs {
		if err != nil {
			failed++
			first = err
		}
	}
	g, err := dbs[0].GetSCIMGroup(ctx, "a", "g-1")
	if err != nil {
		t.Fatal(err)
	}
	if failed != 0 || len(g.MemberIDs) != writers {
		t.Fatalf("%d of %d locked updates failed (%v); group holds %d members", failed, writers, first, len(g.MemberIDs))
	}
}
