package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/webhook"
)

// routingReceiver records every delivered body and its delivery headers.
type routingReceiver struct {
	srv     *httptest.Server
	mu      sync.Mutex
	bodies  [][]byte
	ids     []string
	sigs    []string
	hits    atomic.Int64
	refuse  atomic.Bool
	refused atomic.Int64
}

func newRoutingReceiver(t *testing.T) *routingReceiver {
	t.Helper()
	rr := &routingReceiver{}
	rr.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if rr.refuse.Load() {
			rr.refused.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		rr.mu.Lock()
		rr.bodies = append(rr.bodies, b)
		rr.ids = append(rr.ids, r.Header.Get("X-Podium-Delivery-Id"))
		rr.sigs = append(rr.sigs, r.Header.Get("X-Podium-Signature"))
		rr.mu.Unlock()
		rr.hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(rr.srv.Close)
	return rr
}

func (rr *routingReceiver) snapshot() ([][]byte, []string, []string) {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	return append([][]byte(nil), rr.bodies...), append([]string(nil), rr.ids...), append([]string(nil), rr.sigs...)
}

// testClock is a settable clock for the worker.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// newRoutingServer wires a server over one memory store that holds the
// tenant, the receivers, and the webhook records, as a registry process
// does. The worker runs no dispatcher loop; a test drives it with Pass and
// waits for the attempts it starts.
func newRoutingServer(t *testing.T, client *http.Client, receivers ...store.WebhookReceiver) (*Server, *webhook.Worker, *store.Memory, *testClock) {
	t.Helper()
	st := store.NewMemory()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "default"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	for _, r := range receivers {
		if r.TenantID == "" {
			r.TenantID = "default"
		}
		if err := st.CreateWebhookReceiver(ctx, r); err != nil {
			t.Fatalf("CreateWebhookReceiver: %v", err)
		}
	}
	clk := &testClock{t: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)}
	worker := &webhook.Worker{Store: st, HTTPClient: client, Backoff: []time.Duration{time.Second}, Now: clk.now}
	srv := New(core.New(st, "default", nil), WithWebhooks(worker))
	return srv, worker, st, clk
}

// waitFor polls cond until it holds or the deadline passes. The worker
// starts each attempt on its own goroutine.
func waitFor(t *testing.T, cond func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return cond()
}

var configScope = core.EventScope{TenantID: "default", Layers: []string{"team-shared"}}

// Spec: §7.3.2 (Event records, Expansion, Delivery guarantee) — a
// layer.config_changed is recorded when PublishEvent runs, after its change
// committed, and the dispatcher expands it and delivers the single-event
// body with a delivery ID and a signature over the body.
func TestPublishEvent_ConfigChangedRecordedAndDelivered(t *testing.T) {
	t.Parallel()
	rr := newRoutingReceiver(t)
	srv, worker, st, _ := newRoutingServer(t, rr.srv.Client(), store.WebhookReceiver{ID: "r1", URL: rr.srv.URL, Secret: "s"})

	ctx := withAuditMeta(context.Background(), AuditMeta{TraceID: "trace-1", Email: "alice@acme.com", Groups: []string{"eng"}})
	srv.PublishEvent(ctx, configScope, "layer.config_changed", map[string]any{"layer": "team-shared", "action": "update"})
	if refs, _ := st.ListWebhookEvents(context.Background(), 0); len(refs) != 1 {
		t.Fatalf("event records after PublishEvent = %d, want 1", len(refs))
	}
	worker.Pass(context.Background())
	if !waitFor(t, func() bool { return rr.hits.Load() == 1 }) {
		t.Fatalf("deliveries = %d, want 1", rr.hits.Load())
	}
	bodies, ids, sigs := rr.snapshot()
	var m map[string]any
	if err := json.Unmarshal(bodies[0], &m); err != nil {
		t.Fatalf("body parse: %v", err)
	}
	actor, _ := m["actor"].(map[string]any)
	if m["event"] != "layer.config_changed" || m["trace_id"] != "trace-1" || actor["email"] != "alice@acme.com" {
		t.Errorf("body = %v, want layer.config_changed with trace-1 and alice", m)
	}
	for _, k := range []string{"window", "count", "events"} {
		if _, ok := m[k]; ok {
			t.Errorf("single delivery carries batch key %q", k)
		}
	}
	if len(ids[0]) != 32 {
		t.Errorf("X-Podium-Delivery-Id = %q, want 32 hex characters", ids[0])
	}
	if err := webhook.VerifyBody(bodies[0], sigs[0], "s"); err != nil || !strings.HasPrefix(sigs[0], "sha256=") {
		t.Errorf("signature %q does not verify: %v", sigs[0], err)
	}
}

// Spec: §7.3.2 (Event records) — the ingest event types commit their record
// with their change, so PublishEvent, which the ingest paths call after the
// commit for the change-event stream, records nothing for them.
func TestPublishEvent_IngestEventsAreNotRecordedAgain(t *testing.T) {
	t.Parallel()
	srv, _, st, _ := newRoutingServer(t, http.DefaultClient, store.WebhookReceiver{ID: "r1", URL: "https://hooks.acme.com/a", Secret: "s"})
	for _, typ := range []string{"artifact.published", "artifact.deprecated", "domain.published", "layer.ingested", "layer.history_rewritten"} {
		srv.PublishEvent(context.Background(), configScope, typ, map[string]any{"layer": "team-shared"})
	}
	if refs, _ := st.ListWebhookEvents(context.Background(), 0); len(refs) != 0 {
		t.Fatalf("event records = %d, want 0", len(refs))
	}
}

// Spec: §7.3.2 (Event records) — WebhookEvent builds the record an ingest
// write commits: the single-event body with the request's trace ID and
// actor, and the event's debounce key. It declines an event with no tenant
// and a server with no worker.
func TestWebhookEvent_BuildsTheRecordOfAnIngestEvent(t *testing.T) {
	t.Parallel()
	srv, _, _, _ := newRoutingServer(t, http.DefaultClient)
	ctx := withAuditMeta(context.Background(), AuditMeta{TraceID: "trace-pub", PublicMode: true, SourceIP: "203.0.113.7"})
	ev, ok := srv.WebhookEvent(ctx, core.EventScope{TenantID: "default", Layers: []string{"l"}}, "artifact.published", map[string]any{"id": "finance/run", "layer": "l"})
	if !ok {
		t.Fatal("WebhookEvent declined a tenant event")
	}
	var m map[string]any
	if err := json.Unmarshal(ev.Body, &m); err != nil {
		t.Fatalf("body: %v", err)
	}
	actor, _ := m["actor"].(map[string]any)
	if ev.TenantID != "default" || ev.Type != "artifact.published" || m["trace_id"] != "trace-pub" || actor["type"] != "public" || actor["source_ip"] != "203.0.113.7" {
		t.Errorf("record = %+v body %v", ev, m)
	}
	if ev.DedupKey != "l\x00finance/run" {
		t.Errorf("dedup key = %q, want the layer and the artifact ID", ev.DedupKey)
	}
	if _, ok := srv.WebhookEvent(context.Background(), core.EventScope{Layers: []string{"l"}}, "artifact.published", nil); ok {
		t.Error("WebhookEvent built a record for an event with no tenant")
	}
	bare := New(core.New(store.NewMemory(), "default", nil))
	if _, ok := bare.WebhookEvent(context.Background(), configScope, "artifact.published", nil); ok {
		t.Error("WebhookEvent built a record with no webhook worker")
	}
	// An event published with no request metadata keeps the schema: an
	// empty trace ID and an empty actor object.
	ev, _ = srv.WebhookEvent(context.Background(), configScope, "layer.ingested", map[string]any{"layer": "l"})
	m = nil
	_ = json.Unmarshal(ev.Body, &m)
	if a, ok := m["actor"].(map[string]any); !ok || len(a) != 0 || m["trace_id"] != "" {
		t.Errorf("body without metadata = %v", m)
	}
}

// refusingRecordStore refuses event record writes.
type refusingRecordStore struct{ *store.Memory }

func (refusingRecordStore) RecordWebhookEvents(context.Context, ...store.EventRecord) error {
	return errors.New("database is locked")
}

// Spec: §7.3.2 (Event records) — a record write that the store refuses is
// logged with the event type, the trace ID, and the tenant, and the event
// reaches no receiver.
func TestPublishEvent_RefusedRecordIsLogged(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(io.Discard) })
	mem := store.NewMemory()
	worker := &webhook.Worker{Store: refusingRecordStore{mem}}
	srv := New(core.New(mem, "default", nil), WithWebhooks(worker))
	ctx := withAuditMeta(context.Background(), AuditMeta{TraceID: "trace-9"})
	srv.PublishEvent(ctx, configScope, "layer.config_changed", map[string]any{"layer": "team-shared"})
	got := buf.String()
	for _, want := range []string{"layer.config_changed", "trace-9", "tenant default", "not recorded"} {
		if !strings.Contains(got, want) {
			t.Errorf("log %q does not name %q", got, want)
		}
	}
}

// Spec: §7.3.2 (Per-receiver debounce window) — a burst for a debounced
// receiver is held in its stored window and delivered as one batch once the
// window's close time passes, deduplicated by event type and key, while a
// windowless receiver gets each event on its own.
func TestPublishEvent_DebouncedWindowAndWindowlessReceiver(t *testing.T) {
	t.Parallel()
	single := newRoutingReceiver(t)
	batched := newRoutingReceiver(t)
	srv, worker, _, clk := newRoutingServer(t, single.srv.Client(),
		store.WebhookReceiver{ID: "single", URL: single.srv.URL, Secret: "s"},
		store.WebhookReceiver{ID: "batched", URL: batched.srv.URL, Secret: "s", Debounce: time.Minute})
	for _, l := range []string{"team-shared", "platform", "team-shared"} {
		srv.PublishEvent(context.Background(), core.EventScope{TenantID: "default", Layers: []string{l}}, "layer.config_changed", map[string]any{"layer": l})
		clk.advance(time.Second)
	}
	worker.Pass(context.Background())
	if !waitFor(t, func() bool { return single.hits.Load() == 3 }) {
		t.Fatalf("windowless deliveries = %d, want 3", single.hits.Load())
	}
	if batched.hits.Load() != 0 {
		t.Fatalf("debounced deliveries before the close = %d, want 0", batched.hits.Load())
	}
	clk.advance(time.Minute)
	worker.Pass(context.Background())
	worker.Pass(context.Background())
	if !waitFor(t, func() bool { return batched.hits.Load() == 1 }) {
		t.Fatalf("debounced deliveries after the close = %d, want 1", batched.hits.Load())
	}
	bodies, _, _ := batched.snapshot()
	var env struct {
		Event  string           `json:"event"`
		Count  int              `json:"count"`
		Events []map[string]any `json:"events"`
	}
	if err := json.Unmarshal(bodies[0], &env); err != nil {
		t.Fatalf("batch body: %v", err)
	}
	// The key of layer.config_changed is the empty string, so the burst
	// coalesces to the last copy.
	if env.Event != "batch" || env.Count != 1 || len(env.Events) != 1 {
		t.Fatalf("batch = %+v, want one coalesced event", env)
	}
}
