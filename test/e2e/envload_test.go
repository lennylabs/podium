package e2e

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"testing"

	"github.com/lennylabs/podium/internal/testenv"
)

// TestMain loads the optional test.env (see internal/testenv) before the e2e
// suite runs, so the live Postgres, S3, and managed-backend journeys pick up
// their credentials from one file. Without the file the suite runs unchanged;
// each live test still self-skips on its own env gate.
//
// It also creates the directory msSigningKeyPath writes the shared
// standard-stack signing key into, and removes it once the suite returns.
//
// It disables HTTP keep-alives on the shared default transport. The suite's
// tests run in parallel, and httpClient, http.Get, and http.DefaultClient all
// send their requests through http.DefaultTransport. Every
// httptest.Server.Close, such as an audit receiver's at the end of a sibling
// test, calls http.DefaultTransport.CloseIdleConnections, which closes every
// pooled idle keep-alive connection, including one that another test's
// request has just taken from the pool. That request then fails with
// "transport connection broken: http: CloseIdleConnections called". A test
// that sends several requests to one server, as
// TestAuditDestinations_StdoutBrokenPipeKeepsServing does, reuses a pooled
// connection for each of them. With keep-alives off the pool stays empty, so
// another test's Close has no connection to break. No test in the suite
// depends on connection reuse.
func TestMain(m *testing.M) {
	if tr, ok := http.DefaultTransport.(*http.Transport); ok {
		tr.DisableKeepAlives = true
	}
	testenv.Load()
	dir, err := os.MkdirTemp("", "podium-e2e-signing-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "e2e: create the signing-key directory: %v\n", err)
		os.Exit(1)
	}
	msSigningKeyDir = dir
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// TestMain_DefaultTransportPoolsNoConnection pins the TestMain setting above:
// a second request through the default transport opens a new connection
// rather than reusing the first one from the idle pool, so no request in the
// suite holds a pooled connection that another test's httptest.Server.Close
// can close under it.
func TestMain_DefaultTransportPoolsNoConnection(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()
	for i := range 2 {
		var reused bool
		trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused }}
		req, err := http.NewRequestWithContext(httptrace.WithClientTrace(t.Context(), trace), http.MethodGet, srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := httpClient.Do(req)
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
