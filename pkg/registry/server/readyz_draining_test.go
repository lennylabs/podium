package server_test

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/registry/server"
)

// Spec: §13.9, §13.12 (PODIUM_SHUTDOWN_DRAIN_DELAY) — while the registry
// drains for a stop, /readyz answers 503 with mode not_ready whatever its
// dependency probes and the read-only state report, and /healthz answers as
// it does while the registry serves. Once the drain state clears, /readyz
// follows the probes again.
func TestReadyz_DrainingIsNotReadyWhateverTheProbes(t *testing.T) {
	t.Parallel()
	var draining atomic.Bool
	ts, mode := newHealthFixture(t,
		server.WithStoreReadiness(func(context.Context) error { return nil }),
		server.WithDegradingReadiness(server.DependencyObjectStore, func(context.Context) error { return errors.New("object store down") }),
		server.WithDraining(draining.Load))
	if status, body := readReadyz(t, ts.URL); status != http.StatusOK || body.Mode != "degraded" {
		t.Fatalf("/readyz before the drain = %d %q; want 200 degraded", status, body.Mode)
	}
	draining.Store(true)
	for _, m := range []server.Mode{server.ModeReady, server.ModeReadOnly} {
		mode.Set(m)
		if status, body := readReadyz(t, ts.URL); status != http.StatusServiceUnavailable || body.Mode != "not_ready" || len(body.Degraded) != 0 {
			t.Errorf("/readyz while draining in %s = %d %q degraded %v; want 503 not_ready with no degraded list", m, status, body.Mode, body.Degraded)
		}
	}
	mode.Set(server.ModeReady)
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("/healthz while draining = %d; want 200", resp.StatusCode)
	}
	draining.Store(false)
	if status, body := readReadyz(t, ts.URL); status != http.StatusOK || body.Mode != "degraded" {
		t.Errorf("/readyz after the drain state clears = %d %q; want the probes' 200 degraded", status, body.Mode)
	}
}

// Spec: §13.9 — a draining registry runs no dependency probe, so /readyz
// answers at once even while a dependency hangs.
func TestReadyz_DrainingRunsNoProbe(t *testing.T) {
	t.Parallel()
	var probes atomic.Int32
	var draining atomic.Bool
	draining.Store(true)
	ts, _ := newHealthFixture(t,
		server.WithStoreReadiness(func(ctx context.Context) error {
			probes.Add(1)
			<-ctx.Done()
			return ctx.Err()
		}),
		server.WithDegradingReadiness(server.DependencyObjectStore, func(ctx context.Context) error {
			probes.Add(1)
			<-ctx.Done()
			return ctx.Err()
		}),
		server.WithDraining(draining.Load))
	start := time.Now()
	if status, body := readReadyz(t, ts.URL); status != http.StatusServiceUnavailable || body.Mode != "not_ready" {
		t.Errorf("/readyz while draining = %d %q; want 503 not_ready", status, body.Mode)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("/readyz while draining took %v; want an answer without the probes", took)
	}
	if n := probes.Load(); n != 0 {
		t.Errorf("a draining /readyz ran %d probe(s); want none", n)
	}
}
