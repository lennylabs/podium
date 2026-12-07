package store_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §13.1.3 — a run claim, a flag write, or a flag read the store cannot
// make reports the error, so the caller runs no sweep and records no event.
func TestBackgroundPasses_ClosedStoreReportsError(t *testing.T) {
	s, err := store.OpenSQLite(":memory:")
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	_ = s.Close()
	ctx := context.Background()
	claimed, cerr := s.ClaimPassRun(ctx, store.PassStoreRetention, "a", time.Now(), time.Minute)
	changed, ferr := s.SetDeploymentFlag(ctx, store.FlagVectorOutboxLagging, true, time.Now())
	read, rerr := s.DeploymentFlag(ctx, store.FlagVectorOutboxLagging)
	if cerr == nil || ferr == nil || rerr == nil || claimed || changed || read {
		t.Fatalf("closed store: claim (%v, %v), flag write (%v, %v), flag read (%v, %v); want three errors and nothing won", claimed, cerr, changed, ferr, read, rerr)
	}
}

// Spec: §13.1.3 — on Postgres, a claim whose time the database clock cannot
// give, because the store is closed, reports the error, so the replica runs
// no sweep.
func TestBackgroundPasses_PostgresClockErrorIsReported(t *testing.T) {
	dsn := os.Getenv("PODIUM_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("PODIUM_POSTGRES_DSN is not set")
	}
	s, err := store.OpenPostgres(dsn)
	if err != nil {
		t.Fatalf("OpenPostgres: %v", err)
	}
	_ = s.Close()
	if now, err := s.ClockNow(context.Background()); err == nil || !now.IsZero() {
		t.Fatalf("closed store clock: %v, %v; want the error and no time", now, err)
	}
}
