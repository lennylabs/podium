package e2e

// End-to-end coverage of the §7.6 change-event log through the compiled
// binary: two registry processes that share one SQLite metadata store deliver
// each other's events, a stream resumes on the other process after the last
// id it received, `podium sync --watch` resumes across a reconnect that lands
// on the other process, and the §13.12 change-event settings are validated at
// startup and reported by `podium config show --server`.

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// ceReplicas starts two standalone registries over one SQLite file and one
// registry.yaml that declares the public local layer "team". Signing is off,
// because each process would otherwise generate its own key.
func ceReplicas(t *testing.T) (a, b *serverProc, layerRoot string) {
	t.Helper()
	shared := t.TempDir()
	return ceStart(t, []string{"PODIUM_SQLITE_PATH=" + filepath.Join(shared, "podium.db")}, "serve", "--standalone")
}

// ceStart starts two registries with storeEnv selecting their shared store and
// one registry.yaml that declares the public local layer "team".
func ceStart(t *testing.T, storeEnv []string, args ...string) (a, b *serverProc, layerRoot string) {
	t.Helper()
	shared := t.TempDir()
	layerRoot = writeRegistry(t, map[string]string{"first/ARTIFACT.md": agentArtifact("first artifact")})
	cfg := "registry:\n  layers:\n    - id: team\n      source:\n        local:\n          path: " + layerRoot +
		"\n      visibility:\n        public: true\n"
	cfgPath := filepath.Join(shared, "registry.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}
	env := func() []string {
		return append([]string{
			"HOME=" + t.TempDir(),
			"PODIUM_CONFIG_FILE=" + cfgPath,
			"PODIUM_SIGN=none",
			"PODIUM_NO_EMBEDDINGS=true",
			"PODIUM_INGEST_OFFLINE=true",
			"PODIUM_CHANGE_EVENT_POLL_INTERVAL=200ms",
		}, storeEnv...)
	}
	a = startServerArgs(t, env(), args...)
	b = startServerArgs(t, env(), args...)
	return a, b, layerRoot
}

// cePostgres creates a database of its own on the server PODIUM_POSTGRES_DSN
// names, so no other test's events share its log, and drops it at the end.
// It skips the test when no Postgres is configured or reachable.
func cePostgres(t *testing.T) string {
	t.Helper()
	dsn := ruSkipIfNoPostgres(t)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Skipf("PODIUM_POSTGRES_DSN is not a URL: %v", err)
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	name := fmt.Sprintf("podium_e2e_events_%d", time.Now().UnixNano())
	if _, err := db.Exec("CREATE DATABASE " + name); err != nil {
		t.Skipf("create a database for the test: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)") })
	u.Path = "/" + name
	return u.String()
}

// ceAddAndReingest writes a new artifact into the layer and reingests it
// through srv.
func ceAddAndReingest(t *testing.T, srv *serverProc, layerRoot, name string) {
	t.Helper()
	dir := filepath.Join(layerRoot, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", name, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ARTIFACT.md"), []byte(agentArtifact(name+" artifact")), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	evReingest(t, srv, nil, "team")
}

// ceWantPublished reads c until an artifact.published for id arrives and
// returns its line.
func ceWantPublished(t *testing.T, who string, c *eventStreamClient, id string) registryEventLine {
	t.Helper()
	deadline := time.After(evBound)
	for {
		select {
		case ev, ok := <-c.events:
			if !ok {
				t.Fatalf("%s: stream closed before artifact.published %s", who, id)
			}
			if ev.Event == "artifact.published" && ev.Data["id"] == id {
				return ev
			}
		case <-deadline:
			t.Fatalf("%s: no artifact.published for %s within %s", who, id, evBound)
		}
	}
}

// Spec: §7.6 (Change-event stream, Resume) — a subscriber on one registry
// process receives the events of an ingest that ran on another process that
// shares the metadata store, under the same id on both, and a stream opened on
// the other process after that id delivers the events recorded later. On the
// base the stream was in-process, so the other process's subscriber received
// nothing.
func TestChangeEvents_ReplicasShareTheLog(t *testing.T) {
	t.Parallel()
	a, b, root := ceReplicas(t)
	onA := openEventStreamAs(t, a, nil, "artifact.published")
	onB := openEventStreamAs(t, b, nil, "artifact.published")

	ceAddAndReingest(t, a, root, "second")
	fromA := ceWantPublished(t, "subscriber on A", onA, "second")
	fromB := ceWantPublished(t, "subscriber on B", onB, "second")
	if fromA.ID == "" || fromA.ID != fromB.ID {
		t.Fatalf("ids A=%q B=%q, want one id on both processes\nlog A:\n%s\nlog B:\n%s", fromA.ID, fromB.ID, a.log(), b.log())
	}
	onA.close()

	ceAddAndReingest(t, b, root, "third")
	resumed := openEventStreamAfter(t, a, fromA.ID, "artifact.published")
	if got := ceWantPublished(t, "resumed stream on A", resumed, "third"); got.Data["id"] != "third" {
		t.Fatalf("resumed stream delivered %v first", got.Data)
	}
}

// eventsProxy forwards /v1/events to the backends in turn, one connection per
// backend, and every other request to the first backend. A test cuts the open
// stream with cut and holds the next one with hold.
type eventsProxy struct {
	backends []*url.URL
	mu       sync.Mutex
	conns    []string // the backend and query of each stream
	cancel   context.CancelFunc
	gate     chan struct{}
}

func (p *eventsProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	target := p.backends[0]
	if r.URL.Path == "/v1/events" {
		p.mu.Lock()
		n := len(p.conns)
		target = p.backends[n%len(p.backends)]
		p.conns = append(p.conns, target.Host+"?"+r.URL.RawQuery)
		gate := p.gate
		ctx, cancel := context.WithCancel(r.Context())
		p.cancel = cancel
		p.mu.Unlock()
		if gate != nil {
			select {
			case <-gate:
			case <-ctx.Done():
				return
			}
		}
		r = r.WithContext(ctx)
	}
	rp := httputil.NewSingleHostReverseProxy(target)
	rp.FlushInterval = -1
	rp.ServeHTTP(w, r)
}

// cut ends the open stream and holds the next one until release.
func (p *eventsProxy) cut() (release func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	gate := make(chan struct{})
	p.gate = gate
	if p.cancel != nil {
		p.cancel()
	}
	return func() {
		p.mu.Lock()
		p.gate = nil
		p.mu.Unlock()
		close(gate)
	}
}

func (p *eventsProxy) connections() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.conns...)
}

// ceWaitFile waits for path to exist.
func ceWaitFile(t *testing.T, path string, w *watchProc) {
	t.Helper()
	deadline := time.Now().Add(evBound)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s did not appear within %s\nwatch log:\n%s", path, evBound, w.log())
}

// ceWaitConnections waits until the proxy has seen n streams.
func ceWaitConnections(t *testing.T, p *eventsProxy, n int) {
	t.Helper()
	deadline := time.Now().Add(evBound)
	for len(p.connections()) < n {
		if time.Now().After(deadline) {
			t.Fatalf("fewer than %d event streams within %s: %v", n, evBound, p.connections())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Spec: §7.5.4, §7.6 (Resume) — a `podium sync --watch` whose stream drops
// reconnects with after set to the last id it received; a load balancer
// routes the reconnect to the other process, and the change ingested there
// while the watcher was disconnected is materialized with no further event.
// On the base the reconnect carried no cursor and the change stayed missing.
func TestChangeEvents_WatchResumesOnTheOtherReplica(t *testing.T) {
	t.Parallel()
	a, b, root := ceReplicas(t)
	ua, _ := url.Parse(a.BaseURL)
	ub, _ := url.Parse(b.BaseURL)
	proxy := &eventsProxy{backends: []*url.URL{ua, ub}}
	front := httptest.NewServer(proxy)
	t.Cleanup(front.Close)

	target := t.TempDir()
	// Signing is off on both processes, so the watcher verifies nothing.
	w := startWatch(t, front.URL, target, "none", "PODIUM_VERIFY_SIGNATURES=never")
	ceWaitFile(t, filepath.Join(target, "first"), w)
	ceWaitConnections(t, proxy, 1)

	ceAddAndReingest(t, a, root, "second")
	ceWaitFile(t, filepath.Join(target, "second"), w)

	release := proxy.cut()
	ceWaitConnections(t, proxy, 2)
	ceAddAndReingest(t, b, root, "third")
	release()
	ceWaitFile(t, filepath.Join(target, "third"), w)
	conns := proxy.connections()
	if !strings.HasPrefix(conns[1], ub.Host+"?") || !strings.Contains(conns[1], "after=") {
		t.Fatalf("reconnect = %q, want the other process with an after cursor (streams %v)", conns[1], conns)
	}
}

// Spec: §13.12 (Change events) — through the binary, a change-event setting
// below its minimum refuses startup with config.invalid naming the variable,
// and `podium config show --server` reports both settings with their sources.
func TestChangeEvents_SettingsThroughTheBinary(t *testing.T) {
	t.Parallel()
	for _, kv := range []string{"PODIUM_CHANGE_EVENT_RETENTION=59s", "PODIUM_CHANGE_EVENT_POLL_INTERVAL=50ms"} {
		out := runPodium(t, "", []string{"HOME=" + t.TempDir(), kv}, "serve", "--standalone")
		name := strings.SplitN(kv, "=", 2)[0]
		if combined := out.Stderr + out.Stdout; out.Exit == 0 || !strings.Contains(combined, "config.invalid: "+name) {
			t.Errorf("serve with %s: exit=%d\n%s", kv, out.Exit, combined)
		}
	}
	out := runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_CHANGE_EVENT_RETENTION=2h"}, "config", "show", "--server")
	cliWantExit(t, out, 0, "config show --server")
	for _, want := range []string{"change_events.poll_interval", "change_events.retention", "2h0m0s", "PODIUM_CHANGE_EVENT_RETENTION"} {
		cliContains(t, out.Stdout, want, "config show settings")
	}
}

// Spec: §7.6 (Change-event stream, Resume), §11 — two registry processes on
// one Postgres store deliver each other's events under one id, and a stream
// resumes on the other process after that id.
func TestChangeEvents_ReplicasShareTheLogOnPostgres(t *testing.T) {
	dsn := cePostgres(t)
	a, b, root := ceStart(t, []string{"PODIUM_REGISTRY_STORE=postgres", "PODIUM_POSTGRES_DSN=" + dsn}, "serve", "--strict")
	onA := openEventStreamAs(t, a, nil, "artifact.published")
	onB := openEventStreamAs(t, b, nil, "artifact.published")

	ceAddAndReingest(t, a, root, "second")
	fromA := ceWantPublished(t, "subscriber on A", onA, "second")
	fromB := ceWantPublished(t, "subscriber on B", onB, "second")
	if fromA.ID == "" || fromA.ID != fromB.ID {
		t.Fatalf("ids A=%q B=%q, want one id on both processes\nlog A:\n%s\nlog B:\n%s", fromA.ID, fromB.ID, a.log(), b.log())
	}
	onA.close()

	ceAddAndReingest(t, b, root, "third")
	resumed := openEventStreamAfter(t, a, fromA.ID, "artifact.published")
	ceWantPublished(t, "resumed stream on A", resumed, "third")
}

// Spec: §7.6 (Stop, Resume), §13.12 (Shutdown) — through the binary, a
// change-event stream open on a registry that receives SIGTERM ends when the
// drain delay begins, a stream request during the delay is refused with 503,
// and the subscriber resumes on the other process with after and receives the
// event recorded while the first one drained.
func TestChangeEvents_DrainEndsStreamsAndTheClientResumesElsewhere(t *testing.T) {
	t.Parallel()
	shared := t.TempDir()
	a, b, root := ceStart(t, []string{
		"PODIUM_SQLITE_PATH=" + filepath.Join(shared, "podium.db"),
		"PODIUM_SHUTDOWN_DRAIN_DELAY=4s",
	}, "serve", "--standalone")
	onA := openEventStreamAs(t, a, nil, "artifact.published")
	ceAddAndReingest(t, b, root, "second")
	last := ceWantPublished(t, "subscriber on A", onA, "second")

	start := time.Now()
	if err := a.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("signal A: %v", err)
	}
	for open := true; open; {
		select {
		case _, open = <-onA.events:
		case <-time.After(3 * time.Second):
			t.Fatalf("the stream on A did not end when the drain delay began\nlog A:\n%s", a.log())
		}
	}
	if took := time.Since(start); took >= 4*time.Second {
		t.Fatalf("the stream ended %v after the signal, not when the 4s delay began", took)
	}
	status, body := getRaw(t, a.BaseURL+"/v1/events")
	if status != http.StatusServiceUnavailable || !strings.Contains(string(body), "registry.unavailable") {
		t.Fatalf("stream request on A during the delay = %d %s, want 503 registry.unavailable", status, body)
	}

	ceAddAndReingest(t, b, root, "third")
	resumed := openEventStreamAfter(t, b, last.ID, "artifact.published")
	ceWantPublished(t, "resumed stream on B", resumed, "third")
	select {
	case <-a.exited:
	case <-time.After(20 * time.Second):
		t.Fatalf("A did not stop after the delay\nlog:\n%s", a.log())
	}
}
