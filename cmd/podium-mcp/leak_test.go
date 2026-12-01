package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"testing"

	"go.uber.org/goleak"
)

// Spec: §6.4 / §6.3.2.1 — the stdio bridge's serve loop starts two
// long-running goroutines for the lifetime of the session: the overlay
// watcher (startOverlayWatch) and the session-token watcher (startTokenWatch),
// plus an optional metrics listener. Each returns a stop function the serve
// loop defers, so the goroutines, their fsnotify watchers, and the signal
// registration are released when stdin reaches EOF and serve returns. This
// goroutine-leak guard asserts the package's tests leave no goroutine running
// past their scope, so a regression that drops a stop on one of the watch
// loops (a genuine leak) fails the test binary instead of surviving silently.
//
// TestMain also disables HTTP keep-alives on the shared default transport.
// The package's tests run in parallel, each with its own httptest.Server, and
// the MCP server under test sends its registry requests through
// http.DefaultTransport. httptest.Server.Close calls
// http.DefaultTransport.CloseIdleConnections, which closes every pooled idle
// keep-alive connection, including one that another test's request has just
// taken from the pool. That request then fails with "transport connection
// broken: http: CloseIdleConnections called", as
// TestRevalidatedLatest_RefreshesOnlyAfterVerification/304_refused did in CI
// run 46507230849. With keep-alives off the pool stays empty, so another
// test's Close has no connection to break. No test in this package depends on
// connection reuse.
func TestMain(m *testing.M) {
	if tr, ok := http.DefaultTransport.(*http.Transport); ok {
		tr.DisableKeepAlives = true
	}
	goleak.VerifyTestMain(m)
}

// TestMain_DefaultTransportPoolsNoConnection pins the TestMain setting above:
// a second request through the default transport opens a new connection
// rather than reusing the first one from the idle pool, so no request in this
// package holds a pooled connection that another test's
// httptest.Server.Close can close under it.
func TestMain_DefaultTransportPoolsNoConnection(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()
	client := &http.Client{}
	for i := range 2 {
		var reused bool
		trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused }}
		req, err := http.NewRequestWithContext(httptrace.WithClientTrace(t.Context(), trace), http.MethodGet, srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("request %d: %v", i+1, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if reused {
			t.Errorf("request %d reused a pooled connection of the default transport", i+1)
		}
	}
}
