package store_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
)

// auditVolumeStore is the part of a store the fault case calls.
type auditVolumeStore interface {
	AddAuditVolume(ctx context.Context, tenantID string, days []store.AuditVolumeDay) error
	AuditVolume(ctx context.Context, tenantID, day string) (int64, error)
	DeleteAuditVolumeBefore(ctx context.Context, day string) (int, error)
}

// wantAuditVolumeFaults calls each audit-volume method on a context that is
// already cancelled and fails the test when any of them reports success: a
// store that cannot reach its database returns the error, which the reingest
// gate turns into registry.unavailable and the flush keeps its events for.
func wantAuditVolumeFaults(t *testing.T, s auditVolumeStore) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	errAdd := s.AddAuditVolume(ctx, "a", []store.AuditVolumeDay{{Day: "2026-11-02", Events: 1}})
	_, errRead := s.AuditVolume(ctx, "a", "2026-11-02")
	_, errDel := s.DeleteAuditVolumeBefore(ctx, "2026-11-02")
	if errAdd == nil || errRead == nil || errDel == nil {
		t.Errorf("cancelled context: add %v, read %v, delete %v; want three errors", errAdd, errRead, errDel)
	}
}

// Spec: §4.7.8 — the SQL stores report a database failure on every
// audit-volume method rather than a zero count or a silent success.
func TestAuditVolume_SQLStoresReportFailures(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		s, err := store.OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		wantAuditVolumeFaults(t, s)
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("PODIUM_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("PODIUM_POSTGRES_DSN unset")
		}
		s, err := store.OpenPostgres(dsn)
		if err != nil {
			t.Skipf("OpenPostgres: %v (database unreachable)", err)
		}
		t.Cleanup(func() { _ = s.Close() })
		wantAuditVolumeFaults(t, s)
	})
}
