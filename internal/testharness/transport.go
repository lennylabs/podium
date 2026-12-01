package testharness

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"testing"
	"time"
)

// DisableDefaultKeepAlives turns off HTTP keep-alives on http.DefaultTransport.
// A package whose tests run in parallel and send requests through the default
// transport calls it from TestMain before the tests run.
//
// httptest.Server.Close calls http.DefaultTransport.CloseIdleConnections,
// which closes every connection in the transport's idle pool. A request whose
// response has no body, such as a 304, a 204, a HEAD response, or a response
// with Content-Length 0, is exposed to that call: net/http puts the
// connection back into the idle pool before it hands the response to the
// caller, so a CloseIdleConnections in that window closes the request's own
// connection, and the request fails with "net/http: HTTP/1.x transport
// connection broken: http: CloseIdleConnections called". Another test's
// Close can land in that window. With keep-alives off, no connection enters
// the pool, so the call has nothing to close.
func DisableDefaultKeepAlives() {
	if tr, ok := http.DefaultTransport.(*http.Transport); ok {
		tr.DisableKeepAlives = true
	}
}

// closeIdleHoldLimit bounds how long CloseIdleDuringBodilessResponse holds
// the transport's read loop after it closed the idle connections.
const closeIdleHoldLimit = 5 * time.Second

// CloseIdleDuringBodilessResponse sends one GET through tr to a server that
// answers 304 Not Modified, and calls tr.CloseIdleConnections in the window
// the DisableDefaultKeepAlives documentation describes: from the
// httptrace PutIdleConn hook, which runs after the connection entered the
// idle pool and before the response reaches the caller. The hook then holds
// the read loop until the request returns, so the request observes the
// closed connection rather than the response; the hold ends after
// closeIdleHoldLimit in any case. It returns the request's error, which is
// nil only when the request received the 304.
func CloseIdleDuringBodilessResponse(t testing.TB, tr *http.Transport) error {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	}))
	defer srv.Close()
	return closeIdleDuring(tr, srv.URL, closeIdleHoldLimit)
}

// closeIdleDuring sends one GET to target through tr, closes tr's idle
// connections from the PutIdleConn hook, and holds the read loop until the
// request returns or holdLimit passes. It returns the request's error, or an
// error when the answer is not a 304.
func closeIdleDuring(tr *http.Transport, target string, holdLimit time.Duration) error {
	returned := make(chan struct{})
	defer close(returned)
	trace := &httptrace.ClientTrace{PutIdleConn: closeIdleHook(tr, returned, holdLimit)}
	ctx := httptrace.WithClientTrace(context.Background(), trace)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return fmt.Errorf("build the request: %w", err)
	}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotModified {
		return fmt.Errorf("status %d, want %d", resp.StatusCode, http.StatusNotModified)
	}
	return nil
}

// closeIdleHook returns the PutIdleConn hook closeIdleDuring installs. For a
// connection that entered the idle pool it closes tr's idle connections and
// holds the read loop until returned closes or holdLimit passes. For one
// that did not, which net/http reports with the pool's error, such as a full
// pool for the host, there is no window, and the hook returns at once
// without closing anything. With keep-alives off net/http does not call the
// hook at all.
func closeIdleHook(tr *http.Transport, returned <-chan struct{}, holdLimit time.Duration) func(error) {
	return func(err error) {
		if err != nil {
			return
		}
		tr.CloseIdleConnections()
		holdUntil(returned, holdLimit)
	}
}

// holdUntil blocks until done closes or limit passes.
func holdUntil(done <-chan struct{}, limit time.Duration) {
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}
