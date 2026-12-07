package serverboot

import (
	"context"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §13.9 — serveUntilShutdown drains in-flight requests when its context is
// cancelled (a SIGTERM in production) and returns nil, rather than the process
// being killed mid-request.
func TestServeUntilShutdown_GracefulOnCancel(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	srv := &http.Server{Handler: http.NewServeMux()}
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- serveUntilShutdown(ctx, func() {}, srv, ln, defaultShutdownTimeout, nil) }()
	if !dialOK(addr, 2*time.Second) {
		t.Fatal("server did not start listening")
	}
	cancel()
	select {
	case err := <-errc:
		if err != nil {
			t.Errorf("serveUntilShutdown = %v, want nil after a graceful drain", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serveUntilShutdown did not return after the context was cancelled")
	}
}

// Spec: §13.9 — an accept loop that stops on its own surfaces srv.Serve's error
// rather than hanging on the cancelled-context arm. The caller now opens the
// listener, so a bind that fails is reported before this function runs and is
// covered by TestRun_ReportsBindFailure.
func TestServeUntilShutdown_ReturnsServeError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	_ = ln.Close() // Serve returns immediately on a closed listener.
	srv := &http.Server{Handler: http.NewServeMux()}
	if err := serveUntilShutdown(context.Background(), func() {}, srv, ln, defaultShutdownTimeout, nil); err == nil {
		t.Error("want an error from a listener that cannot accept, got nil")
	}
}

// Spec: §13.9 — a bind that fails is returned as an error. The startup line
// previously printed the configured address before anything was bound, so a
// refused bind was announced as a success and then surfaced as a serve error
// with no address in it.
func TestRun_ReportsBindFailure(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PODIUM_BIND", "127.0.0.1:99999") // out-of-range port
	t.Setenv("PODIUM_POSTGRES_DSN", "")
	t.Setenv("PODIUM_S3_ENDPOINT", "")
	t.Setenv("PODIUM_CONFIG_FILE", "")

	// The bind failure is reported after the startup refusals have run, so the
	// boot has already started its background daemons by the time run returns.
	// Cancelling releases them; without it they outlive this test and the next
	// goroutine-leak check attributes them to whatever runs after it.
	ctx, cancel := context.WithCancel(context.Background())
	err := run(ctx, func() {})
	cancel()
	if err == nil {
		t.Fatal("run = nil, want an error from a bind that cannot succeed")
	}
	if !strings.Contains(err.Error(), "bind 127.0.0.1:99999") {
		t.Errorf("run error = %q, want it to name the address that could not be bound", err)
	}
}

// Spec: §8.4 — the audit retention scheduler stops when its context is cancelled
// instead of leaking the goroutine.
func TestStartRetentionScheduler_StopsOnContextCancel(t *testing.T) {
	defer goleak.VerifyNone(t)
	sink, err := audit.OpenFile(filepath.Join(t.TempDir(), "audit.log"), audit.OpenOptions{})
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	defer sink.Shutdown()
	ctx, cancel := context.WithCancel(context.Background())
	startRetentionScheduler(ctx, &Config{auditRetentionMaxAgeDays: 1, auditRetentionInterval: 3600}, sink, nil)
	cancel()
}

// Spec: §8.4 — the store retention scheduler stops when its context is cancelled.
func TestStartStoreRetentionScheduler_StopsOnContextCancel(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx, cancel := context.WithCancel(context.Background())
	writers := &backgroundWriters{}
	startStoreRetentionScheduler(ctx, &Config{storeRetentionInterval: 3600, deprecatedRetentionDays: 90, layerRecoveryDays: 30}, storeRetention{st: store.NewMemory()}, "test-replica", writers)
	cancel()
	writers.wait()
}

// tenantsBlock holds ListTenants until release is closed, whatever its
// context, as a store write in progress that the cancellation does not stop.
type tenantsBlock struct {
	store.Store
	entered chan struct{}
	release chan struct{}
}

func (s *tenantsBlock) ListTenants(ctx context.Context) ([]store.Tenant, error) {
	select {
	case s.entered <- struct{}{}:
	default:
	}
	<-s.release
	return s.Store.ListTenants(ctx)
}

// Spec: §8.4 — the registry's shutdown waits for the store retention sweep in
// progress, so no write of the sweep outlives run and meets the next process
// that opens the store: the scheduler's goroutine is counted in the wait
// group run waits on before it closes the store.
func TestStartStoreRetentionScheduler_ShutdownWaitsForTheSweepInProgress(t *testing.T) {
	st := &tenantsBlock{Store: store.NewMemory(), entered: make(chan struct{}, 1), release: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	writers := &backgroundWriters{timeout: time.Minute}
	startStoreRetentionScheduler(ctx, &Config{storeRetentionInterval: 3600, layerRecoveryDays: 30}, storeRetention{st: st}, "test-replica", writers)
	<-st.entered
	cancel()
	done := make(chan struct{})
	go func() {
		writers.wait()
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("the wait returned while the sweep was still reading the store")
	case <-time.After(100 * time.Millisecond):
	}
	close(st.release)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the wait did not return after the sweep did")
	}
}

// dialOK reports whether addr accepts a TCP connection within the deadline.
func dialOK(addr string, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if c, err := net.DialTimeout("tcp", addr, 50*time.Millisecond); err == nil {
			_ = c.Close()
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// healthOK reports whether the server at addr answers /healthz within the
// deadline. run opens its listener early, so a raw dial lands in the backlog
// long before the boot finishes; /healthz answers only once the serve loop is
// running, which is after the §13.4 rehash pass and the bootstrap ingest.
func healthOK(addr string, within time.Duration) bool {
	client := &http.Client{Timeout: 200 * time.Millisecond}
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if resp, err := client.Get("http://" + addr + "/healthz"); err == nil {
			_ = resp.Body.Close()
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// listeningAddr returns the address in run's "podium-server listening on"
// line, or "" before run has written it. run writes the line after its own
// bind succeeded and immediately before it serves, so a /healthz answer on
// that address comes from that run. Under PODIUM_BIND on port 0 the address
// names the port the kernel picked.
func listeningAddr(logs *syncBuffer) string {
	m := listeningLine.FindStringSubmatch(logs.String())
	if m == nil {
		return ""
	}
	return m[1]
}

// listeningLine matches run's listening line.
var listeningLine = regexp.MustCompile(`podium-server listening on (\S+) \(`)

// Spec: §13.9 / §13.10 — run boots the standalone server (SQLite, filesystem
// object store, no auth) and shuts down gracefully when its context is
// cancelled, the in-process equivalent of a SIGTERM. It exercises the full boot
// path (config, store, background daemons, serve loop), so the graceful-shutdown
// wiring is covered in-process and not only by the subprocess e2e smoke.
func TestRun_StandaloneGracefulShutdown(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PODIUM_BIND", "127.0.0.1:0")
	t.Setenv("PODIUM_POSTGRES_DSN", "") // force the standalone SQLite path
	t.Setenv("PODIUM_S3_ENDPOINT", "")  // force the filesystem object store
	t.Setenv("PODIUM_CONFIG_FILE", "")
	// Enable the otherwise-default-off daemons so their start paths run.
	t.Setenv("PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS", "86400")
	t.Setenv("PODIUM_READONLY_PROBE_FAILURES", "3")

	logs := &syncBuffer{}
	prev := log.Writer()
	log.SetOutput(logs)
	defer log.SetOutput(prev)

	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- run(ctx, func() {}) }()

	ready := false
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline) && !ready; {
		select {
		case err := <-errc:
			cancel()
			t.Fatalf("run returned before serving: %v", err)
		default:
		}
		addr := listeningAddr(logs)
		ready = addr != "" && healthOK(addr, 200*time.Millisecond)
		if !ready {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if !ready {
		cancel()
		t.Fatal("standalone server did not become ready")
	}
	cancel()
	select {
	case err := <-errc:
		if err != nil {
			t.Errorf("run = %v, want nil after a graceful shutdown", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("run did not return after the context was cancelled")
	}
}
