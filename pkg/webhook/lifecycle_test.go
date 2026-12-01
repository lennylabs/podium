package webhook_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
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
}

func (c *countedGo) Go(name string, fn func()) {
	c.mu.Lock()
	c.names = append(c.names, name)
	c.mu.Unlock()
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		fn()
	}()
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
