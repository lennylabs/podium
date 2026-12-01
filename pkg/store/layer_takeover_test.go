package store_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
)

// takeoverStore is the part of a store this test drives.
type takeoverStore interface {
	TakeArtifact(ctx context.Context, tenantID, artifactID string, put *store.ManifestRecord, pending *store.VectorPending, claim store.LayerClaim) ([]store.TakenRow, error)
	CreateTenant(ctx context.Context, t store.Tenant) error
	Close() error
}

// Spec: §4.6 (Collisions) — the takeover of the SQL backends returns the
// error of a store it cannot reach rather than reporting rows taken or a
// version stored.
func TestTakeArtifact_ClosedStore(t *testing.T) {
	ctx := context.Background()
	stores := map[string]func(t *testing.T) takeoverStore{
		"sqlite": func(t *testing.T) takeoverStore {
			s, err := store.OpenSQLite(filepath.Join(t.TempDir(), "p.db"))
			if err != nil {
				t.Fatalf("OpenSQLite: %v", err)
			}
			return s
		},
		"postgres": func(t *testing.T) takeoverStore {
			dsn := os.Getenv("PODIUM_POSTGRES_DSN")
			if dsn == "" {
				t.Skip("PODIUM_POSTGRES_DSN unset")
			}
			s, err := store.OpenPostgres(dsn)
			if err != nil {
				t.Skipf("OpenPostgres: %v (database unreachable)", err)
			}
			return s
		},
	}
	for name, open := range stores {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			if err := s.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
				t.Fatalf("CreateTenant: %v", err)
			}
			if err := s.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			put := store.ManifestRecord{TenantID: "t", ArtifactID: "x", Version: "1.0.0", Layer: "org", ContentHash: "sha256:x"}
			if _, err := s.TakeArtifact(ctx, "t", "x", &put, nil, store.LayerClaim{}); err == nil {
				t.Errorf("closed store: got nil, want an error")
			}
		})
	}
}
