package webhook_test

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/webhook"
)

// countedGo is a Worker.Go that records each start's name and waits for the
// goroutines it starts, as the registry's background writers do.
type countedGo struct {
	mu    sync.Mutex
	names []string
	wg    sync.WaitGroup
	// refuse makes Go start nothing, as the registry's writers do once
	// their shutdown has finished waiting.
	refuse atomic.Bool
}

func (c *countedGo) Go(name string, fn func()) bool {
	if c.refuse.Load() {
		return false
	}
	c.mu.Lock()
	c.names = append(c.names, name)
	c.mu.Unlock()
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		fn()
	}()
	return true
}

func (c *countedGo) started() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.names)
}

// Spec: §7.3.2, §13.12 — DeliverAsync starts the delivery through the
// worker's Go under the worker's lifecycle context. When the lifecycle ends
// during a delivery in flight, the delivery returns and records nothing on
// the receiver: a shutdown says nothing about the receiver, so it counts as
// neither a failure nor a success.
func TestWorker_CancelledDeliveryRecordsNothing(t *testing.T) {
	t.Parallel()
	arrived := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Reading the body lets the server notice the client going away,
		// which ends the request's context.
		_, _ = io.Copy(io.Discard, r.Body)
		once.Do(func() { close(arrived) })
		<-r.Context().Done()
	}))
	defer srv.Close()
	st := webhook.NewMemoryStore()
	if err := st.Put(context.Background(), webhook.Receiver{ID: "r1", TenantID: "t", URL: srv.URL, Secret: "k"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	g := &countedGo{}
	w := &webhook.Worker{Store: st, HTTPClient: srv.Client(), Backoff: []time.Duration{time.Hour}, Ctx: ctx, Go: g.Go}
	w.DeliverAsync("t", "artifact.published", "tr", nil, map[string]any{"id": "x"})
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("the delivery did not reach the receiver")
	}
	cancel()
	g.wg.Wait()
	if got := g.started(); !slices.Equal(got, []string{"webhook delivery"}) {
		t.Errorf("started = %v, want one webhook delivery", got)
	}
	r, err := st.Get(context.Background(), "t", "r1")
	if err != nil {
		t.Fatal(err)
	}
	if r.FailureCount != 0 || !r.LastFailure.IsZero() || !r.LastDelivery.IsZero() {
		t.Errorf("receiver after a cancelled delivery: failure_count %d, last_failure %v, last_delivery %v; want nothing recorded",
			r.FailureCount, r.LastFailure, r.LastDelivery)
	}
}

// Spec: §7.3.2, §13.12 — a debounce window that closes while the worker's
// lifecycle is live delivers its batch through the worker's Go; one that
// closes after the lifecycle ended is dropped, as a restart mid-window drops
// it, and starts nothing.
func TestDebounce_WindowAfterTheLifecycleIsDropped(t *testing.T) {
	t.Parallel()
	rs := newReceiverServer(t, "k")
	ctx, cancel := context.WithCancel(context.Background())
	g := &countedGo{}
	w, _ := debounceWorker(t, rs, time.Date(2026, 6, 30, 12, 0, 0, 0, time.UTC))
	w.Ctx = ctx
	w.Go = g.Go
	recv := webhook.Receiver{ID: "r1", TenantID: "t", URL: rs.srv.URL, Secret: "k", Debounce: 5 * time.Second}
	if err := w.Store.Put(context.Background(), recv); err != nil {
		t.Fatal(err)
	}
	w.Enqueue(context.Background(), recv, "layer.ingested", "tr-1", nil, map[string]any{"layer": "a"})
	if !w.Flush("r1") {
		t.Fatal("no open window to flush")
	}
	g.wg.Wait()
	if rs.deliveries.Load() != 1 || !slices.Equal(g.started(), []string{"webhook batch delivery"}) {
		t.Fatalf("live lifecycle: deliveries %d, started %v; want one batch delivery through Go", rs.deliveries.Load(), g.started())
	}

	w.Enqueue(context.Background(), recv, "layer.ingested", "tr-2", nil, map[string]any{"layer": "b"})
	cancel()
	if !w.Flush("r1") {
		t.Fatal("no open window to flush")
	}
	g.wg.Wait()
	if rs.deliveries.Load() != 1 || len(g.started()) != 1 {
		t.Errorf("ended lifecycle: deliveries %d, started %v; want the window dropped", rs.deliveries.Load(), g.started())
	}
}

// captureLog sends the standard logger to a buffer for the rest of the test.
// The tests that use it do not run in parallel.
func captureLog(t *testing.T) *lockedBuffer {
	t.Helper()
	buf := &lockedBuffer{}
	prev := log.Writer()
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return buf
}

// lockedBuffer is a log destination that goroutines write concurrently.
type lockedBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// heldServer is a receiver that reads each request and then holds it until
// the client goes away; arrived closes at the first request.
func heldServer(t *testing.T) (*httptest.Server, chan struct{}) {
	t.Helper()
	arrived := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		once.Do(func() { close(arrived) })
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	return srv, arrived
}

// Spec: §7.3.2, §13.12 — a delivery the shutdown deadline cancels is logged
// with its event, trace, and receiver, and with no URL or secret.
func TestWorker_CancelledDeliveryIsLogged(t *testing.T) {
	logged := captureLog(t)
	srv, arrived := heldServer(t)
	st := webhook.NewMemoryStore()
	recv := webhook.Receiver{ID: "r1", TenantID: "t", URL: srv.URL, Secret: "whsec-never-logged"}
	if err := st.Put(context.Background(), recv); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	g := &countedGo{}
	w := &webhook.Worker{Store: st, HTTPClient: srv.Client(), Backoff: []time.Duration{time.Hour}, Ctx: ctx, Go: g.Go}
	w.DeliverAsync("t", "artifact.published", "tr-9", nil, map[string]any{"id": "x"})
	<-arrived
	cancel()
	g.wg.Wait()
	want := "webhook: delivery of artifact.published (trace tr-9) to receiver r1 stopped at the shutdown deadline before it finished; it is not retried"
	if !strings.Contains(logged.String(), want) {
		t.Errorf("log = %q, want %q", logged.String(), want)
	}
	if strings.Contains(logged.String(), recv.Secret) || strings.Contains(logged.String(), srv.URL) {
		t.Errorf("the log carries the receiver's secret or URL: %q", logged.String())
	}
}

// failingList is a receiver store whose listing fails.
type failingList struct{ *webhook.MemoryStore }

func (failingList) List(context.Context, string) ([]webhook.Receiver, error) {
	return nil, errors.New("store unreachable")
}

// Spec: §7.3.2, §13.12 — a delivery Go does not start, because the registry
// stopped, is logged for each receiver it would have reached: a matching,
// enabled receiver, and neither a disabled one nor one whose filter rejects
// the event. A store that cannot list the receivers is logged once for the
// event, and an event with no tenant logs nothing.
func TestWorker_DeliveryNotStartedIsLogged(t *testing.T) {
	logged := captureLog(t)
	st := webhook.NewMemoryStore()
	for _, r := range []webhook.Receiver{
		{ID: "match", TenantID: "t", URL: "https://a.example/hook", Secret: "s"},
		{ID: "off", TenantID: "t", URL: "https://b.example/hook", Secret: "s", Disabled: true},
		{ID: "other", TenantID: "t", URL: "https://c.example/hook", Secret: "s", EventFilter: []string{"layer.ingested"}},
	} {
		if err := st.Put(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	g := &countedGo{}
	g.refuse.Store(true)
	w := &webhook.Worker{Store: st, Go: g.Go}
	w.DeliverAsync("t", "artifact.published", "tr-1", nil, nil)
	w.DeliverAsync("", "artifact.published", "tr-2", nil, nil)
	(&webhook.Worker{Store: failingList{webhook.NewMemoryStore()}, Go: g.Go}).DeliverAsync("t", "artifact.published", "tr-3", nil, nil)
	got := logged.String()
	for _, want := range []string{
		"webhook: delivery of artifact.published (trace tr-1) to receiver match not started: the registry stopped",
		"webhook: delivery of artifact.published (trace tr-3) in tenant t not started: the registry stopped; the receivers could not be listed: store unreachable",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("log lacks %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"receiver off", "receiver other", "tr-2"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("log names %q:\n%s", unwanted, got)
		}
	}
}

// Spec: §7.3.2, §13.12 — FlushWindows delivers the batch of every open
// window at once, and an event that arrives after it is delivered at once as
// a batch of one rather than held in a new window. A batch Go does not
// start, and a window that closes after the lifecycle ended, are logged with
// the receiver and not delivered.
func TestDebounce_FlushWindowsDeliversAndLogs(t *testing.T) {
	logged := captureLog(t)
	// One receiver server per receiver: the two flushed batches are
	// delivered concurrently, and a receiver server records one at a time.
	rs, rs2 := newReceiverServer(t, "k"), newReceiverServer(t, "k")
	now := time.Date(2026, 6, 30, 12, 0, 0, 0, time.UTC)
	g := &countedGo{}
	w, rec := debounceWorker(t, rs, now)
	w.Go = g.Go
	recv := webhook.Receiver{ID: "r1", TenantID: "t", URL: rs.srv.URL, Secret: "k", Debounce: time.Hour}
	other := webhook.Receiver{ID: "r2", TenantID: "t", URL: rs2.srv.URL, Secret: "k", Debounce: time.Hour}
	for _, r := range []webhook.Receiver{recv, other} {
		if err := w.Store.Put(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	w.Enqueue(context.Background(), recv, "layer.ingested", "tr-1", nil, map[string]any{"layer": "a"})
	w.Enqueue(context.Background(), other, "layer.ingested", "tr-2", nil, map[string]any{"layer": "b"})
	w.FlushWindows()
	g.wg.Wait()
	if rs.deliveries.Load() != 1 || rs2.deliveries.Load() != 1 {
		t.Fatalf("deliveries after FlushWindows = %d and %d, want each open window delivered", rs.deliveries.Load(), rs2.deliveries.Load())
	}
	w.Enqueue(context.Background(), recv, "layer.ingested", "tr-3", nil, map[string]any{"layer": "c"})
	if rs.deliveries.Load() != 2 || len(rec.armed()) != 2 {
		t.Fatalf("after FlushWindows: deliveries %d, windows armed %d; want the event delivered at once with no new window",
			rs.deliveries.Load(), len(rec.armed()))
	}

	refused, _ := debounceWorker(t, rs, now)
	stopped := &countedGo{}
	stopped.refuse.Store(true)
	refused.Go = stopped.Go
	refused.Enqueue(context.Background(), recv, "layer.ingested", "tr-4", nil, map[string]any{"layer": "d"})
	refused.Flush("r1")
	ended, _ := debounceWorker(t, rs, now)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ended.Ctx = ctx
	ended.Enqueue(context.Background(), recv, "layer.ingested", "tr-5", nil, map[string]any{"layer": "e"})
	ended.Flush("r1")
	if rs.deliveries.Load() != 2 {
		t.Errorf("deliveries = %d, want no delivery of the refused or ended windows", rs.deliveries.Load())
	}
	for _, want := range []string{
		"webhook: delivery of a batch of 1 events (trace tr-4) to receiver r1 not started: the registry stopped",
		"webhook: delivery of a batch of 1 events (trace tr-5) to receiver r1 not started: the registry stopped",
	} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("log lacks %q:\n%s", want, logged.String())
		}
	}
}

// Spec: §7.3.2, §13.12 — a batch delivery the shutdown deadline cancels is
// logged with its size, trace, and receiver.
func TestDebounce_CancelledBatchIsLogged(t *testing.T) {
	logged := captureLog(t)
	srv, arrived := heldServer(t)
	recv := webhook.Receiver{ID: "r1", TenantID: "t", URL: srv.URL, Secret: "k"}
	ctx, cancel := context.WithCancel(context.Background())
	w := &webhook.Worker{Store: webhook.NewMemoryStore(), HTTPClient: srv.Client(), Backoff: []time.Duration{time.Hour}}
	done := make(chan struct{})
	go func() {
		_ = w.DeliverBatch(ctx, recv, "tr-b", time.Now(), []webhook.BatchEvent{{EventType: "layer.ingested", TraceID: "tr-b", Timestamp: time.Now()}})
		close(done)
	}()
	<-arrived
	cancel()
	<-done
	want := "webhook: delivery of a batch of 1 events (trace tr-b) to receiver r1 stopped at the shutdown deadline before it finished"
	if !strings.Contains(logged.String(), want) {
		t.Errorf("log = %q, want %q", logged.String(), want)
	}
}
