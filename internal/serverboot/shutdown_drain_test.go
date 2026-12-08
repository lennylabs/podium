package serverboot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// Spec: §13.12 (PODIUM_SHUTDOWN_DRAIN_DELAY), §13.10 — the drain delay is a
// duration of 0s or more, 5s when unset outside standalone mode and 0s on a
// standalone registry. A value that does not parse or is negative refuses the
// start with config.invalid naming the variable, and `podium config show
// --server` reports the value with its source, or the value as set marked
// invalid, with the refusal among the setting errors.
func TestResolveDrainDelay(t *testing.T) {
	shown := func(c drainDelayConfig) Setting {
		for _, s := range (&Config{drainDelay: c}).Settings() {
			if s.Name == "shutdown.drain_delay" {
				return s
			}
		}
		t.Fatal("Settings has no shutdown.drain_delay")
		return Setting{}
	}
	if c := resolveDrainDelay("", false); c.err != nil || c.delay != 5*time.Second ||
		shown(c) != (Setting{Name: "shutdown.drain_delay", Value: "5s", Source: "default"}) {
		t.Errorf("unset on a standard registry = %+v, shown %+v; want 5s from the default", c, shown(c))
	}
	if c := resolveDrainDelay(" ", true); c.err != nil || c.delay != 0 || shown(c).Value != "0s" {
		t.Errorf("unset on a standalone registry = %+v; want 0s", c)
	}
	for in, want := range map[string]time.Duration{"0": 0, "0s": 0, " 250ms ": 250 * time.Millisecond, "1m": time.Minute} {
		c := resolveDrainDelay(in, true)
		if c.err != nil || c.delay != want || c.source != shutdownDrainDelayEnv {
			t.Errorf("%q = %+v; want %v from the variable", in, c, want)
		}
	}
	for _, bad := range []string{"-1s", "soon", "5"} {
		c := resolveDrainDelay(bad, false)
		if c.err == nil || !strings.Contains(c.err.Error(), "config.invalid: PODIUM_SHUTDOWN_DRAIN_DELAY") {
			t.Errorf("%q: err = %v, want config.invalid naming the variable", bad, c.err)
		}
		cfg := &Config{drainDelay: c}
		if err := cfg.validate(); err == nil || !strings.Contains(err.Error(), shutdownDrainDelayEnv) {
			t.Errorf("%q: validate = %v, want the drain delay refusal", bad, err)
		}
		if got := shown(c).Value; got != bad+" (invalid)" {
			t.Errorf("%q: config show value = %q, want %q", bad, got, bad+" (invalid)")
		}
		found := false
		for _, err := range cfg.SettingErrors() {
			found = found || err == c.err
		}
		if !found {
			t.Errorf("%q: SettingErrors does not carry the refusal", bad)
		}
	}
}

// Spec: §13.12 (PODIUM_SHUTDOWN_DRAIN_DELAY), §13.10 — the configuration
// loader applies the standalone default by the store the registry runs on,
// including a store that registry.yaml selects.
func TestLoadConfig_DrainDelayDefaultFollowsTheStore(t *testing.T) {
	unsetServerEnv(t)
	t.Setenv("PODIUM_REGISTRY_STORE", "postgres")
	if got := LoadConfig().drainDelay.delay; got != 5*time.Second {
		t.Errorf("a Postgres registry's drain delay is %v; want 5s", got)
	}
	t.Setenv("PODIUM_REGISTRY_STORE", "sqlite")
	if got := LoadConfig().drainDelay.delay; got != 0 {
		t.Errorf("a SQLite registry's drain delay is %v; want 0s", got)
	}
	t.Setenv(shutdownDrainDelayEnv, "2s")
	if got := LoadConfig().drainDelay.delay; got != 2*time.Second {
		t.Errorf("an explicit value on a SQLite registry is %v; want 2s", got)
	}
	t.Setenv(shutdownDrainDelayEnv, "")
	t.Setenv("PODIUM_REGISTRY_STORE", "")
	got := loadWithFile(t, "registry:\n  store:\n    type: postgres\n    dsn: postgres://podium@db.acme.com/podium\n")["shutdown.drain_delay"]
	if got != (Setting{Name: "shutdown.drain_delay", Value: "5s", Source: "default"}) {
		t.Errorf("a registry.yaml that selects Postgres shows %+v; want the 5s default", got)
	}
}

// drainHarness runs a registry's whole boot through run under a cancellable
// context, the in-process equivalent of the stop signal, and returns its
// address once it serves.
type drainHarness struct {
	t       *testing.T
	addr    string
	cancel  context.CancelFunc
	errc    chan error
	logs    *syncBuffer
	stopped atomic.Int32
}

func startDrainHarness(t *testing.T, delay string) *drainHarness {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PODIUM_POSTGRES_DSN", "") // the standalone SQLite path
	t.Setenv("PODIUM_S3_ENDPOINT", "")  // the filesystem object store
	t.Setenv("PODIUM_CONFIG_FILE", "")
	t.Setenv("PODIUM_BIND", "127.0.0.1:0")
	t.Setenv(shutdownDrainDelayEnv, delay)
	h := &drainHarness{t: t, errc: make(chan error, 1), logs: captureLog(t)}
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() { h.errc <- run(ctx, func() { h.stopped.Add(1) }) }()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		select {
		case err := <-h.errc:
			cancel()
			t.Fatalf("run returned before serving: %v", err)
		default:
		}
		if a := listeningAddr(h.logs); a != "" && healthOK(a, 200*time.Millisecond) {
			h.addr = a
			return h
		}
	}
	cancel()
	t.Fatal("the registry did not start serving")
	return nil
}

// wait returns run's result, failing the test when run does not return within d.
func (h *drainHarness) wait(d time.Duration) error {
	h.t.Helper()
	select {
	case err := <-h.errc:
		return err
	case <-time.After(d):
		h.t.Fatal("run did not return")
		return nil
	}
}

// get sends one request on a new keep-alive connection and returns the
// status, "close" when the response closes the connection (the client reads
// the server's Connection: close into resp.Close), and the body's mode member.
func (h *drainHarness) get(path string) (status int, connection, mode string, err error) {
	tr := &http.Transport{}
	defer tr.CloseIdleConnections()
	client := &http.Client{Timeout: 3 * time.Second, Transport: tr}
	resp, err := client.Get("http://" + h.addr + path)
	if err != nil {
		return 0, "", "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.Close {
		connection = "close"
	}
	raw, _ := io.ReadAll(resp.Body)
	var body struct {
		Mode string `json:"mode"`
	}
	_ = json.Unmarshal(raw, &body)
	return resp.StatusCode, connection, body.Mode, nil
}

// Spec: §13.12 (PODIUM_SHUTDOWN_DRAIN_DELAY), §13.9 — after the stop signal a
// serving registry logs the delay, answers /readyz with 503 and mode
// not_ready while its dependency probes pass, answers /healthz as before,
// accepts new connections and serves requests on them, and sends Connection:
// close on each response, until the delay ends; it then stops accepting
// connections while a request in flight across the boundary completes. The
// signal restores the default handler when the delay begins.
func TestRun_DrainDelayKeepsServingOutOfRotation(t *testing.T) {
	h := startDrainHarness(t, "1500ms")
	if status, conn, mode, err := h.get("/readyz"); err != nil || status != http.StatusOK || mode != "ready" || conn == "close" {
		t.Fatalf("/readyz before the signal = %d %q %q %v; want 200 ready on a kept-alive connection", status, mode, conn, err)
	}

	// A new connection opened late in the delay is still accepted and served.
	late := make(chan error, 1)
	start := time.Now()
	h.cancel()
	go func() {
		time.Sleep(1200 * time.Millisecond)
		status, conn, _, err := h.get("/healthz")
		if err == nil && (status != http.StatusOK || conn != "close") {
			err = errors.New("late request answered " + http.StatusText(status) + " Connection=" + conn)
		}
		late <- err
	}()
	// The watcher handles the signal on its own goroutine; wait for its log
	// line, which it writes once /readyz already answers not_ready.
	for deadline := time.Now().Add(time.Second); !strings.Contains(h.logs.String(), "podium-server draining for"); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the drain did not start")
		}
	}

	for i := 0; i < 3; i++ {
		status, conn, mode, err := h.get("/readyz")
		if err != nil || status != http.StatusServiceUnavailable || mode != "not_ready" || conn != "close" {
			t.Errorf("/readyz during the delay = %d %q Connection=%q %v; want 503 not_ready with Connection: close", status, mode, conn, err)
		}
		status, conn, mode, err = h.get("/healthz")
		if err != nil || status != http.StatusOK || mode != "ready" || conn != "close" {
			t.Errorf("/healthz during the delay = %d %q Connection=%q %v; want 200 ready with Connection: close", status, mode, conn, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if time.Since(start) > 1400*time.Millisecond {
		t.Fatal("the checks overran the delay; the host is too slow for this test")
	}
	if !strings.Contains(h.logs.String(), "podium-server draining for 1.5s before it stops accepting connections (PODIUM_SHUTDOWN_DRAIN_DELAY)") {
		t.Errorf("the log does not name the delay:\n%s", h.logs.String())
	}
	if strings.Contains(h.logs.String(), "podium-server shutting down") {
		t.Error("the shutdown began during the drain delay")
	}
	if h.stopped.Load() == 0 {
		t.Error("the default signal handler was not restored when the delay began")
	}

	if err := h.wait(10 * time.Second); err != nil {
		t.Errorf("run = %v", err)
	}
	if took := time.Since(start); took < 1500*time.Millisecond {
		t.Errorf("run returned %v after the signal; want at least the 1.5s delay", took)
	}
	select {
	case err := <-late:
		if err != nil {
			t.Errorf("a request on a new connection late in the delay failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the request late in the delay did not end")
	}
	if c, err := net.DialTimeout("tcp", h.addr, 500*time.Millisecond); err == nil {
		_ = c.Close()
		t.Error("the registry accepts connections after the shutdown")
	}
}

// Spec: §13.12 (PODIUM_SHUTDOWN_DRAIN_DELAY) — 0s begins the shutdown at the
// signal: no drain line, and connections are refused right away.
func TestRun_ZeroDrainDelayStopsAtTheSignal(t *testing.T) {
	h := startDrainHarness(t, "0s")
	start := time.Now()
	h.cancel()
	if err := h.wait(10 * time.Second); err != nil {
		t.Errorf("run = %v, want nil", err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("a 0s delay stop took %v", took)
	}
	if strings.Contains(h.logs.String(), "draining for") {
		t.Error("a 0s delay logged a drain")
	}
}

// Spec: §13.12 (PODIUM_SHUTDOWN_DRAIN_DELAY) — a stop signal that arrives
// before the registry logs that it listens begins the shutdown at once, with
// no delay, and before the listening line a drainer never reports draining.
func TestDrainer_SignalBeforeServingSkipsTheDelay(t *testing.T) {
	d := &drainer{delay: time.Hour}
	sig, fire := context.WithCancel(context.Background())
	var stops atomic.Int32
	life, cancel := d.lifecycle(sig, func() { stops.Add(1) })
	defer cancel()
	fire()
	select {
	case <-life.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("a signal before serving did not cancel the lifecycle at once")
	}
	if d.draining() {
		t.Error("an unarmed drainer reports draining")
	}
	d.arm(func() {})
	if d.draining() {
		t.Error("arming after the signal started a drain")
	}
}

// Spec: §13.12 (PODIUM_SHUTDOWN_DRAIN_DELAY) — the drain ends when run ends
// for another reason, so the watcher outlives no run, and a nil drainer never
// drains.
func TestDrainer_EndsWithTheRun(t *testing.T) {
	d := &drainer{delay: time.Hour}
	sig, fire := context.WithCancel(context.Background())
	life, cancel := d.lifecycle(sig, func() {})
	d.arm(func() {})
	fire()
	deadline := time.Now().Add(2 * time.Second)
	for !d.draining() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !d.draining() {
		t.Fatal("an armed drainer did not start the delay on the signal")
	}
	cancel()
	<-life.Done()
	var none *drainer
	if none.draining() {
		t.Error("a nil drainer reports draining")
	}
}

// Spec: §13.12 (Shutdown), §13.8 — the trace exporter's flush at the stop is
// bounded, so an exporter that never answers cannot hold the process.
func TestFlushTracing_IsBounded(t *testing.T) {
	logs := captureLog(t)
	start := time.Now()
	flushTracing(func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}, 100*time.Millisecond)
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("the flush took %v; want it bounded at 100ms", took)
	}
	if !strings.Contains(logs.String(), "tracing: flush at shutdown: context deadline exceeded") {
		t.Errorf("the bounded flush logged %q", logs.String())
	}
	if tracingFlushTimeout != 5*time.Second {
		t.Errorf("tracingFlushTimeout = %v; §13.12 bounds the flush at 5s", tracingFlushTimeout)
	}
}

// Spec: §13.12 (Shutdown) — a second stop signal ends the process at once
// with exit status 128 plus the signal number, through a signal registration
// of its own that the first signal arms before it removes its handler, so the
// escape works for a process that inherited SIGINT as ignored. No signal
// before the first arms it, and the end of the run disarms it.
func TestDrainer_SecondSignalExitsWithTheSignalStatus(t *testing.T) {
	logs := captureLog(t)
	for _, tc := range []struct {
		sig  os.Signal
		name string
		code int
	}{{syscall.SIGINT, "SIGINT", 130}, {syscall.SIGTERM, "SIGTERM", 143}} {
		registered := make(chan chan<- os.Signal, 1)
		exited := make(chan int, 1)
		// escaped records the registration, so stop can check the order
		// without receiving from registered: a receive there would take the
		// channel the test reads below whenever the watcher sent it before
		// the test goroutine started waiting.
		var escaped atomic.Bool
		d := &drainer{delay: time.Hour,
			notify: func(c chan<- os.Signal) { escaped.Store(true); registered <- c },
			exit:   func(code int) { exited <- code }}
		sig, fire := context.WithCancel(context.Background())
		var stopped atomic.Bool
		_, release := d.lifecycle(sig, func() {
			if !escaped.Load() {
				t.Error("stop ran before the escape registered")
			}
			stopped.Store(true)
		})
		t.Cleanup(release)
		d.arm(func() {})
		select {
		case <-registered:
			t.Fatal("the escape registered before the first signal")
		case <-time.After(50 * time.Millisecond):
		}
		fire()
		var c chan<- os.Signal
		select {
		case c = <-registered:
		case <-time.After(2 * time.Second):
			t.Fatal("the first signal did not arm the escape")
		}
		c <- tc.sig
		select {
		case code := <-exited:
			if code != tc.code {
				t.Errorf("a second %v exits with %d; want %d", tc.sig, code, tc.code)
			}
			want := fmt.Sprintf("podium-server received a second %s; exiting with status %d", tc.name, tc.code)
			if !strings.Contains(logs.String(), want) {
				t.Errorf("the log does not read %q:\n%s", want, logs.String())
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("a second %v did not end the process", tc.sig)
		}
		release()
	}
}

// Spec: §13.12 (Shutdown) — once the run ends, the escape no longer acts on
// a signal.
func TestDrainer_EscapeEndsWithTheRun(t *testing.T) {
	registered := make(chan chan<- os.Signal, 1)
	exited := make(chan int, 1)
	d := &drainer{notify: func(c chan<- os.Signal) { registered <- c }, exit: func(code int) { exited <- code }}
	sig, fire := context.WithCancel(context.Background())
	_, release := d.lifecycle(sig, func() {})
	fire()
	c := <-registered
	release()
	time.Sleep(50 * time.Millisecond)
	c <- syscall.SIGTERM
	select {
	case code := <-exited:
		t.Errorf("the escape exited with %d after the run ended", code)
	case <-time.After(200 * time.Millisecond):
	}
}

// Spec: §13.12 (PODIUM_SHUTDOWN_DRAIN_DELAY, PODIUM_SHUTDOWN_TIMEOUT), §11 —
// a request that starts during the drain delay and is still running when the
// delay ends completes, while the registry refuses every new connection from
// the end of the delay on.
func TestServeUntilShutdown_RequestInFlightAcrossTheDelayCompletes(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	entered, release := make(chan struct{}), make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		_, _ = io.WriteString(w, "done")
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {})
	d := &drainer{delay: 300 * time.Millisecond, notify: func(chan<- os.Signal) {}, exit: func(int) {}}
	sig, fire := context.WithCancel(context.Background())
	life, releaseLife := d.lifecycle(sig, func() {})
	defer releaseLife()
	d.arm(func() {})
	errc := make(chan error, 1)
	go func() {
		errc <- serveUntilShutdown(life, func() {}, &http.Server{Handler: mux}, ln, 5*time.Second, d.draining)
	}()
	if !dialOK(addr, 2*time.Second) {
		t.Fatal("the server did not start listening")
	}
	fire()
	for deadline := time.Now().Add(2 * time.Second); !d.draining(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the drain did not start")
		}
	}
	type result struct {
		body  string
		close bool
		err   error
	}
	slow := make(chan result, 1)
	go func() {
		resp, err := (&http.Client{Timeout: 10 * time.Second}).Get("http://" + addr + "/slow")
		if err != nil {
			slow <- result{err: err}
			return
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		slow <- result{body: string(b), close: resp.Close, err: err}
	}()
	<-entered
	select {
	case <-life.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("the drain delay did not end")
	}
	refused := false
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err != nil {
			refused = true
			break
		}
		_ = c.Close()
	}
	if !refused {
		t.Fatal("the registry accepts new connections after the drain delay")
	}
	select {
	case r := <-slow:
		t.Fatalf("the request in flight ended before its handler returned: %+v", r)
	default:
	}
	close(release)
	select {
	case r := <-slow:
		if r.err != nil || r.body != "done" || !r.close {
			t.Errorf("the request in flight across the delay = %+v; want done with Connection: close", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the request in flight did not complete")
	}
	if err := <-errc; err != nil {
		t.Errorf("serveUntilShutdown = %v; want nil after the drain", err)
	}
}

// Spec: §13.12 (Shutdown) — the drainer arms the second-signal escape and
// starts the drain delay before it runs its stop action, so a stop action
// that hangs neither delays the readiness drop nor keeps a second signal from
// ending the process.
func TestDrainer_EscapeArmedBeforeTheStopAction(t *testing.T) {
	registered := make(chan chan<- os.Signal, 1)
	exited := make(chan int, 1)
	d := &drainer{delay: time.Hour,
		notify: func(c chan<- os.Signal) { registered <- c },
		exit:   func(code int) { exited <- code }}
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	d.setOnStop(func() { <-hang })
	sig, fire := context.WithCancel(context.Background())
	_, release := d.lifecycle(sig, func() {})
	defer release()
	d.arm(func() {})
	fire()
	var c chan<- os.Signal
	select {
	case c = <-registered:
	case <-time.After(2 * time.Second):
		t.Fatal("the escape was not armed while the stop action hung")
	}
	if !d.draining() {
		t.Fatal("the drain delay did not start while the stop action hung")
	}
	c <- syscall.SIGTERM
	select {
	case code := <-exited:
		if code != 143 {
			t.Fatalf("exit status %d, want 143", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a second signal did not end the process while the stop action hung")
	}
}
