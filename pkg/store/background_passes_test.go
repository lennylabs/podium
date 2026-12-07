package store_test

import (
	"context"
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
