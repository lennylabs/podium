package server_test

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"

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
		server.WithReadinessChecks(func(context.Context) error { return nil }),
		server.WithDraining(draining.Load))
	if status, body := readReadyz(t, ts.URL); status != http.StatusOK || body.Mode != "ready" {
		t.Fatalf("/readyz before the drain = %d %q; want 200 ready", status, body.Mode)
	}
	draining.Store(true)
	for _, m := range []server.Mode{server.ModeReady, server.ModeReadOnly} {
		mode.Set(m)
		if status, body := readReadyz(t, ts.URL); status != http.StatusServiceUnavailable || body.Mode != "not_ready" {
			t.Errorf("/readyz while draining in %s = %d %q; want 503 not_ready", m, status, body.Mode)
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
	if status, body := readReadyz(t, ts.URL); status != http.StatusOK || body.Mode != "ready" {
		t.Errorf("/readyz after the drain state clears = %d %q; want 200 ready", status, body.Mode)
	}
}
