package e2e

import (
	"fmt"
	"net/http"
	"os"
	"testing"

	"github.com/lennylabs/podium/internal/testenv"
	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/internal/testharness/cmdharness"
	"github.com/lennylabs/podium/internal/testharness/homeguard"
)

// TestMain loads the optional test.env (see internal/testenv) before the e2e
// suite runs, so the live Postgres, S3, and managed-backend journeys pick up
// their credentials from one file. Without the file the suite runs unchanged;
// each live test still self-skips on its own env gate.
//
// It also creates the directory msSigningKeyPath writes the shared
// standard-stack signing key into, and removes it once the suite returns, and
// it sets up cmdharness so the binaries the suite builds are removed then too.
//
// It disables HTTP keep-alives on the shared default transport. The suite's
// tests run in parallel, and httpClient, http.Get, and http.DefaultClient all
// send their requests through http.DefaultTransport. Every
// httptest.Server.Close calls http.DefaultTransport.CloseIdleConnections. For
// a response with no body, such as a HEAD response, a 304, or a 204, which
// several tests here request, net/http puts the connection back into the
// idle pool before it hands the response to the caller, so another test's
// Close in that window closes the request's own connection and the request
// fails with "transport connection broken: http: CloseIdleConnections
// called". With keep-alives off, no connection enters the pool. No test in
// the suite depends on connection reuse.
//
// The suite runs under homeguard.Run: HOME is a temporary directory for the
// test binary and for every subprocess that inherits its environment, and
// the run fails when the real ~/.podium changed while it ran.
func TestMain(m *testing.M) {
	testharness.DisableDefaultKeepAlives()
	os.Exit(homeguard.Run(func() int { return runSuite(m) }))
}

// runSuite loads test.env, creates the shared signing-key directory, and
// runs the suite with cmdharness set up.
func runSuite(m *testing.M) int {
	testenv.Load()
	dir, err := os.MkdirTemp("", "podium-e2e-signing-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "e2e: create the signing-key directory: %v\n", err)
		return 1
	}
	msSigningKeyDir = dir
	code := cmdharness.RunMain(m)
	_ = os.RemoveAll(dir)
	return code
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
