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

// openStream opens GET /v1/events on h through a transport of its own and
// returns a channel that receives the time the stream ended.
func openStream(t *testing.T, h *drainHarness) <-chan time.Time {
	t.Helper()
	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+h.addr+"/v1/events", nil)
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("open stream: %v %v", resp, err)
	}
	ended := make(chan time.Time, 1)
	go func() {
		defer func() { _ = resp.Body.Close() }()
		_, _ = io.Copy(io.Discard, bufio.NewReader(resp.Body))
		ended <- time.Now()
	}()
	return ended
}

// closeIdleClients closes the idle connections the test's other clients keep,
// such as the harness's readiness probes. net/http's Shutdown waits up to 5
// seconds for a connection that carries no request yet, so a client socket
// left open would stretch the stop by that grace and hide what the test
// measures.
func closeIdleClients() {
	http.DefaultTransport.(*http.Transport).CloseIdleConnections()
}

// Spec: §7.6 (Stop), §13.12 (Shutdown) — a change-event stream open at the
// signal ends when the drain delay begins, well before the delay ends, and a
// stream request during the delay is refused with 503 registry.unavailable
// while other requests are still served.
func TestRun_DrainDelayEndsChangeEventStreams(t *testing.T) {
	h := startDrainHarness(t, "2s")
	ended := openStream(t, h)
	closeIdleClients()
	start := time.Now()
	h.cancel()
	select {
	case at := <-ended:
		if at.Sub(start) > time.Second {
			t.Fatalf("the stream ended %v after the signal; want it to end when the 2s delay began", at.Sub(start))
		}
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
// PODIUM_SHUTDOWN_TIMEOUT (15s here) and the run ends without logging a
// stopped drain. The whole stop is bounded above net/http's 5-second grace for
// a connection that carries no request, plus a margin, so the bound measures
// the stream and not that grace.
func TestRun_ZeroDrainDelayEndsChangeEventStreamsAtTheSignal(t *testing.T) {
	h := startDrainHarness(t, "0s")
	ended := openStream(t, h)
	closeIdleClients()
	start := time.Now()
	h.cancel()
	select {
	case at := <-ended:
		if at.Sub(start) > time.Second {
			t.Fatalf("the stream ended %v after the signal, want at the signal", at.Sub(start))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the open stream did not end at the signal")
	}
	if err := h.wait(15 * time.Second); err != nil {
		t.Errorf("run = %v, want nil", err)
	}
	if took := time.Since(start); took > 8*time.Second {
		t.Errorf("the stop took %v with a stream open; want it within net/http's 5s grace plus a margin, far below the 15s deadline", took)
	}
	if strings.Contains(h.logs.String(), "stopped waiting") {
		t.Errorf("the stop waited on the stream:\n%s", h.logs.String())
	}
}
