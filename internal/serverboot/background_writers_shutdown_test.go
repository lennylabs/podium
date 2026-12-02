package serverboot

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
	"github.com/lennylabs/podium/pkg/webhook"
)

// heldUsageStore holds every usage flush until the flush's context ends, as
// a store whose write is slow when the shutdown begins.
type heldUsageStore struct {
	*store.Memory
	entered chan struct{}
	once    sync.Once
}

func (h *heldUsageStore) AddUsageCounts(ctx context.Context, tenantID string, rows []store.UsageCount) error {
	h.once.Do(func() { close(h.entered) })
	<-ctx.Done()
	return ctx.Err()
}

// Spec: §8.7, §13.12 (PODIUM_SHUTDOWN_TIMEOUT) — the usage flush and
// retention loops run as background writers. A flush held in flight is
// counted under "usage flush", and the shutdown's wait returns only once the
// cancelled flush has returned, so the store does not close under it.
func TestStartUsageCounts_ShutdownWaitsForAFlush(t *testing.T) {
	t.Parallel()
	st := &heldUsageStore{Memory: store.NewMemory(), entered: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutManifest(ctx, storetest.Seal(t, store.ManifestRecord{TenantID: "t", ArtifactID: "x", Version: "1.0.0", ContentHash: "sha256:x", Type: "agent", Body: []byte("b"), Layer: "team"}, nil, nil)); err != nil {
		t.Fatal(err)
	}
	now := clock.NewFrozen(time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC))
	counter := core.NewUsageCounter(now)
	reg := core.New(st, "t", nil).WithUsageCounts(counter)
	writers := &backgroundWriters{timeout: time.Minute}
	startUsageCounts(ctx, usageConfig{flushInterval: 10 * time.Millisecond, retentionDays: 10}, st, counter, now, writers)
	if _, err := reg.LoadArtifact(ctx, layer.Identity{IsPublic: true}, "x", core.LoadArtifactOptions{}); err != nil {
		t.Fatalf("LoadArtifact: %v", err)
	}
	select {
	case <-st.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("no usage flush reached the store")
	}
	if got := writers.still(); !slices.Equal(got, []string{"usage flush", "usage retention"}) {
		t.Errorf("background writers running = %v, want the usage flush and retention loops", got)
	}
	cancel()
	if !writers.wait() {
		t.Fatalf("the shutdown wait ended at its deadline with %v still running", writers.still())
	}
	if got := writers.still(); len(got) != 0 {
		t.Errorf("background writers still running after the wait: %v", got)
	}
}

// Spec: §8.7 — the periodic retention pass deletes the rows of every day
// before the retained window, as the pass at startup does. The interval is
// shortened so the periodic pass runs within the test.
func TestStartUsageCounts_PeriodicRetention(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	ctx, cancel := context.WithCancel(context.Background())
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	now := clock.NewFrozen(time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC))
	writers := &backgroundWriters{timeout: time.Minute}
	startUsageCounts(ctx, usageConfig{flushInterval: time.Hour, retentionEvery: 5 * time.Millisecond, retentionDays: 10}, st, core.NewUsageCounter(now), now, writers)
	// The startup pass ran before this row exists; only a periodic pass
	// deletes it.
	old := store.UsageCount{Day: "2026-11-01", Layer: "team", ArtifactID: "x", Client: "mcp", Harness: "none", Loads: 1}
	if err := st.AddUsageCounts(ctx, "t", []store.UsageCount{old}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		rows, _ := st.ListUsageCounts(context.Background(), "t", "2026-01-01", "2026-12-31")
		return len(rows) == 0
	})
	cancel()
	if !writers.wait() {
		t.Fatalf("the usage loops still ran at the shutdown deadline: %v", writers.still())
	}
}

// captureBootWriters sets bootWritersHook for the test and returns a
// function that reports the background writers of the boot that ran.
func captureBootWriters(t *testing.T) func() *backgroundWriters {
	t.Helper()
	var mu sync.Mutex
	var got *backgroundWriters
	bootWritersHook = func(w *backgroundWriters) {
		mu.Lock()
		defer mu.Unlock()
		got = w
	}
	t.Cleanup(func() { bootWritersHook = nil })
	return func() *backgroundWriters {
		mu.Lock()
		defer mu.Unlock()
		return got
	}
}

// Spec: §8.7, §13.12 (PODIUM_SHUTDOWN_TIMEOUT) — run starts the usage flush
// and retention loops among the background writers its shutdown waits for.
// A registry that started them outside those writers serves with neither
// counted.
func TestRun_UsageLoopsAreBackgroundWriters(t *testing.T) {
	writers := captureBootWriters(t)
	f := newBootFixture(t)
	var running []string
	logs, err := f.bootWith(t, func() { running = writers().still() })
	if err != nil {
		t.Fatalf("run: %v\n%s", err, logs)
	}
	if !slices.Contains(running, "usage flush") || !slices.Contains(running, "usage retention") {
		t.Errorf("background writers while serving = %v, want the usage flush and the usage retention", running)
	}
}

// Spec: §8.4, §13.12 (PODIUM_SHUTDOWN_TIMEOUT) — when the unserved-row pass
// at a start keeps failing past its budget, run retries it in the background
// among the writers its shutdown waits for. A registry that retried it
// outside those writers serves with the retry not counted.
func TestRun_UnservedRetryIsABackgroundWriter(t *testing.T) {
	writers := captureBootWriters(t)
	prev := defaultUnservedRetry
	t.Cleanup(func() { defaultUnservedRetry = prev })
	defaultUnservedRetry.budget = 0
	defaultUnservedRetry.pass = func(context.Context, store.Store, time.Time, func(string, ...any)) error {
		return errors.New("unserved manifests: connection reset")
	}
	f := newBootFixture(t)
	var running []string
	logs, err := f.bootWith(t, func() { running = writers().still() })
	if err != nil {
		t.Fatalf("run: %v\n%s", err, logs)
	}
	if !slices.Contains(running, "unserved-row retry") {
		t.Errorf("background writers while serving = %v, want the unserved-row retry\n%s", running, logs)
	}
}

// heldReceiver is a receiver host that accepts every connection and never
// answers, so a delivery to it is held in its TLS handshake until its
// context ends.
type heldReceiver struct {
	ln        net.Listener
	connected chan struct{}
	once      sync.Once
	mu        sync.Mutex
	conns     []net.Conn
}

func newHeldReceiver(t *testing.T) *heldReceiver {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h := &heldReceiver{ln: ln, connected: make(chan struct{})}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			h.mu.Lock()
			h.conns = append(h.conns, c)
			h.mu.Unlock()
			h.once.Do(func() { close(h.connected) })
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, c := range h.conns {
			_ = c.Close()
		}
	})
	return h
}

// reached reports whether a delivery has connected to the host.
func (h *heldReceiver) reached() bool {
	select {
	case <-h.connected:
		return true
	default:
		return false
	}
}

// webhookBootFixture boots with one receiver at h in the default tenant's
// webhook file store, with the given debounce window, and a local layer to
// register and reingest so the registry publishes events. It returns the
// fixture, the store path, and the receiver.
func webhookBootFixture(t *testing.T, h *heldReceiver, debounce time.Duration) (*bootFixture, string, webhook.Receiver) {
	t.Helper()
	f := newBootFixture(t)
	hooks := filepath.Join(f.home, "webhooks.json")
	fs, err := webhook.LoadFileStore(hooks)
	if err != nil {
		t.Fatal(err)
	}
	receiver := webhook.Receiver{
		ID: "held", TenantID: core.OrgIDForName("default"), URL: "https://" + h.ln.Addr().String() + "/hook",
		Secret: "whsec-held-receiver", CreatedAt: time.Now().UTC(), Debounce: debounce,
	}
	if err := fs.Put(context.Background(), receiver); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PODIUM_WEBHOOK_STORE_PATH", hooks)
	t.Setenv("PODIUM_WEBHOOK_ALLOWED_TARGETS", "127.0.0.1")
	t.Setenv("PODIUM_SHUTDOWN_TIMEOUT", "1s")
	testharness.WriteTree(t, filepath.Join(f.home, "client-layer"), testharness.WriteTreeOption{Path: "beta/ARTIFACT.md", Content: artifactBody})
	return f, hooks, receiver
}

// closeClientConns closes the test client's idle connections to the
// registry before the shutdown. The client can hold a connection it dialed
// and never used, which the server treats as new rather than idle for five
// seconds, so the one-second drain these tests configure would end with
// context.DeadlineExceeded while it waited for that connection.
func closeClientConns() {
	http.DefaultClient.CloseIdleConnections()
}

// lateLogs captures the standard logger while the webhook deliveries that
// outlived run end, and returns what they logged.
func lateLogs(t *testing.T) string {
	t.Helper()
	late := &syncBuffer{}
	prev := log.Writer()
	log.SetOutput(late)
	defer log.SetOutput(prev)
	waitNoGoroutine(t, "webhook.(*Worker).")
	return late.String()
}

// assertNothingRecorded fails unless the receiver at hooks records no
// delivery outcome.
func assertNothingRecorded(t *testing.T, hooks string, r webhook.Receiver) {
	t.Helper()
	after, err := webhook.LoadFileStore(hooks)
	if err != nil {
		t.Fatal(err)
	}
	got, err := after.Get(context.Background(), r.TenantID, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.FailureCount != 0 || !got.LastFailure.IsZero() || !got.LastDelivery.IsZero() {
		t.Errorf("receiver after the shutdown: failure_count %d, last_failure %v, last_delivery %v; want nothing recorded",
			got.FailureCount, got.LastFailure, got.LastDelivery)
	}
}

// Spec: §7.3.2, §13.12 (PODIUM_SHUTDOWN_TIMEOUT) — the shutdown signal does
// not cancel a webhook delivery: a delivery in flight runs until the
// shutdown deadline, the shutdown waits for it and names it at the deadline,
// and the delivery the deadline cancels is logged with its receiver and
// records nothing. A registry whose deliveries ended at the signal returned
// at once, with no delivery to wait for.
func TestRun_WebhookDeliveriesRunUntilTheDeadline(t *testing.T) {
	h := newHeldReceiver(t)
	f, hooks, receiver := webhookBootFixture(t, h, 0)
	logs, err := f.bootWith(t, func() {
		registerClientLayer(t, f.addr, filepath.Join(f.home, "client-layer"))
		reingestClientLayer(t, f.addr)
		select {
		case <-h.connected:
		case <-time.After(10 * time.Second):
			t.Error("no webhook delivery reached the receiver's host")
		}
		closeClientConns()
	})
	late := lateLogs(t)
	if err != nil {
		t.Fatalf("run: %v\n%s", err, logs)
	}
	stopped := "shutdown: stopped waiting at the PODIUM_SHUTDOWN_TIMEOUT deadline for background store writers still running: "
	i := strings.Index(logs, stopped)
	if i < 0 {
		t.Fatalf("the shutdown did not wait for the webhook deliveries\n%s", logs)
	}
	if line, _, _ := strings.Cut(logs[i+len(stopped):], "\n"); !strings.Contains(line, "webhook delivery") {
		t.Errorf("the stopped wait names %q, want the webhook deliveries", line)
	}
	if want := "to receiver held stopped at the shutdown deadline before it finished; it is not retried"; !strings.Contains(logs+late, want) {
		t.Errorf("no cancelled delivery was logged with its receiver\n%s%s", logs, late)
	}
	if strings.Contains(logs+late, receiver.Secret) || strings.Contains(logs+late, h.ln.Addr().String()) {
		t.Errorf("a webhook log line carries the receiver's secret or URL\n%s%s", logs, late)
	}
	assertNothingRecorded(t, hooks, receiver)
}

// Spec: §7.3.2, §13.12 (PODIUM_SHUTDOWN_TIMEOUT) — when the shutdown begins
// to wait for its background work, the registry delivers the batch of each
// open debounce window instead of dropping it. The window is an hour long,
// so nothing reaches the receiver while the registry serves; the batch
// reaches it during the shutdown.
func TestRun_ShutdownDeliversTheOpenDebounceWindows(t *testing.T) {
	h := newHeldReceiver(t)
	f, hooks, receiver := webhookBootFixture(t, h, time.Hour)
	var reachedWhileServing bool
	logs, err := f.bootWith(t, func() {
		registerClientLayer(t, f.addr, filepath.Join(f.home, "client-layer"))
		reingestClientLayer(t, f.addr)
		reachedWhileServing = h.reached()
		closeClientConns()
	})
	late := lateLogs(t)
	if err != nil {
		t.Fatalf("run: %v\n%s", err, logs)
	}
	if reachedWhileServing {
		t.Fatal("a delivery reached the receiver while its debounce window was open")
	}
	if !h.reached() {
		t.Fatalf("the shutdown did not deliver the open debounce window\n%s%s", logs, late)
	}
	if want := "batch of"; !strings.Contains(logs+late, want) || !strings.Contains(logs, "webhook batch delivery") {
		t.Errorf("the batch delivery was not waited for and logged at the deadline\n%s%s", logs, late)
	}
	assertNothingRecorded(t, hooks, receiver)
}

// Spec: §7.3.2, §13.12 (PODIUM_SHUTDOWN_TIMEOUT) — a delivery that an event
// published after the shutdown signal starts, as a request the registry
// still drains publishes one, is delivered: the worker's context is the
// writers' shutdown phase, which the signal does not end. A delivery that
// an event starts once the shutdown has finished waiting is not started and
// is logged with its receiver.
func TestWebhookWorker_DeliversAnEventPublishedDuringTheDrain(t *testing.T) {
	var posts atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		posts.Add(1)
	}))
	defer srv.Close()
	st := webhook.NewMemoryStore()
	receiver := webhook.Receiver{ID: "r1", TenantID: "t", URL: srv.URL, Secret: "s"}
	if err := st.Put(context.Background(), receiver); err != nil {
		t.Fatal(err)
	}
	writers := &backgroundWriters{timeout: time.Minute}
	worker := newWebhookWorker(st, writers)
	worker.Backoff = []time.Duration{}
	// The shutdown signal ends the writers' context, as it does in run;
	// the worker's context is not derived from it.
	writersCtx, signal := context.WithCancel(context.Background())
	signal()
	if writersCtx.Err() == nil || worker.Ctx.Err() != nil {
		t.Fatal("the worker's context ended with the shutdown signal")
	}
	worker.DeliverAsync("t", "artifact.published", "tr-drain", nil, map[string]any{"id": "x"})
	worker.FlushWindows()
	if !writers.wait() {
		t.Fatalf("the wait ended at its deadline with %v running", writers.still())
	}
	if posts.Load() != 1 {
		t.Errorf("deliveries after the drain = %d, want the event delivered", posts.Load())
	}
	got, err := st.Get(context.Background(), "t", "r1")
	if err != nil {
		t.Fatal(err)
	}
	if got.LastDelivery.IsZero() || got.FailureCount != 0 {
		t.Errorf("receiver after the delivery: last_delivery %v, failure_count %d; want a recorded success", got.LastDelivery, got.FailureCount)
	}

	logged := &syncBuffer{}
	prev := log.Writer()
	log.SetOutput(logged)
	defer log.SetOutput(prev)
	worker.DeliverAsync("t", "artifact.published", "tr-late", nil, map[string]any{"id": "y"})
	if posts.Load() != 1 {
		t.Errorf("a delivery started after the shutdown finished waiting")
	}
	if want := "webhook: delivery of artifact.published (trace tr-late) to receiver r1 not started: the registry stopped"; !strings.Contains(logged.String(), want) {
		t.Errorf("the delivery not started was logged as %q, want %q", logged.String(), want)
	}
}
