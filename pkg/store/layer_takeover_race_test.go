package store_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §4.6 (Collisions) — the SQLite takeover writes first, so it waits for
// a concurrent writer under the busy timeout instead of failing to upgrade a
// read transaction with "database is locked".
func TestTakeArtifact_SQLiteUnderConcurrentWrites(t *testing.T) {
	ctx := context.Background()
	st, err := store.OpenSQLite(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	for _, cfg := range []store.LayerConfig{
		{TenantID: "t", ID: "org", SourceType: "local", Organization: true, Order: 1},
		{TenantID: "t", ID: "u", SourceType: "git", UserDefined: true, Owner: "bob", Users: []string{"bob"}, Order: 2},
	} {
		if err := st.PutLayerConfig(ctx, cfg); err != nil {
			t.Fatalf("PutLayerConfig: %v", err)
		}
	}
	var putErrs atomic.Int64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				rec := store.ManifestRecord{TenantID: "t", ArtifactID: fmt.Sprintf("w%d/a%d", w, i), Version: "1.0.0",
					ContentHash: fmt.Sprintf("sha256:%d-%d", w, i), Type: "agent", Layer: "u"}
				if err := st.PutManifest(ctx, rec); err != nil {
					putErrs.Add(1)
				}
			}
		}()
	}
	var takeErrs int
	var sample error
	for i := range 300 {
		put := store.ManifestRecord{TenantID: "t", ArtifactID: fmt.Sprintf("org/x%d", i), Version: "1.0.0",
			ContentHash: fmt.Sprintf("sha256:org%d", i), Type: "agent", Layer: "org"}
		if _, err := st.TakeArtifact(ctx, "t", put.ArtifactID, &put, nil, store.LayerClaim{}); err != nil {
			takeErrs++
			sample = err
		}
	}
	close(stop)
	wg.Wait()
	if takeErrs != 0 || putErrs.Load() != 0 {
		t.Errorf("TakeArtifact errors = %d/300 (last %v), concurrent PutManifest errors = %d; want none", takeErrs, sample, putErrs.Load())
	}
}

// Spec: §4.6 (Collisions) — on Postgres, a user-defined layer's put at the
// admin version that commits while the takeover runs is taken as well, so the
// admin version is stored and the user row does not keep the version.
func TestTakeArtifact_PostgresRacingUserPut(t *testing.T) {
	dsn := os.Getenv("PODIUM_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("PODIUM_POSTGRES_DSN unset")
	}
	ctx := context.Background()
	st, err := store.OpenPostgres(dsn)
	if err != nil {
		t.Skipf("OpenPostgres: %v (database unreachable)", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	tenant := fmt.Sprintf("race%d", time.Now().UnixNano())
	if err := st.CreateTenant(ctx, store.Tenant{ID: tenant}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	for _, cfg := range []store.LayerConfig{
		{TenantID: tenant, ID: "org", SourceType: "local", Organization: true, Order: 1},
		{TenantID: tenant, ID: "u", SourceType: "git", UserDefined: true, Owner: "bob", Users: []string{"bob"}, Order: 2},
	} {
		if err := st.PutLayerConfig(ctx, cfg); err != nil {
			t.Fatalf("PutLayerConfig: %v", err)
		}
	}
	refused, userKept := 0, 0
	var sample error
	for i := range 400 {
		id := fmt.Sprintf("ops/x%d", i)
		user := store.ManifestRecord{TenantID: tenant, ArtifactID: id, Version: "1.0.0", ContentHash: "sha256:user", Type: "agent", Layer: "u"}
		org := store.ManifestRecord{TenantID: tenant, ArtifactID: id, Version: "1.0.0", ContentHash: "sha256:org", Type: "agent", Layer: "org"}
		var wg sync.WaitGroup
		var terr error
		wg.Add(2)
		go func() { defer wg.Done(); _ = st.PutManifest(ctx, user) }()
		go func() { defer wg.Done(); _, terr = st.TakeArtifact(ctx, tenant, id, &org, nil, store.LayerClaim{}) }()
		wg.Wait()
		if terr != nil {
			refused++
			sample = terr
		}
		if m, err := st.GetManifest(ctx, tenant, "u", id, "1.0.0"); err == nil && m.Layer == "u" {
			userKept++
		}
	}
	if refused != 0 || userKept != 0 {
		t.Errorf("400 races: admin takeover refused %d times (last %v), user row kept the version %d times; want 0 and 0", refused, sample, userKept)
	}
}
