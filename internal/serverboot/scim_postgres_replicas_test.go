package serverboot

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §6.3.1, §13.4 — replicas that start together on a Postgres database
// whose org schema for the tenant does not exist yet run the SCIM start steps
// (the Unicode refold and the directory-file import) without a refused
// start, and import the file once between them. Each round uses a tenant the
// database has never seen, so the replicas race to provision its schema. It
// runs when PODIUM_POSTGRES_DSN names a database the test may write.
func TestSCIMStart_ReplicasOnAFreshPostgresTenant(t *testing.T) {
	dsn := os.Getenv("PODIUM_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("PODIUM_POSTGRES_DSN is not set")
	}
	buf := captureLog(t)
	ctx := t.Context()
	const replicas, rounds = 4, 5
	for round := range rounds {
		name := fmt.Sprintf("fresh-%d-%d", time.Now().UnixNano(), round)
		tenant := orgIDForName(name)
		// The file's content is new to the database too, so its marker is
		// unrecorded.
		file := `{"users":[{"ID":"u-1","UserName":"alice@` + name + `.example","Active":true}]}`
		before := strings.Count(buf.String(), "imported into the metadata store")
		errs := make(chan error, replicas)
		var wg sync.WaitGroup
		for range replicas {
			st, err := store.OpenPostgres(dsn)
			if err != nil {
				t.Fatal(err)
			}
			path := writeLegacy(t, file)
			wg.Go(func() {
				defer func() { _ = st.Close() }()
				if err := refoldSCIMUserNames(ctx, st, tenant); err != nil {
					errs <- fmt.Errorf("refold: %w", err)
					return
				}
				errs <- migrateLegacySCIMFile(ctx, st, path, false, tenant)
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("round %d: a replica's start was refused: %v", round, err)
			}
		}
		if n := strings.Count(buf.String(), "imported into the metadata store") - before; n != 1 {
			t.Fatalf("round %d: %d imports among %d replicas, want 1:\n%s", round, n, replicas, buf)
		}
	}
}
