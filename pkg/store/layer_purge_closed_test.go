package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// Spec: §8.4 — the per-layer purge reports a store it cannot write, so the
// sweep keeps the layer for its next run.
func TestPurgeExpiredLayer_ReportsClosedStore(t *testing.T) {
	ctx := context.Background()
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if ok, err := s.PurgeExpiredLayer(ctx, "t", "gone", time.Now()); ok || err == nil {
		t.Errorf("PurgeExpiredLayer on a closed store = %v, %v; want an error", ok, err)
	}
	if _, err := s.PurgeExpiredArtifactRemovals(ctx, "t", RemovedRows{EdgesBefore: time.Now()}); err == nil {
		t.Errorf("PurgeExpiredArtifactRemovals on a closed store returned no error")
	}
}
