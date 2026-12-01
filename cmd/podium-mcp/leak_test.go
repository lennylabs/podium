package main

import (
	"net/http"
	"testing"

	"go.uber.org/goleak"

	"github.com/lennylabs/podium/internal/testharness"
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
// TestMain also disables HTTP keep-alives on the shared default transport,
// through which the MCP server under test sends its registry requests. The
// package's tests run in parallel, and every httptest.Server.Close calls
// http.DefaultTransport.CloseIdleConnections. For a response with no body,
// such as the registry's 304, net/http puts the connection back into the idle
// pool before it hands the response to the caller, so a Close in another test
// that lands in that window closes the request's own connection, and the
// request fails with "transport connection broken: http:
// CloseIdleConnections called". TestRevalidatedLatest_RefreshesOnlyAfterVerification/304_refused
// failed that way in CI run 46507230849. With keep-alives off, no connection
// enters the pool. No test in this package depends on connection reuse.
func TestMain(m *testing.M) {
	testharness.DisableDefaultKeepAlives()
	goleak.VerifyTestMain(m)
}

// TestMain_BodilessResponseSurvivesCloseIdle pins the TestMain setting: a
// CloseIdleConnections on the default transport, in the window between a
// 304's connection entering the idle pool and the response reaching the
// caller, leaves the request's 304 intact. Without the setting the request
// fails with "CloseIdleConnections called".
func TestMain_BodilessResponseSurvivesCloseIdle(t *testing.T) {
	t.Parallel()
	tr, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		t.Fatalf("http.DefaultTransport is %T, want *http.Transport", http.DefaultTransport)
	}
	if err := testharness.CloseIdleDuringBodilessResponse(t, tr); err != nil {
		t.Fatalf("a 304 through the default transport: %v", err)
	}
}
