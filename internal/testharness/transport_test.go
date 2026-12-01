package testharness

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A CloseIdleConnections between the moment a 304's connection enters the
// idle pool and the moment the response reaches the caller breaks the
// request on a transport with keep-alives on, and leaves it untouched on one
// with keep-alives off, which is the transport DisableDefaultKeepAlives
// configures.
func TestCloseIdleDuringBodilessResponse(t *testing.T) {
	t.Parallel()
	err := CloseIdleDuringBodilessResponse(t, &http.Transport{})
	if err == nil || !strings.Contains(err.Error(), "CloseIdleConnections called") {
		t.Errorf("keep-alives on: err = %v, want the request broken by CloseIdleConnections", err)
	}
	if err := CloseIdleDuringBodilessResponse(t, &http.Transport{DisableKeepAlives: true}); err != nil {
		t.Errorf("keep-alives off: %v, want the 304", err)
	}
}

// DisableDefaultKeepAlives turns keep-alives off on the default transport. The
// test restores the setting, so it runs alone rather than in parallel.
func TestDisableDefaultKeepAlives(t *testing.T) {
	tr, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		t.Fatalf("http.DefaultTransport is %T, want *http.Transport", http.DefaultTransport)
	}
	prev := tr.DisableKeepAlives
	t.Cleanup(func() { tr.DisableKeepAlives = prev })
	tr.DisableKeepAlives = false
	DisableDefaultKeepAlives()
	if !tr.DisableKeepAlives {
		t.Error("keep-alives are still on")
	}
}

// The hook returns at once, closing nothing and holding nothing, for a
// connection that did not enter the idle pool. It is called directly because
// net/http reports that case only for a full pool, which a single request
// does not produce.
func TestCloseIdleHook_ConnectionNotPooled(t *testing.T) {
	t.Parallel()
	returned := make(chan struct{})
	defer close(returned)
	done := make(chan struct{})
	go func() {
		closeIdleHook(&http.Transport{}, returned, time.Hour)(errors.New("the pool for the host is full"))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the hook held the read loop for a connection that did not enter the pool")
	}
}

// A target that does not parse fails before a request is sent, and an answer
// other than 304 is reported as such.
func TestCloseIdleDuring_Refusals(t *testing.T) {
	t.Parallel()
	if err := closeIdleDuring(&http.Transport{}, "http://[::1", time.Second); err == nil || !strings.Contains(err.Error(), "build the request") {
		t.Errorf("unparsable target: err = %v, want a request build error", err)
	}
	var served atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		served.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	err := closeIdleDuring(&http.Transport{DisableKeepAlives: true}, srv.URL, time.Second)
	if err == nil || !strings.Contains(err.Error(), "status 204, want 304") || served.Load() != 1 {
		t.Errorf("204 answer: err = %v after %d requests, want a status error after one", err, served.Load())
	}
}

// holdUntil returns when its channel closes and, with the channel open, when
// the limit passes.
func TestHoldUntil(t *testing.T) {
	t.Parallel()
	done := make(chan struct{})
	close(done)
	holdUntil(done, time.Hour)
	start := time.Now()
	holdUntil(make(chan struct{}), 10*time.Millisecond)
	if time.Since(start) < 10*time.Millisecond {
		t.Error("holdUntil returned before its limit with the channel open")
	}
}
