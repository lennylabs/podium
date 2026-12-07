package server_test

import (
	"context"
	"net/http"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/registry/server"
)

// hammerReadyz sends n concurrent /readyz requests over fresh connections
// and waits for every answer, failing on a status other than want.
func hammerReadyz(t *testing.T, url string, n, want int) {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := client.Get(url + "/readyz")
			if err != nil {
				t.Errorf("GET /readyz: %v", err)
				return
			}
			_ = resp.Body.Close()
			if resp.StatusCode != want {
				t.Errorf("/readyz status = %d, want %d", resp.StatusCode, want)
			}
		}()
	}
	wg.Wait()
}

// settledGoroutines waits up to 2 s for the goroutine count to fall to
// limit or below, which lets closed connections' goroutines exit, and
// returns the last count it read.
func settledGoroutines(limit int) int {
	deadline := time.Now().Add(2 * time.Second)
	n := runtime.NumGoroutine()
	for n > limit && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		n = runtime.NumGoroutine()
	}
	return n
}

// Spec: §13.9 (Probes) — a metadata store, an object store, and a lag
// read that accept the request and never answer, as lib/pq does during
// its connection handshake, hold at most one call each: repeated /readyz
// requests answer at the deadline without starting a second call, so the
// goroutine count stays bounded however often a load balancer checks.
// Not parallel: it counts the process's goroutines. Run with -race.
func TestReadyz_HungDependenciesHoldOneCallEach(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var storeCalls, objectCalls, lagCalls atomic.Int32
	hang := func(calls *atomic.Int32) server.ReadinessCheck {
		return func(context.Context) error {
			calls.Add(1)
			<-release
			return nil
		}
	}
	ts, _ := newHealthFixture(t,
		server.WithStoreReadiness(hang(&storeCalls)),
		server.WithDegradingReadiness(server.DependencyObjectStore, hang(&objectCalls)),
		server.WithLagReporter(func(context.Context) int {
			lagCalls.Add(1)
			<-release
			return 0
		}),
	)

	hammerReadyz(t, ts.URL, 1, http.StatusServiceUnavailable)
	base := settledGoroutines(0)
	for range 3 {
		hammerReadyz(t, ts.URL, 30, http.StatusServiceUnavailable)
	}
	if n := settledGoroutines(base + 5); n > base+5 {
		t.Errorf("goroutines grew from %d to %d over 90 /readyz requests against hung dependencies", base, n)
	}
	for name, c := range map[string]*atomic.Int32{"store": &storeCalls, "object store": &objectCalls, "lag": &lagCalls} {
		if got := c.Load(); got != 1 {
			t.Errorf("%s calls = %d, want 1 while the first call is still in flight", name, got)
		}
	}
}

// Spec: §13.9 (Probes) — a /readyz that arrives while a call is in flight
// reuses that call's result when it finishes within the request's
// deadline, and the next /readyz after the call returns starts a new one.
func TestReadyz_ConcurrentRequestsShareOneCall(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	release := make(chan struct{})
	ts, _ := newHealthFixture(t,
		server.WithStoreReadiness(passing),
		server.WithDegradingReadiness(server.DependencyObjectStore, func(context.Context) error {
			if calls.Add(1) == 1 {
				<-release
			}
			return errProbe
		}),
	)
	results := make(chan readyzResult, 5)
	for range 5 {
		go func() {
			st, body := readReadyz(t, ts.URL)
			results <- readyzResult{st, body.Mode}
		}()
	}
	time.Sleep(300 * time.Millisecond) // let every request join the call
	close(release)
	for range 5 {
		if r := <-results; r.status != http.StatusOK || r.mode != "degraded" {
			t.Errorf("/readyz = (%d, %q), want (200, degraded) from the shared call", r.status, r.mode)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("object-store calls = %d, want 1 shared by 5 concurrent requests", got)
	}
	if _, body := readReadyz(t, ts.URL); body.Mode != "degraded" || calls.Load() != 2 {
		t.Errorf("after the call returned: mode %q, calls %d; want degraded from a new call (2)", body.Mode, calls.Load())
	}
}

type readyzResult struct {
	status int
	mode   string
}

// Spec: §13.9 (Probes) — a probe that panics counts as failed, the next
// /readyz starts a fresh call, and the process survives: the call runs
// outside the handler goroutine, so an unrecovered panic would end it.
func TestReadyz_PanickingProbeCountsAsFailed(t *testing.T) {
	t.Parallel()
	var objectCalls, storeCalls, lagCalls atomic.Int32
	ts, _ := newHealthFixture(t,
		server.WithStoreReadiness(func(context.Context) error {
			if storeCalls.Add(1) == 1 {
				panic("postgres://alice:alice-secret@db/podium")
			}
			return nil
		}),
		server.WithDegradingReadiness(server.DependencyObjectStore, func(context.Context) error {
			if objectCalls.Add(1) == 1 {
				panic("object store client")
			}
			return nil
		}),
		server.WithLagReporter(func(context.Context) int {
			if lagCalls.Add(1) == 1 {
				panic("lag read")
			}
			return 4
		}),
	)

	st, body := readReadyz(t, ts.URL)
	if st != http.StatusServiceUnavailable || body.Mode != "not_ready" ||
		len(body.Degraded) != 1 || body.Degraded[0] != "object_store" || body.ReplicationLagSecs != 0 {
		t.Fatalf("/readyz with panicking checks = (%d, %+v), want (503, not_ready, [object_store], lag 0)", st, body)
	}
	st, body = readReadyz(t, ts.URL)
	if st != http.StatusOK || body.Mode != "ready" || body.Degraded != nil || body.ReplicationLagSecs != 4 {
		t.Errorf("next /readyz = (%d, %+v), want (200, ready, no list, lag 4) from fresh calls", st, body)
	}
	for name, c := range map[string]*atomic.Int32{"store": &storeCalls, "object store": &objectCalls, "lag": &lagCalls} {
		if got := c.Load(); got != 2 {
			t.Errorf("%s calls = %d, want 2: the panicked call, then a fresh one", name, got)
		}
	}
}
