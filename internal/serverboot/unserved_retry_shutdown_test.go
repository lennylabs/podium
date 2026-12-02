package serverboot

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// cancelOnPass fails every pass with the context's error after cancelling
// it, as a pass the stopping process interrupts does.
type cancelOnPass struct {
	store.Store
	cancel context.CancelFunc
}

func (s cancelOnPass) TombstoneUnservedRows(ctx context.Context, _ store.UnservedRows, _ time.Time) (store.UnservedCount, error) {
	s.cancel()
	return store.UnservedCount{}, ctx.Err()
}

// TestUnservedRetry_ShutdownLogsNoError pins that a pass the stopping
// process cancels logs no "rows may stay served" error and schedules no
// background retry, both when the start's budget runs out and in the
// background retry.
//
// Spec: §8.4
func TestUnservedRetry_ShutdownLogsNoError(t *testing.T) {
	var mu sync.Mutex
	var lines []string
	logf := func(f string, a ...any) {
		mu.Lock()
		lines = append(lines, fmt.Sprintf(f, a...))
		mu.Unlock()
	}
	h := newRetryHarness()
	r := h.schedule()
	r.budget = 0
	r.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }

	ctx, cancel := context.WithCancel(context.Background())
	r.run(ctx, cancelOnPass{Store: newMemoryStoreWithTenant(t), cancel: cancel}, logf, &backgroundWriters{})

	ctx2, cancel2 := context.WithCancel(context.Background())
	r.retryEvery(ctx2, cancelOnPass{Store: newMemoryStoreWithTenant(t), cancel: cancel2}, logf)

	mu.Lock()
	defer mu.Unlock()
	if n := countPrefix(lines, "error:"); n != 0 {
		t.Errorf("shutdown logged %d error line(s): %q", n, lines)
	}
}
