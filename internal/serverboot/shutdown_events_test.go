package serverboot

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// openStream opens GET /v1/events on h and returns a channel that closes when
// the stream ends.
func openStream(t *testing.T, h *drainHarness) <-chan struct{} {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+h.addr+"/v1/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("open stream: %v %v", resp, err)
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		defer func() { _ = resp.Body.Close() }()
		_, _ = io.Copy(io.Discard, bufio.NewReader(resp.Body))
	}()
	return ended
}

// Spec: §7.6 (Stop), §13.12 (Shutdown) — a change-event stream open at the
// signal ends when the drain delay begins, well before the delay ends, and a
// stream request during the delay is refused with 503 registry.unavailable
// while other requests are still served.
func TestRun_DrainDelayEndsChangeEventStreams(t *testing.T) {
	h := startDrainHarness(t, "2s")
	ended := openStream(t, h)
	start := time.Now()
	h.cancel()
	select {
	case <-ended:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("the open stream did not end when the drain delay began")
	}
	resp, err := http.Get("http://" + h.addr + "/v1/events")
	if err != nil {
		t.Fatalf("stream request during the delay: %v", err)
	}
	var env struct {
		Code string `json:"code"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&env)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || env.Code != "registry.unavailable" {
		t.Fatalf("stream request during the delay = %d %q, want 503 registry.unavailable", resp.StatusCode, env.Code)
	}
	if status, _, _, err := h.get("/healthz"); err != nil || status != http.StatusOK {
		t.Fatalf("/healthz during the delay = %d %v, want 200", status, err)
	}
	if took := time.Since(start); took >= 2*time.Second {
		t.Fatalf("the checks ran past the delay (%v); the host is too slow for this test", took)
	}
	if err := h.wait(10 * time.Second); err != nil {
		t.Errorf("run = %v", err)
	}
}

// Spec: §7.6 (Stop), §13.12 (Shutdown) — with a 0s delay the stream ends at
// the signal, so an open stream no longer holds the shutdown until
// PODIUM_SHUTDOWN_TIMEOUT and the run ends without logging a stopped drain.
func TestRun_ZeroDrainDelayEndsChangeEventStreamsAtTheSignal(t *testing.T) {
	h := startDrainHarness(t, "0s")
	ended := openStream(t, h)
	start := time.Now()
	h.cancel()
	<-ended
	if err := h.wait(10 * time.Second); err != nil {
		t.Errorf("run = %v, want nil", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("the stop took %v with a stream open; want it well within the 15s deadline", took)
	}
	if strings.Contains(h.logs.String(), "stopped waiting") {
		t.Errorf("the stop waited on the stream:\n%s", h.logs.String())
	}
}
