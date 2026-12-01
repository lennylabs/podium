package serverboot

import (
	"context"
	"math/rand/v2"
	"time"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/pkg/store"
)

// unservedRetry is the schedule a start follows when its unserved-row pass
// fails: jittered exponential backoff from first up to max between attempts
// for at most budget before the start serves, then one attempt every every
// minute until a pass succeeds. The clock, the sleep, and the jitter are
// injected so a test drives the schedule without waiting.
//
// Spec: §8.4
type unservedRetry struct {
	// pass runs the unserved-row pass once; tombstoneUnservedRows in
	// production.
	pass   func(context.Context, store.Store, time.Time, func(string, ...any)) error
	clock  clock.Clock
	sleep  func(context.Context, time.Duration) error
	jitter func(time.Duration) time.Duration
	first  time.Duration
	max    time.Duration
	budget time.Duration
	every  time.Duration
}

// defaultUnservedRetry is the §8.4 schedule: one second doubling to thirty,
// for five minutes, then every minute.
var defaultUnservedRetry = unservedRetry{
	pass:   tombstoneUnservedRows,
	clock:  clock.Real{},
	sleep:  sleepContext,
	jitter: fullJitter,
	first:  time.Second,
	max:    30 * time.Second,
	budget: 5 * time.Minute,
	every:  time.Minute,
}

// sleepContext waits d or until ctx ends, and returns ctx's error then.
func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// fullJitter returns a wait drawn uniformly from (0, d], so replicas that
// failed together do not retry together.
func fullJitter(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	return time.Duration(rand.Int64N(int64(d))) + 1
}

// startUnservedPass runs the pass at a start, retrying a failure on the
// default schedule before the start serves. A retry after the start runs as
// one of writers, so the shutdown waits for a pass in flight before it closes
// the store (§13.12).
//
// Spec: §8.4, §13.12
func startUnservedPass(ctx context.Context, st store.Store, logf func(string, ...any), writers *backgroundWriters) {
	defaultUnservedRetry.run(ctx, st, logf, writers)
}

// run runs the pass and, while it fails, runs it again with jittered backoff
// until the budget is spent. A pass that still fails is logged as an error,
// because the rows an earlier release left stay served until a pass
// succeeds, and is retried every r.every on a goroutine that ends with ctx or
// with the first pass that succeeds and that writers counts; the store
// retention sweeps retry it as well. run returns once the start may serve.
//
// Spec: §8.4, §13.12
func (r unservedRetry) run(ctx context.Context, st store.Store, logf func(string, ...any), writers *backgroundWriters) {
	start := r.clock.Now()
	err := r.pass(ctx, st, start, logf)
	for delay := r.first; err != nil; delay = min(delay*2, r.max) {
		wait := r.jitter(delay)
		if r.clock.Now().Add(wait).Sub(start) > r.budget {
			break
		}
		logf("warning: %v; retrying the unserved-row pass in %s", err, wait)
		if r.sleep(ctx, wait) != nil {
			return
		}
		err = r.pass(ctx, st, r.clock.Now(), logf)
	}
	// A pass the stopping process cancelled says nothing about the rows, so
	// it logs no error and schedules no retry.
	if err == nil || ctx.Err() != nil {
		return
	}
	logf("error: %v; rows an earlier release left may stay served until an unserved-row pass succeeds; retrying every %s", err, r.every)
	writers.Go("unserved-row retry", func() { r.retryEvery(ctx, st, logf) })
}

// retryEvery runs the pass every r.every until one succeeds or ctx ends.
//
// Spec: §8.4
func (r unservedRetry) retryEvery(ctx context.Context, st store.Store, logf func(string, ...any)) {
	for {
		if r.sleep(ctx, r.every) != nil {
			return
		}
		err := r.pass(ctx, st, r.clock.Now(), logf)
		if err == nil {
			logf("unserved-row pass succeeded after the start")
			return
		}
		if ctx.Err() != nil {
			return
		}
		logf("error: %v; rows an earlier release left may stay served until an unserved-row pass succeeds; retrying every %s", err, r.every)
	}
}
