package e2e

import (
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

// Spec: §13.12 — through the binary, `podium config show --server` reports
// PODIUM_SHUTDOWN_TIMEOUT with its source, and a value the registry refuses to
// start with as the value set, marked invalid, with the config.invalid
// refusal as a warning.
func TestShutdownTimeout_ConfigShowReportsTheValue(t *testing.T) {
	t.Parallel()
	out := runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_SHUTDOWN_TIMEOUT=2m"}, "config", "show", "--server")
	cliWantExit(t, out, 0, "config show --server with PODIUM_SHUTDOWN_TIMEOUT=2m")
	cliContains(t, out.Stdout, "shutdown.timeout", "config show settings")
	cliContains(t, out.Stdout, "2m0s", "config show settings")
	cliContains(t, out.Stdout, "PODIUM_SHUTDOWN_TIMEOUT", "config show source")

	out = runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_SHUTDOWN_TIMEOUT=10ms"}, "config", "show", "--server")
	cliWantExit(t, out, 0, "config show --server with an invalid PODIUM_SHUTDOWN_TIMEOUT")
	cliContains(t, out.Stderr, "warning: config.invalid: PODIUM_SHUTDOWN_TIMEOUT must be a duration of at least 1s", "config show warning")
	cliContains(t, out.Stdout, "10ms (invalid)", "config show settings")
}

// Spec: §13.12 — a PODIUM_SHUTDOWN_TIMEOUT that does not parse, or that is
// shorter than 1s, refuses startup with config.invalid naming the variable.
func TestShutdownTimeout_StartupRefusesBadValues(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"10ms", "soon"} {
		out := runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_SHUTDOWN_TIMEOUT=" + v}, "serve", "--standalone")
		combined := out.Stderr + out.Stdout
		if out.Exit == 0 || !strings.Contains(combined, "config.invalid: PODIUM_SHUTDOWN_TIMEOUT") {
			t.Errorf("serve with PODIUM_SHUTDOWN_TIMEOUT=%s: exit=%d\n%s", v, out.Exit, combined)
		}
	}
}

// Spec: §13.12 (PODIUM_SHUTDOWN_TIMEOUT) — through the binary, a registry
// stopped while a request is still open stops waiting for the drain at the
// deadline and logs the method and path of the request still in flight, here
// a bulk load whose body the client has not finished sending, and no part of
// its query string. A change-event stream no longer serves as the open
// request, because the registry ends it when the stop begins (§7.6 Stop).
func TestShutdownTimeout_DrainLogsRequestsStillInFlight(t *testing.T) {
	t.Parallel()
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_SHUTDOWN_TIMEOUT=1s"}, "serve", "--standalone")
	conn, err := net.Dial("tcp", strings.TrimPrefix(srv.BaseURL, "http://"))
	if err != nil {
		t.Fatalf("dial the server: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := fmt.Fprintf(conn, "POST /v1/artifacts:batchLoad?note=secret-query HTTP/1.1\r\nHost: registry\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{"); err != nil {
		t.Fatalf("send the partial request: %v", err)
	}
	time.Sleep(200 * time.Millisecond) // the handler is reading the body

	start := time.Now()
	if err := srv.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("signal the server: %v", err)
	}
	select {
	case <-srv.exited:
	case <-time.After(20 * time.Second):
		t.Fatalf("the server did not stop after the shutdown deadline\nlog:\n%s", srv.log())
	}
	if took := time.Since(start); took < time.Second {
		t.Errorf("the server stopped after %s, before the 1s deadline, with a request open", took)
	}
	log := srv.log()
	want := "shutdown: stopped waiting at the PODIUM_SHUTDOWN_TIMEOUT deadline for requests still in flight: POST /v1/artifacts:batchLoad"
	if !strings.Contains(log, want) {
		t.Errorf("log does not name the request still in flight\nwant %q\nlog:\n%s", want, log)
	}
	if strings.Contains(log, "secret-query") {
		t.Errorf("log holds the request's query string:\n%s", log)
	}
}
