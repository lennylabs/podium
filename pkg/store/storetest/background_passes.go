package storetest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// passRunClaims checks the run claim: the first claim of a pass succeeds, a
// claim less than one interval after the last claimed start is refused, a
// claim at exactly one interval succeeds and moves the start, passes are
// claimed independently, and a start recorded more than one interval ahead
// of the claimer's time, as a clock far ahead records it, is claimable.
//
// Spec: §13.1.3
func passRunClaims(t *testing.T, s store.Store) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	const iv = 30 * time.Second
	pass, other := uniqueName("pass"), uniqueName("other")
	got := []bool{}
	for _, c := range []struct {
		pass string
		at   time.Time
	}{
		{pass, t0},
		{pass, t0.Add(iv - time.Microsecond)},
		{other, t0},
		{pass, t0.Add(iv)},
		{pass, t0.Add(iv + time.Second)},
		{pass, t0.Add(2 * iv)},
		{pass, t0.Add(365 * 24 * time.Hour)},
		{pass, t0.Add(3 * iv)},
		{pass, t0.Add(3*iv + time.Second)},
		{pass, t0.Add(365*24*time.Hour + iv)},
	} {
		ok, err := s.ClaimPassRun(ctx, c.pass, "replica-a", c.at, iv)
		must(t, err)
		got = append(got, ok)
	}
	// The start recorded at +365 days lies far more than one interval after
	// the next claimer's time, so the claim at three intervals wins and
	// replaces it; the claim a second later is refused; and the claim at +365
	// days and one interval comes more than one interval after the start
	// recorded at three intervals.
	if want := []bool{true, false, true, true, false, true, true, true, false, true}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("claims = %v, want %v", got, want)
	}
}

// passRunClaimConcurrent checks that of several replicas claiming one run at
// once exactly one wins.
//
// Spec: §13.1.3
func passRunClaimConcurrent(t *testing.T, s store.Store) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	pass := uniqueName("pass")
	var won, failed atomic.Int32
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := s.ClaimPassRun(ctx, pass, fmt.Sprintf("replica-%d", i), now, time.Minute)
			if err != nil {
				failed.Add(1)
			}
			if ok {
				won.Add(1)
			}
		}()
	}
	wg.Wait()
	if won.Load() != 1 || failed.Load() != 0 {
		t.Fatalf("concurrent claims won %d and failed %d, want 1 and 0", won.Load(), failed.Load())
	}
}

// deploymentFlags checks the conditional flag write: a flag starts false, a
// write reports a change only when it changed the stored value, and flags are
// independent.
//
// Spec: §13.1.3
func deploymentFlags(t *testing.T, s store.Store) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	flag, other := uniqueName("flag"), uniqueName("other")
	got := []bool{}
	for _, c := range []struct {
		name  string
		value bool
	}{
		{flag, false},
		{flag, true},
		{flag, true},
		{other, true},
		{flag, false},
		{flag, false},
		{flag, true},
	} {
		changed, err := s.SetDeploymentFlag(ctx, c.name, c.value, now)
		must(t, err)
		read, err := s.DeploymentFlag(ctx, c.name)
		must(t, err)
		got = append(got, changed, read)
	}
	unset, err := s.DeploymentFlag(ctx, uniqueName("unset"))
	must(t, err)
	got = append(got, unset)
	// Pairs of (changed, value read after the write), then the read of a
	// flag never written.
	if want := []bool{false, false, true, true, false, true, true, true, true, false, false, false, true, true, false}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("flag changes = %v, want %v", got, want)
	}
}

// deploymentFlagConcurrent checks that of several replicas writing the same
// new value at once exactly one reports the change.
//
// Spec: §13.1.3
func deploymentFlagConcurrent(t *testing.T, s store.Store) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	flag := uniqueName("flag")
	var changed, failed atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := s.SetDeploymentFlag(ctx, flag, true, now)
			if err != nil {
				failed.Add(1)
			}
			if ok {
				changed.Add(1)
			}
		}()
	}
	wg.Wait()
	if changed.Load() != 1 || failed.Load() != 0 {
		t.Fatalf("concurrent flag writes changed %d and failed %d, want 1 and 0", changed.Load(), failed.Load())
	}
}

// uniqueName returns a pass or flag name no other run uses. The Postgres
// suite shares one database across its cases, and the claims and flags live
// in public, outside the per-case org schemas.
func uniqueName(prefix string) string {
	var b [6]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never returns an error
	return prefix + "_" + hex.EncodeToString(b[:])
}

// storeClock checks that the store's clock reads a time near the process
// clock, in UTC, and never earlier on a later read. The process and a test
// database run on synchronized hosts, so five minutes bounds the difference.
//
// Spec: §13.1.3
func storeClock(t *testing.T, s store.Store) {
	ctx := context.Background()
	first, err := s.ClockNow(ctx)
	must(t, err)
	second, err := s.ClockNow(ctx)
	must(t, err)
	if d := time.Since(first); d > 5*time.Minute || d < -5*time.Minute || second.Before(first) || first.Location() != time.UTC {
		t.Fatalf("store clock read %v then %v at process time %v; want UTC times near the process clock, not going back", first, second, time.Now().UTC())
	}
}
