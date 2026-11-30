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
	DeleteArtifactRowsOfLayers(ctx context.Context, tenantID, artifactID string, layerIDs []string) error
	Close() error
}

// Spec: §4.6 (Collisions) — the takeover deletion of the SQL backends deletes
// nothing for an empty layer list, and returns the error of a store it cannot
// reach rather than reporting the rows deleted.
func TestDeleteArtifactRowsOfLayers_EmptyListAndClosedStore(t *testing.T) {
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
			if err := s.DeleteArtifactRowsOfLayers(ctx, "t", "x", nil); err != nil {
				t.Errorf("empty layer list: %v", err)
			}
			if err := s.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			if err := s.DeleteArtifactRowsOfLayers(ctx, "t", "x", []string{"bob"}); err == nil {
				t.Errorf("closed store: got nil, want an error")
			}
		})
	}
}
