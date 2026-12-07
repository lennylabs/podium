package e2e

import (
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness/cmdharness"
)

// drainStatus GETs path on a new connection and returns the status and
// whether the response closed the connection, or the dial error.
func drainStatus(base, path string) (int, bool, error) {
	tr := &http.Transport{}
	defer tr.CloseIdleConnections()
	resp, err := (&http.Client{Timeout: 3 * time.Second, Transport: tr}).Get(base + path)
	if err != nil {
		return 0, false, err
	}
	_ = resp.Body.Close()
	return resp.StatusCode, resp.Close, nil
}

// Spec: §13.12 (PODIUM_SHUTDOWN_DRAIN_DELAY), §13.9 — through the binary, a
// registry stopped with a drain delay logs the delay, answers /readyz with
// 503 while /healthz answers 200, marks each response Connection: close, keeps
// accepting connections until the delay ends, then refuses them, logs the
// shutdown, and exits 0.
func TestShutdownDrain_ReadinessDropsBeforeTheListenerCloses(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the drain is driven by a stop signal, which Windows does not deliver")
	}
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_SHUTDOWN_DRAIN_DELAY=3s"}, "serve", "--standalone")
	if st, closed, err := drainStatus(srv.BaseURL, "/readyz"); err != nil || st != 200 || closed {
		t.Fatalf("/readyz before the signal = %d closed=%v %v; want 200 on a kept-alive connection", st, closed, err)
	}
	start := time.Now()
	if err := srv.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("signal the server: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	for time.Since(start) < 2500*time.Millisecond {
		if st, closed, err := drainStatus(srv.BaseURL, "/readyz"); err != nil || st != 503 || !closed {
			t.Errorf("/readyz %v after the signal = %d closed=%v %v; want 503 with Connection: close", time.Since(start).Round(time.Millisecond), st, closed, err)
		}
		if st, _, err := drainStatus(srv.BaseURL, "/healthz"); err != nil || st != 200 {
			t.Errorf("/healthz %v after the signal = %d %v; want 200", time.Since(start).Round(time.Millisecond), st, err)
		}
		time.Sleep(300 * time.Millisecond)
	}
	select {
	case <-srv.exited:
	case <-time.After(20 * time.Second):
		t.Fatalf("the server did not stop after the drain delay\nlog:\n%s", srv.log())
	}
	if took := time.Since(start); took < 3*time.Second {
		t.Errorf("the server stopped %v after the signal, before the 3s delay ended", took)
	}
	if code := srv.cmd.ProcessState.ExitCode(); code != 0 {
		t.Errorf("exit code %d; want 0 after a graceful stop\nlog:\n%s", code, srv.log())
	}
	u, _ := url.Parse(srv.BaseURL)
	if c, err := net.DialTimeout("tcp", u.Host, time.Second); err == nil {
		_ = c.Close()
		t.Error("the stopped registry still accepts connections")
	}
	log := srv.log()
	drainAt := strings.Index(log, "podium-server draining for 3s before it stops accepting connections (PODIUM_SHUTDOWN_DRAIN_DELAY)")
	stopAt := strings.Index(log, "podium-server shutting down")
	if drainAt < 0 || stopAt < drainAt {
		t.Errorf("the log does not name the drain before the shutdown\nlog:\n%s", log)
	}
}

// Spec: §13.12 (PODIUM_SHUTDOWN_DRAIN_DELAY) — a second stop signal during the
// drain delay ends the process at once with exit status 128 plus the signal
// number, 130 for SIGINT, so no shutdown begins.
func TestShutdownDrain_SecondSignalEndsTheProcess(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the drain is driven by a stop signal, which Windows does not deliver")
	}
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_SHUTDOWN_DRAIN_DELAY=1m"}, "serve", "--standalone")
	if err := srv.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("signal the server: %v", err)
	}
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(srv.log(), "draining for 1m0s"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the server did not start draining\nlog:\n%s", srv.log())
		}
	}
	start := time.Now()
	if err := srv.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("signal the server again: %v", err)
	}
	select {
	case <-srv.exited:
	case <-time.After(10 * time.Second):
		t.Fatalf("a second signal did not end the process\nlog:\n%s", srv.log())
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("the process ended %v after the second signal; want at once", took)
	}
	if code := srv.cmd.ProcessState.ExitCode(); code != 130 {
		t.Errorf("exit code %d; want 130, 128 plus SIGINT's number", code)
	}
	if strings.Contains(srv.log(), "podium-server shutting down") {
		t.Errorf("a shutdown began after the second signal\nlog:\n%s", srv.log())
	}
}

// Spec: §13.12 (PODIUM_SHUTDOWN_DRAIN_DELAY), §13.10 — a standalone registry
// takes no drain delay by default, so an interrupt stops it at once.
func TestShutdownDrain_StandaloneStopsAtOnce(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the stop is driven by a signal, which Windows does not deliver")
	}
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir()}, "serve", "--standalone")
	start := time.Now()
	if err := srv.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("signal the server: %v", err)
	}
	select {
	case <-srv.exited:
	case <-time.After(10 * time.Second):
		t.Fatalf("the standalone server did not stop\nlog:\n%s", srv.log())
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("the standalone server stopped %v after the signal; want at once", took)
	}
	if strings.Contains(srv.log(), "draining for") {
		t.Errorf("a standalone registry drained by default\nlog:\n%s", srv.log())
	}
}

// Spec: §13.12 (PODIUM_SHUTDOWN_DRAIN_DELAY) — through the binary, `podium
// config show --server` reports the drain delay with its source: the 5s
// default on a Postgres registry, 0s on a standalone one, the value as set,
// and a value the registry refuses marked invalid with the refusal as a
// warning. Such a value refuses startup with config.invalid.
func TestShutdownDrain_ConfigShowAndRefusal(t *testing.T) {
	t.Parallel()
	show := func(env ...string) cliResult {
		out := runPodium(t, "", append([]string{"HOME=" + t.TempDir()}, env...), "config", "show", "--server")
		cliWantExit(t, out, 0, "config show --server")
		return out
	}
	out := show("PODIUM_REGISTRY_STORE=postgres", "PODIUM_POSTGRES_DSN=postgres://podium@db.acme.com/podium")
	cliContains(t, out.Stdout, "shutdown.drain_delay", "config show settings")
	if !strings.Contains(lineOf(out.Stdout, "shutdown.drain_delay"), "5s") {
		t.Errorf("a Postgres registry's drain delay row is %q; want 5s", lineOf(out.Stdout, "shutdown.drain_delay"))
	}
	if row := lineOf(show().Stdout, "shutdown.drain_delay"); !strings.Contains(row, "0s") || !strings.Contains(row, "default") {
		t.Errorf("a standalone registry's drain delay row is %q; want 0s from the default", row)
	}
	if row := lineOf(show("PODIUM_SHUTDOWN_DRAIN_DELAY=7s").Stdout, "shutdown.drain_delay"); !strings.Contains(row, "7s") || !strings.Contains(row, "PODIUM_SHUTDOWN_DRAIN_DELAY") {
		t.Errorf("the drain delay row is %q; want 7s from PODIUM_SHUTDOWN_DRAIN_DELAY", row)
	}
	out = show("PODIUM_SHUTDOWN_DRAIN_DELAY=-1s")
	cliContains(t, out.Stderr, "warning: config.invalid: PODIUM_SHUTDOWN_DRAIN_DELAY must be a duration of 0s or more", "config show warning")
	cliContains(t, out.Stdout, "-1s (invalid)", "config show settings")

	for _, v := range []string{"-1s", "soon"} {
		out := runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_SHUTDOWN_DRAIN_DELAY=" + v}, "serve", "--standalone")
		combined := out.Stderr + out.Stdout
		if out.Exit == 0 || !strings.Contains(combined, "config.invalid: PODIUM_SHUTDOWN_DRAIN_DELAY") {
			t.Errorf("serve with PODIUM_SHUTDOWN_DRAIN_DELAY=%s: exit=%d\n%s", v, out.Exit, combined)
		}
	}
}

// lineOf returns the first line of out that contains key.
func lineOf(out, key string) string {
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, key) {
			return l
		}
	}
	return ""
}

// Spec: §13.12 (Shutdown) — the second-signal escape also ends a registry
// that inherited SIGINT as ignored, as a background job of a non-interactive
// shell does: two SIGINTs end it at once with status 130.
func TestShutdownDrain_SecondSignalEndsAProcessThatInheritedSIGINTIgnored(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the drain is driven by a stop signal, which Windows does not deliver")
	}
	home := t.TempDir()
	logf, err := os.CreateTemp(t.TempDir(), "server-*.log")
	if err != nil {
		t.Fatalf("server log: %v", err)
	}
	// The shell ignores SIGINT and execs the registry, which inherits the
	// ignored disposition.
	cmd := exec.Command("/bin/sh", "-c", `trap "" INT; exec "$0" serve --standalone --bind 127.0.0.1:0`, cmdharness.Bin(t, "podium"))
	cmd.Env = mergeEnv(cmdharness.IsolatedEnv(t, "HOME="+home, "PODIUM_SHUTDOWN_DRAIN_DELAY=1m")...)
	cmd.Stdout, cmd.Stderr = logf, logf
	if err := cmd.Start(); err != nil {
		t.Fatalf("start server: %v", err)
	}
	exited := reapOnExit(cmd)
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-exited })
	readLog := func() string { b, _ := os.ReadFile(logf.Name()); return string(b) }
	waitLog := func(want string) {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); !strings.Contains(readLog(), want); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("the log never read %q\nlog:\n%s", want, readLog())
			}
		}
	}
	waitLog("podium-server listening on")
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("signal the server: %v", err)
	}
	waitLog("draining for 1m0s")
	start := time.Now()
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("signal the server again: %v", err)
	}
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		t.Fatalf("a second SIGINT did not end a process that inherited SIGINT as ignored\nlog:\n%s", readLog())
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("the process ended %v after the second signal; want at once", took)
	}
	if code := cmd.ProcessState.ExitCode(); code != 130 {
		t.Errorf("exit code %d; want 130\nlog:\n%s", code, readLog())
	}
	if strings.Contains(readLog(), "podium-server shutting down") {
		t.Errorf("a shutdown began after the second signal\nlog:\n%s", readLog())
	}
}
