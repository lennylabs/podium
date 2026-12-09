package webhook_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/outbound"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/webhook"
)

// sink is a receiver that records every request and answers with the
// status its status function returns.
type sink struct {
	srv     *httptest.Server
	mu      sync.Mutex
	bodies  [][]byte
	ids     []string
	sigs    []string
	sigs384 []string
	status  func(n int) int
}

func newSink(t *testing.T, tls bool, status func(n int) int) *sink {
	t.Helper()
	s := &sink{status: status}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.bodies = append(s.bodies, b)
		s.ids = append(s.ids, r.Header.Get("X-Podium-Delivery-Id"))
		s.sigs = append(s.sigs, r.Header.Get("X-Podium-Signature"))
		s.sigs384 = append(s.sigs384, r.Header.Get("X-Podium-Signature-384"))
		n := len(s.bodies)
		s.mu.Unlock()
		code := http.StatusOK
		if s.status != nil {
			code = s.status(n)
		}
		w.WriteHeader(code)
	})
	if tls {
		s.srv = httptest.NewTLSServer(h)
	} else {
		s.srv = httptest.NewServer(h)
	}
	t.Cleanup(s.srv.Close)
	return s
}

func (s *sink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.bodies)
}

func (s *sink) at(i int) ([]byte, string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bodies[i], s.ids[i], s.sigs[i]
}

// sig384 returns the X-Podium-Signature-384 value of the i-th request.
func (s *sink) sig384(i int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sigs384[i]
}

// clock is a settable test clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// harness is a worker over a memory store whose attempts run inline, so a
// Pass returns after every attempt it started.
type harness struct {
	st  *store.Memory
	w   *webhook.Worker
	clk *clock
}

func newHarness(t *testing.T, client *http.Client, receivers ...store.WebhookReceiver) *harness {
	t.Helper()
	st := store.NewMemory()
	for _, r := range receivers {
		if r.TenantID == "" {
			r.TenantID = "t"
		}
		if err := st.CreateWebhookReceiver(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	clk := &clock{t: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)}
	w := &webhook.Worker{
		Store: st, HTTPClient: client, Now: clk.now, Backoff: []time.Duration{time.Second},
		Go: func(_ string, fn func()) bool { fn(); return true },
	}
	return &harness{st: st, w: w, clk: clk}
}

// record stores one event record of tenant t at the harness clock.
func (h *harness) record(t *testing.T, eventType string, data map[string]any) store.EventRecord {
	t.Helper()
	ev, err := webhook.NewEvent("t", eventType, "trace-"+eventType, nil, data, h.clk.now())
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.RecordWebhookEvents(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	return ev
}

func (h *harness) receiver(t *testing.T, id string) store.WebhookReceiver {
	t.Helper()
	r, err := h.st.GetWebhookReceiver(context.Background(), "t", id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// pending reports the delivery records a claim far in the future finds,
// which are every single and batch record of the store.
func (h *harness) pending(t *testing.T) []store.WebhookDelivery {
	t.Helper()
	far := h.clk.now().Add(24 * time.Hour)
	ds, err := h.st.ClaimWebhookDeliveries(context.Background(), far, far, 100)
	if err != nil {
		t.Fatal(err)
	}
	return ds
}

// Spec: §7.3.2 (Expansion, Delivery guarantee) — a pass expands an event
// record into a delivery record and delivers the complete single-event body
// with a 32-hex delivery ID, an HMAC-SHA256 signature, and an HMAC-SHA-384
// signature over the body.
func TestPass_DeliversTheSingleEventBody(t *testing.T) {
	t.Parallel()
	s := newSink(t, false, nil)
	h := newHarness(t, s.srv.Client(), store.WebhookReceiver{ID: "r1", URL: s.srv.URL, Secret: "k"})
	h.record(t, "artifact.published", map[string]any{"id": "x", "layer": "l"})
	h.w.Pass(context.Background())
	if s.count() != 1 {
		t.Fatalf("deliveries = %d, want 1", s.count())
	}
	body, id, sig := s.at(0)
	if err := webhook.VerifyBody(body, sig, "k"); err != nil || !strings.HasPrefix(sig, "sha256=") {
		t.Errorf("signature %q: %v", sig, err)
	}
	if sig384 := s.sig384(0); !strings.HasPrefix(sig384, "sha384=") || webhook.VerifyBody384(body, sig384, "k") != nil {
		t.Errorf("X-Podium-Signature-384 = %q, want sha384= HMAC-SHA-384 of the body under the secret", sig384)
	}
	if len(id) != 32 {
		t.Errorf("delivery ID = %q", id)
	}
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	if m["event"] != "artifact.published" || m["trace_id"] != "trace-artifact.published" || m["timestamp"] != "2026-12-06T12:00:00Z" {
		t.Errorf("body = %v", m)
	}
	if a, ok := m["actor"].(map[string]any); !ok || len(a) != 0 {
		t.Errorf("actor = %v, want an empty object", m["actor"])
	}
	if r := h.receiver(t, "r1"); r.FailureCount != 0 || !r.LastDelivery.Equal(h.clk.now()) {
		t.Errorf("receiver after the delivery = %+v", r)
	}
	if left := h.pending(t); len(left) != 0 {
		t.Errorf("records after the delivery = %d, want 0", len(left))
	}
}

// Spec: §7.3.2 (Delivery, Delivery guarantee) — a transient failure keeps the
// record and makes it due after the backoff entry; the retry repeats the
// delivery ID and the body bytes.
func TestPass_RetryRepeatsTheDeliveryIDAndBody(t *testing.T) {
	t.Parallel()
	s := newSink(t, false, func(n int) int {
		if n == 1 {
			return http.StatusServiceUnavailable
		}
		return http.StatusOK
	})
	h := newHarness(t, s.srv.Client(), store.WebhookReceiver{ID: "r1", URL: s.srv.URL, Secret: "k"})
	h.record(t, "layer.ingested", map[string]any{"layer": "l"})
	h.w.Pass(context.Background())
	h.w.Pass(context.Background())
	if s.count() != 1 {
		t.Fatalf("attempts before the backoff passed = %d, want 1", s.count())
	}
	h.clk.advance(time.Second)
	h.w.Pass(context.Background())
	if s.count() != 2 {
		t.Fatalf("attempts after the backoff = %d, want 2", s.count())
	}
	b1, id1, _ := s.at(0)
	b2, id2, _ := s.at(1)
	if id1 != id2 || !bytes.Equal(b1, b2) {
		t.Errorf("the retry sent id %q body %s, want id %q body %s", id2, b2, id1, b1)
	}
	if r := h.receiver(t, "r1"); r.FailureCount != 0 || r.LastDelivery.IsZero() {
		t.Errorf("receiver = %+v, want one recorded success", r)
	}
}

// Spec: §7.3.2 (Delivery) — a transient failure with no backoff entry left,
// and any 4xx, fail the delivery; the write that brings failure_count to
// the threshold also disables the receiver.
func TestPass_FailuresCountAndDisable(t *testing.T) {
	t.Parallel()
	s := newSink(t, false, func(n int) int {
		if n == 1 {
			return http.StatusServiceUnavailable
		}
		return http.StatusBadRequest
	})
	h := newHarness(t, s.srv.Client(), store.WebhookReceiver{ID: "r1", URL: s.srv.URL, Secret: "k"})
	h.w.Backoff = []time.Duration{}
	h.w.MaxFailures = 2
	h.record(t, "layer.ingested", map[string]any{"layer": "a"})
	h.w.Pass(context.Background())
	if r := h.receiver(t, "r1"); r.FailureCount != 1 || r.Disabled || r.LastFailure.IsZero() {
		t.Fatalf("after the 503 = %+v, want one failure", r)
	}
	h.record(t, "layer.ingested", map[string]any{"layer": "b"})
	h.w.Pass(context.Background())
	if r := h.receiver(t, "r1"); r.FailureCount != 2 || !r.Disabled {
		t.Fatalf("after the 400 = %+v, want two failures and disabled", r)
	}
	h.record(t, "layer.ingested", map[string]any{"layer": "c"})
	h.w.Pass(context.Background())
	if s.count() != 2 {
		t.Errorf("deliveries to a disabled receiver: %d attempts, want 2", s.count())
	}
}

// Spec: §7.3.2 (Expansion, Delivery) — the expansion matches the receivers
// stored when it runs: a filtered-out event leaves no record, and a record
// whose receiver is disabled or deleted before its attempt is removed
// without a delivery.
func TestPass_ReceiverStateAtExpansionAndAttempt(t *testing.T) {
	t.Parallel()
	s := newSink(t, false, nil)
	ctx := context.Background()
	h := newHarness(t, s.srv.Client(),
		store.WebhookReceiver{ID: "filtered", URL: s.srv.URL, Secret: "k", EventFilter: []string{"domain.published"}},
		store.WebhookReceiver{ID: "disabled", URL: s.srv.URL, Secret: "k"},
		store.WebhookReceiver{ID: "deleted", URL: s.srv.URL, Secret: "k"})
	ev := h.record(t, "artifact.published", map[string]any{"id": "x"})
	n, err := h.st.ExpandWebhookEvents(ctx, "t", []string{ev.ID})
	if err != nil || n != 2 {
		t.Fatalf("expanded %d records (%v), want 2: the filter skips one receiver", n, err)
	}
	if n, _ := h.st.ExpandWebhookEvents(ctx, "t", []string{ev.ID}); n != 0 {
		t.Fatalf("a second expansion stored %d records, want 0", n)
	}
	off := true
	if _, err := h.st.UpdateWebhookReceiver(ctx, "t", "disabled", store.WebhookReceiverPatch{Disabled: &off}); err != nil {
		t.Fatal(err)
	}
	if err := h.st.DeleteWebhookReceiver(ctx, "t", "deleted"); err != nil {
		t.Fatal(err)
	}
	h.w.Pass(ctx)
	if s.count() != 0 || len(h.pending(t)) != 0 {
		t.Errorf("deliveries %d, records left %d; want none", s.count(), len(h.pending(t)))
	}
	// A receiver created after the event's commit and before its expansion
	// receives it.
	ev = h.record(t, "domain.published", map[string]any{"domain": "finance"})
	if err := h.st.CreateWebhookReceiver(ctx, store.WebhookReceiver{TenantID: "t", ID: "late", URL: s.srv.URL, Secret: "k"}); err != nil {
		t.Fatal(err)
	}
	h.w.Pass(ctx)
	if s.count() != 2 {
		t.Errorf("deliveries of the later event = %d, want 2 (filtered and late)", s.count())
	}
}

// Spec: §7.3.2 (SSRF policy) — the attempt re-checks the URL: a host that
// now resolves to a private address fails the delivery without a request,
// and an allowlisted host is delivered to. The default client follows no
// redirect to a target the policy does not allow.
func TestPass_URLPolicyAtDelivery(t *testing.T) {
	t.Parallel()
	s := newSink(t, true, nil)
	policy := newPolicy(t)
	webhook.SetResolver(policy, staticResolver("relay.acme.com", "10.0.0.5"))
	h := newHarness(t, s.srv.Client(), store.WebhookReceiver{ID: "r1", URL: "https://relay.acme.com/ci", Secret: "k"})
	h.w.URLPolicy = policy
	h.record(t, "layer.ingested", map[string]any{"layer": "l"})
	h.w.Pass(context.Background())
	if s.count() != 0 || h.receiver(t, "r1").FailureCount != 1 {
		t.Fatalf("a disallowed target: %d requests, failure_count %d; want 0 and 1", s.count(), h.receiver(t, "r1").FailureCount)
	}

	allowed := newHarness(t, s.srv.Client(), store.WebhookReceiver{ID: "r1", URL: s.srv.URL, Secret: "k"})
	allowed.w.URLPolicy = newPolicy(t, "127.0.0.1")
	allowed.record(t, "layer.ingested", map[string]any{"layer": "l"})
	allowed.w.Pass(context.Background())
	if s.count() != 1 {
		t.Errorf("an allowlisted target: %d requests, want 1", s.count())
	}

	var internalHits atomic.Int64
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { internalHits.Add(1) }))
	t.Cleanup(internal.Close)
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Redirect(w, &http.Request{}, internal.URL, http.StatusFound)
	}))
	t.Cleanup(redirector.Close)
	redirected := newHarness(t, nil, store.WebhookReceiver{ID: "r1", URL: redirector.URL, Secret: "k"})
	redirected.w.Backoff = []time.Duration{}
	redirected.record(t, "layer.ingested", map[string]any{"layer": "l"})
	redirected.w.Pass(context.Background())
	if internalHits.Load() != 0 || redirected.receiver(t, "r1").FailureCount != 1 {
		t.Errorf("redirect: %d internal hits, failure_count %d; want 0 and 1", internalHits.Load(), redirected.receiver(t, "r1").FailureCount)
	}
}

// Spec: §7.3.2 (Delivery) — an attempt that the receiver does not answer
// within the attempt timeout is transient.
func TestPass_AttemptTimeoutIsTransient(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release); slow.Close() })
	h := newHarness(t, slow.Client(), store.WebhookReceiver{ID: "r1", URL: slow.URL, Secret: "k"})
	h.w.AttemptTimeout = 50 * time.Millisecond
	h.record(t, "layer.ingested", map[string]any{"layer": "l"})
	h.w.Pass(context.Background())
	left := h.pending(t)
	if len(left) != 1 || left[0].Attempts != 1 {
		t.Fatalf("records after a timeout = %+v, want one with one attempt counted", left)
	}
	if r := h.receiver(t, "r1"); r.FailureCount != 0 {
		t.Errorf("a timeout with backoff left recorded a failure: %+v", r)
	}
}

// Spec: §7.3.2 (The receiver object), §13.12 (Shutdown) — an attempt the
// shutdown deadline cancels records nothing on its receiver or its record,
// so the record stays for another attempt once its claim lapses.
func TestPass_ShutdownDeadlineRecordsNothing(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	held := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(held.Close)
	t.Cleanup(func() { close(release) })
	h := newHarness(t, held.Client(), store.WebhookReceiver{ID: "r1", URL: held.URL, Secret: "k"})
	deadline, cancel := context.WithCancel(context.Background())
	h.w.Ctx = deadline
	go func() { <-entered; cancel() }()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(io.Discard)
	h.record(t, "layer.ingested", map[string]any{"layer": "l"})
	h.w.Pass(context.Background())
	if r := h.receiver(t, "r1"); r.FailureCount != 0 || !r.LastFailure.IsZero() || !r.LastDelivery.IsZero() {
		t.Errorf("receiver after a cut attempt = %+v", r)
	}
	if left := h.pending(t); len(left) != 1 || left[0].Attempts != 0 {
		t.Errorf("records after a cut attempt = %+v, want the record kept unchanged", left)
	}
	if !strings.Contains(buf.String(), "stopped at the shutdown deadline before it finished; it is attempted again once its claim lapses") {
		t.Errorf("log = %q", buf.String())
	}
}

// Spec: §7.3.2 (Per-receiver debounce window) — a window closes at the
// earliest close time of its records, and its batch holds one element per
// event type and key, with the body of the last record in the position of
// the first. Two copies of one artifact ID stay apart.
func TestPass_DebounceBatch(t *testing.T) {
	t.Parallel()
	s := newSink(t, false, nil)
	h := newHarness(t, s.srv.Client(), store.WebhookReceiver{ID: "ci", URL: s.srv.URL, Secret: "k", Debounce: time.Minute})
	start := h.clk.now()
	h.record(t, "artifact.published", map[string]any{"layer": "a", "id": "x", "version": "1.0.0"})
	h.clk.advance(time.Second)
	h.record(t, "artifact.published", map[string]any{"layer": "b", "id": "x", "version": "1.0.0"})
	h.clk.advance(time.Millisecond)
	h.record(t, "layer.ingested", map[string]any{"layer": "a"})
	h.clk.advance(time.Second)
	h.record(t, "artifact.published", map[string]any{"layer": "a", "id": "x", "version": "1.1.0"})
	h.w.Pass(context.Background())
	if s.count() != 0 {
		t.Fatalf("deliveries before the close = %d", s.count())
	}
	h.clk.advance(58*time.Second - time.Millisecond)
	h.w.Pass(context.Background())
	if s.count() != 1 {
		t.Fatalf("deliveries at the close = %d, want 1", s.count())
	}
	body, id, _ := s.at(0)
	var env struct {
		Event   string
		TraceID string `json:"trace_id"`
		Window  struct{ Start, End string }
		Count   int
		Events  []struct {
			Event string
			Data  map[string]any
		}
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatal(err)
	}
	if env.Event != "batch" || env.Count != 3 || len(id) != 32 || env.TraceID != "trace-artifact.published" {
		t.Fatalf("envelope = %+v", env)
	}
	if env.Window.Start != start.Format(time.RFC3339Nano) || env.Window.End != h.clk.now().Format(time.RFC3339Nano) {
		t.Errorf("window = %+v", env.Window)
	}
	first := env.Events[0].Data
	if first["layer"] != "a" || first["version"] != "1.1.0" || env.Events[1].Data["layer"] != "b" || env.Events[2].Event != "layer.ingested" {
		t.Errorf("events = %+v", env.Events)
	}
}

// Spec: §7.3.2 (Per-receiver debounce window) — a window whose receiver is
// disabled when it closes forms no batch, and its records are removed.
func TestPass_DisabledReceiverWindowIsRemoved(t *testing.T) {
	t.Parallel()
	s := newSink(t, false, nil)
	h := newHarness(t, s.srv.Client(), store.WebhookReceiver{ID: "ci", URL: s.srv.URL, Secret: "k", Debounce: time.Minute})
	h.record(t, "layer.ingested", map[string]any{"layer": "a"})
	h.w.Pass(context.Background())
	off := true
	if _, err := h.st.UpdateWebhookReceiver(context.Background(), "t", "ci", store.WebhookReceiverPatch{Disabled: &off}); err != nil {
		t.Fatal(err)
	}
	h.clk.advance(time.Minute)
	h.w.Pass(context.Background())
	recs, _ := h.st.WebhookWindowRecords(context.Background(), "t", "ci")
	if s.count() != 0 || len(recs) != 0 || len(h.pending(t)) != 0 {
		t.Errorf("deliveries %d, window records %d, records %d; want none", s.count(), len(recs), len(h.pending(t)))
	}
}

// Spec: §7.3.2 (Event records) — the ingest event types are recorded with
// their change; NewEvent builds the body and the debounce key of each type.
func TestNewEventAndRecordedWithChange(t *testing.T) {
	t.Parallel()
	for typ, want := range map[string]bool{
		"artifact.published": true, "artifact.deprecated": true, "domain.published": true,
		"layer.ingested": true, "layer.history_rewritten": true, "layer.config_changed": false,
	} {
		if webhook.RecordedWithChange(typ) != want {
			t.Errorf("RecordedWithChange(%s) = %t", typ, !want)
		}
	}
	for typ, want := range map[string]string{
		"artifact.published":      "l/x",
		"artifact.deprecated":     "l/x",
		"layer.ingested":          "l",
		"layer.history_rewritten": "l",
		"domain.published":        "finance",
		"layer.config_changed":    "",
	} {
		ev, err := webhook.NewEvent("t", typ, "tr", map[string]any{"email": "alice@acme.com"}, map[string]any{"layer": "l", "id": "x", "domain": "finance"}, time.Unix(0, 0))
		if err != nil || ev.DedupKey != want || ev.ID == "" || ev.TenantID != "t" {
			t.Errorf("NewEvent(%s) = %+v, %v; want key %q", typ, ev, err, want)
		}
	}
	if _, err := webhook.NewEvent("t", "x", "", nil, map[string]any{"bad": make(chan int)}, time.Now()); err == nil {
		t.Error("NewEvent encoded an unencodable payload")
	}
}

// failingRecords refuses event record writes.
type failingRecords struct{ *store.Memory }

func (failingRecords) RecordWebhookEvents(context.Context, ...store.EventRecord) error {
	return errors.New("store unavailable")
}

// Spec: §7.3.2 (Event records) — Record stores the event of a committed
// change; it records nothing for an event with no tenant, and logs a
// refused write with the event type, the trace ID, and the tenant.
func TestRecord(t *testing.T) {
	st := store.NewMemory()
	w := &webhook.Worker{Store: st}
	w.Record(context.Background(), "", "layer.config_changed", "tr", nil, nil)
	w.Record(context.Background(), "t", "layer.config_changed", "tr", nil, map[string]any{"layer": "l"})
	if refs, _ := st.ListWebhookEvents(context.Background(), 0); len(refs) != 1 || refs[0].TenantID != "t" {
		t.Fatalf("records = %+v, want the tenant event alone", refs)
	}
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(io.Discard)
	(&webhook.Worker{Store: failingRecords{st}}).Record(context.Background(), "t", "layer.config_changed", "tr-9", nil, nil)
	if got := buf.String(); !strings.Contains(got, "layer.config_changed (trace tr-9) in tenant t not recorded") {
		t.Errorf("log = %q", got)
	}
}

// Spec: §7.3.2 (Expansion) — Run makes a pass when woken, and a full page of
// event records wakes the next pass; Run returns when its context ends.
func TestRun_WakesAndStops(t *testing.T) {
	t.Parallel()
	s := newSink(t, false, nil)
	h := newHarness(t, s.srv.Client(), store.WebhookReceiver{ID: "r1", URL: s.srv.URL, Secret: "k", EventFilter: []string{"layer.config_changed"}})
	h.w.PollInterval = time.Hour
	for i := 0; i < 300; i++ {
		h.record(t, "layer.ingested", map[string]any{"layer": "l"})
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); h.w.Run(ctx) }()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if refs, _ := h.st.ListWebhookEvents(context.Background(), 0); len(refs) == 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if refs, _ := h.st.ListWebhookEvents(context.Background(), 0); len(refs) != 0 {
		t.Fatalf("event records left after the full page woke the next pass: %d", len(refs))
	}
	h.record(t, "layer.config_changed", map[string]any{"layer": "l"})
	h.w.Wake()
	deadline = time.Now().Add(3 * time.Second)
	for s.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if s.count() != 1 {
		t.Fatalf("deliveries after Wake = %d, want 1", s.count())
	}
	cancel()
	<-done
}

// Spec: §7.3.2 (Delivery guarantee) — X-Podium-Signature-384 carries the
// lowercase hex HMAC-SHA-384 of the body. The known answer is RFC 4231 test
// case 2.
func TestSignBody384_KnownAnswer(t *testing.T) {
	t.Parallel()
	const want = "af45d2e376484031617f78d2b58a6b1b9c7ef464f5a01b47e42ec3736322445e8e2240ca5e69e2c78b3239ecfab21649"
	if got := webhook.SignBody384([]byte("what do ya want for nothing?"), "Jefe"); got != want {
		t.Errorf("SignBody384 = %s, want %s", got, want)
	}
}

// Spec: §7.3.2 (Delivery guarantee) — VerifyBody384 accepts the value with
// or without its sha384= prefix and refuses another secret, another body, and
// a SHA-256 value, each with ErrSignatureMismatch.
func TestVerifyBody384(t *testing.T) {
	t.Parallel()
	body := []byte(`{"event":"layer.ingested"}`)
	sig := webhook.SignBody384(body, "secret")
	for _, ok := range []string{sig, "sha384=" + sig} {
		if err := webhook.VerifyBody384(body, ok, "secret"); err != nil {
			t.Errorf("VerifyBody384(%q) = %v", ok, err)
		}
	}
	bad := map[string]func() error{
		"wrong secret": func() error { return webhook.VerifyBody384(body, sig, "wrong") },
		"other body":   func() error { return webhook.VerifyBody384([]byte("{}"), sig, "secret") },
		"sha256 value": func() error { return webhook.VerifyBody384(body, "sha256="+webhook.SignBody(body, "secret"), "secret") },
	}
	for name, f := range bad {
		if err := f(); !errors.Is(err, webhook.ErrSignatureMismatch) {
			t.Errorf("%s: err = %v, want ErrSignatureMismatch", name, err)
		}
	}
}

// Spec: §7.3.2 (Delivery guarantee) — SetSignatureHeaders sets both headers
// with their algorithm prefixes.
func TestSetSignatureHeaders(t *testing.T) {
	t.Parallel()
	body := []byte("payload")
	h := http.Header{}
	webhook.SetSignatureHeaders(h, body, "k")
	if got, want := h.Get(webhook.SignatureHeader), "sha256="+webhook.SignBody(body, "k"); got != want {
		t.Errorf("%s = %q, want %q", webhook.SignatureHeader, got, want)
	}
	if got, want := h.Get(webhook.Signature384Header), "sha384="+webhook.SignBody384(body, "k"); got != want {
		t.Errorf("%s = %q, want %q", webhook.Signature384Header, got, want)
	}
}

func TestSignBody_RoundTrip(t *testing.T) {
	t.Parallel()
	body := []byte(`{"event":"artifact.published","data":{"id":"x"}}`)
	sig := webhook.SignBody(body, "secret")
	if err := webhook.VerifyBody(body, "sha256="+sig, "secret"); err != nil {
		t.Errorf("Verify: %v", err)
	}
	if err := webhook.VerifyBody(body, "sha256="+sig, "wrong"); err == nil {
		t.Errorf("Verify: expected mismatch with wrong secret")
	}
}

// Spec: §7.3.2 — the default client's redirect hook follows only a target
// the policy allows, and with no policy follows none; Policy returns the
// configured policy.
func TestWorker_RedirectHookAndPolicy(t *testing.T) {
	t.Parallel()
	policy := newPolicy(t)
	webhook.SetResolver(policy, func(_ context.Context, host string) ([]net.IP, error) {
		if host == "internal.acme.com" {
			return []net.IP{net.ParseIP("10.1.2.3")}, nil
		}
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	})
	withPolicy := webhook.WorkerCheckRedirect(&webhook.Worker{URLPolicy: policy})
	bad, _ := http.NewRequest(http.MethodGet, "https://internal.acme.com/x", nil)
	if err := withPolicy(bad, nil); !errors.Is(err, webhook.ErrDisallowedTarget) {
		t.Errorf("a private redirect target: %v", err)
	}
	good, _ := http.NewRequest(http.MethodGet, "https://hooks.acme.com/x", nil)
	if err := withPolicy(good, nil); err != nil {
		t.Errorf("a public redirect target: %v", err)
	}
	if err := webhook.WorkerCheckRedirect(&webhook.Worker{})(good, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Errorf("no policy: %v", err)
	}
	if (&webhook.Worker{URLPolicy: policy}).Policy() != policy || (&webhook.Worker{}).Policy() != nil {
		t.Error("Policy() does not return the configured policy")
	}
}

// brokenStore fails the dispatcher's reads.
type brokenStore struct{ *store.Memory }

var errBroken = errors.New("store unavailable")

func (brokenStore) WebhookEventTenants(context.Context) ([]string, error) {
	return nil, errBroken
}

func (brokenStore) DueWebhookWindows(context.Context, time.Time) ([]store.WebhookDueWindow, error) {
	return nil, errBroken
}

func (brokenStore) ClaimWebhookDeliveries(context.Context, time.Time, time.Time, int) ([]store.WebhookDelivery, error) {
	return nil, errBroken
}

// receiverReadFails fails the attempt's read of the receiver.
type receiverReadFails struct{ *store.Memory }

func (receiverReadFails) GetWebhookReceiver(context.Context, string, string) (store.WebhookReceiver, error) {
	return store.WebhookReceiver{}, errBroken
}

// Spec: §7.3.2 (Delivery) — a pass whose store reads fail logs each failure
// and changes nothing; an attempt whose receiver cannot be read sends nothing
// and keeps the record for a later claim; and a pass on an ended context
// does nothing.
func TestPass_StoreFailures(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(io.Discard)
	s := newSink(t, false, nil)
	h := newHarness(t, s.srv.Client(), store.WebhookReceiver{ID: "r1", URL: s.srv.URL, Secret: "k"})
	broken := &webhook.Worker{Store: brokenStore{h.st}}
	broken.Pass(context.Background())
	for _, want := range []string{"expand event records", "form debounce batches", "claim deliveries"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("log %q does not name %q", buf.String(), want)
		}
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	h.record(t, "layer.ingested", map[string]any{"layer": "l"})
	h.w.Pass(ended)
	if refs, _ := h.st.ListWebhookEvents(context.Background(), 0); len(refs) != 1 {
		t.Fatalf("a pass on an ended context expanded %d records", 1-len(refs))
	}
	unread := &webhook.Worker{Store: receiverReadFails{h.st}, HTTPClient: s.srv.Client(), Go: h.w.Go}
	unread.Pass(context.Background())
	if s.count() != 0 || !strings.Contains(buf.String(), "read the receiver") {
		t.Errorf("an unreadable receiver: %d requests, log %q", s.count(), buf.String())
	}

}

// Spec: §13.12 (Webhooks) — a worker with no poll interval set polls at the
// default and stops when its context ends.
func TestRun_DefaultPollInterval(t *testing.T) {
	t.Parallel()
	w := &webhook.Worker{Store: store.NewMemory()}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return when its context ended")
	}
}

// expandFailsFor fails the expansion of one tenant's records.
type expandFailsFor struct {
	*store.Memory
	tenant string
}

func (s expandFailsFor) ExpandWebhookEvents(ctx context.Context, tenantID string, ids []string) (int, error) {
	if tenantID == s.tenant {
		return 0, errBroken
	}
	return s.Memory.ExpandWebhookEvents(ctx, tenantID, ids)
}

// Spec: §7.3.2 (Expansion) — every replica expands the records of every
// tenant: a tenant whose expansion keeps failing is logged and skipped, and
// its records, more than a page of them older than every other tenant's,
// do not stop another tenant's events from being delivered.
func TestPass_OneTenantsExpansionFailureDoesNotStallOthers(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(io.Discard)
	s := newSink(t, false, nil)
	h := newHarness(t, s.srv.Client(), store.WebhookReceiver{TenantID: "b", ID: "rb", URL: s.srv.URL, Secret: "k"})
	for i := 0; i < 300; i++ {
		ev, err := webhook.NewEvent("a", "layer.ingested", "", nil, map[string]any{"layer": "l"}, h.clk.now())
		if err != nil {
			t.Fatal(err)
		}
		if err := h.st.RecordWebhookEvents(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
	}
	h.clk.advance(time.Second)
	ev, err := webhook.NewEvent("b", "layer.ingested", "trace-b", nil, map[string]any{"layer": "l"}, h.clk.now())
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.RecordWebhookEvents(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	h.w.Store = expandFailsFor{h.st, "a"}
	h.w.Pass(context.Background())
	if s.count() != 1 {
		t.Fatalf("deliveries to tenant b = %d, want 1", s.count())
	}
	if !strings.Contains(buf.String(), "expand the event records of tenant a") {
		t.Errorf("log %q does not name the failing tenant", buf.String())
	}
}

// lateRecord stores a second window record of the receiver right after the
// dispatcher's first read of the window, as another replica's expansion of
// a late event can.
type lateRecord struct {
	*store.Memory
	once sync.Once
	ev   store.EventRecord
}

func (s *lateRecord) WebhookWindowRecords(ctx context.Context, tenantID, receiverID string) ([]store.WebhookDelivery, error) {
	recs, err := s.Memory.WebhookWindowRecords(ctx, tenantID, receiverID)
	s.once.Do(func() {
		_ = s.RecordWebhookEvents(ctx, s.ev)
		_, _ = s.ExpandWebhookEvents(ctx, s.ev.TenantID, []string{s.ev.ID})
	})
	return recs, err
}

// Spec: §7.3.2 (Per-receiver debounce window) — a window record stored
// before the batch's transaction belongs to the batch: a record another
// replica stores between the dispatcher's read of the window and its commit
// lands in the one batch, rather than in a second batch.
func TestPass_RecordStoredBeforeTheBatchCommitJoinsTheBatch(t *testing.T) {
	t.Parallel()
	s := newSink(t, false, nil)
	h := newHarness(t, s.srv.Client(), store.WebhookReceiver{ID: "ci", URL: s.srv.URL, Secret: "k", Debounce: time.Second})
	h.record(t, "artifact.published", map[string]any{"layer": "a", "id": "x"})
	h.w.Pass(context.Background())
	late, err := webhook.NewEvent("t", "artifact.published", "", nil, map[string]any{"layer": "b", "id": "x"}, h.clk.now())
	if err != nil {
		t.Fatal(err)
	}
	h.w.Store = &lateRecord{Memory: h.st, ev: late}
	h.clk.advance(time.Minute)
	h.w.Pass(context.Background())
	h.w.Pass(context.Background())
	if s.count() != 1 {
		t.Fatalf("batches = %d, want 1", s.count())
	}
	body, _, _ := s.at(0)
	var env struct{ Count int }
	if err := json.Unmarshal(body, &env); err != nil || env.Count != 2 {
		t.Errorf("batch count = %d (%v), want 2", env.Count, err)
	}
}

// competingFormer stands in for another replica: right after this
// replica's first read of the window, it commits that window's batch and
// expands a fresh event, which opens the receiver's next window.
type competingFormer struct {
	*store.Memory
	once  sync.Once
	fresh store.EventRecord
}

func (s *competingFormer) WebhookWindowRecords(ctx context.Context, tenantID, receiverID string) ([]store.WebhookDelivery, error) {
	recs, err := s.Memory.WebhookWindowRecords(ctx, tenantID, receiverID)
	s.once.Do(func() {
		ids := make([]string, len(recs))
		for i, r := range recs {
			ids[i] = r.ID
		}
		_, _ = s.CommitWebhookBatch(ctx, tenantID, receiverID, ids, nil)
		_ = s.RecordWebhookEvents(ctx, s.fresh)
		_, _ = s.ExpandWebhookEvents(ctx, tenantID, []string{s.fresh.ID})
	})
	return recs, err
}

// Spec: §7.3.2 (Per-receiver debounce window) — when another replica forms
// the window's batch between this replica's read and its commit, the
// re-read finds only the next window's record, which closes one debounce
// later, and this replica neither batches nor removes it.
func TestPass_CompetingFormerDoesNotCloseTheNextWindowEarly(t *testing.T) {
	t.Parallel()
	s := newSink(t, false, nil)
	h := newHarness(t, s.srv.Client(), store.WebhookReceiver{ID: "ci", URL: s.srv.URL, Secret: "k", Debounce: time.Minute})
	h.record(t, "layer.ingested", map[string]any{"layer": "a"})
	h.w.Pass(context.Background())
	h.clk.advance(2 * time.Minute)
	fresh, err := webhook.NewEvent("t", "layer.ingested", "", nil, map[string]any{"layer": "b"}, h.clk.now())
	if err != nil {
		t.Fatal(err)
	}
	h.w.Store = &competingFormer{Memory: h.st, fresh: fresh}
	h.w.Pass(context.Background())
	recs, _ := h.st.WebhookWindowRecords(context.Background(), "t", "ci")
	if s.count() != 0 || len(recs) != 1 {
		t.Errorf("deliveries %d, window records left %d; want 0 and the next window's 1", s.count(), len(recs))
	}
}

// commitNeverApplies refuses every batch commit, as a window that another
// replica changes before each commit would.
type commitNeverApplies struct {
	*store.Memory
	commits int
}

func (s *commitNeverApplies) CommitWebhookBatch(context.Context, string, string, []string, *store.WebhookDelivery) (bool, error) {
	s.commits++
	return false, nil
}

// notFoundReceiver answers every receiver read with ErrNotFound while the
// receiver's records stay stored, as a delete that commits between the read
// of the records and the read of the receiver leaves them.
type notFoundReceiver struct{ *store.Memory }

func (notFoundReceiver) GetWebhookReceiver(context.Context, string, string) (store.WebhookReceiver, error) {
	return store.WebhookReceiver{}, store.ErrNotFound
}

// rescheduleFails fails every reschedule of a delivery.
type rescheduleFails struct{ *store.Memory }

func (rescheduleFails) RescheduleWebhookDelivery(context.Context, store.WebhookDelivery, time.Time) (bool, error) {
	return false, errBroken
}

// Spec: §7.3.2 (Per-receiver debounce window, Delivery) — a window whose
// commit keeps finding it changed is tried batchAttempts times in a pass
// and then left for the next pass; a window whose receiver reads as gone is
// removed without a batch; a formation whose receiver read fails is logged
// and leaves the window; and a reschedule that fails is logged and leaves
// the record for its claim to lapse.
func TestPass_BatchFormationEdges(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(io.Discard)
	s := newSink(t, false, func(int) int { return http.StatusServiceUnavailable })
	h := newHarness(t, s.srv.Client(), store.WebhookReceiver{ID: "ci", URL: s.srv.URL, Secret: "k", Debounce: time.Minute})
	h.record(t, "layer.ingested", map[string]any{"layer": "a"})
	h.w.Pass(context.Background())
	h.clk.advance(time.Minute)

	never := &commitNeverApplies{Memory: h.st}
	h.w.Store = never
	h.w.Pass(context.Background())
	if recs, _ := h.st.WebhookWindowRecords(context.Background(), "t", "ci"); never.commits != 3 || len(recs) != 1 || s.count() != 0 {
		t.Fatalf("a window that never commits: %d commits, %d records, %d deliveries; want 3, 1, 0", never.commits, len(recs), s.count())
	}

	h.w.Store = receiverReadFails{h.st}
	h.w.Pass(context.Background())
	if !strings.Contains(buf.String(), "form the batch of receiver ci in tenant t") {
		t.Errorf("a failed formation was not logged: %q", buf.String())
	}

	h.w.Store = rescheduleFails{h.st}
	h.w.Pass(context.Background())
	if s.count() != 1 || !strings.Contains(buf.String(), "reschedule") {
		t.Errorf("a failed reschedule: %d deliveries, log %q", s.count(), buf.String())
	}

	h.record(t, "layer.ingested", map[string]any{"layer": "b"})
	h.w.Store = h.st
	h.w.Pass(context.Background())
	h.clk.advance(time.Minute)
	h.w.Store = notFoundReceiver{h.st}
	h.w.Pass(context.Background())
	if recs, _ := h.st.WebhookWindowRecords(context.Background(), "t", "ci"); len(recs) != 0 {
		t.Errorf("window records of a receiver read as gone = %d, want 0", len(recs))
	}
}

// cancelOnExpand cancels the pass's context and fails, as a store call that
// a stopping registry's shutdown cuts does.
type cancelOnExpand struct {
	*store.Memory
	cancel context.CancelFunc
}

func (s cancelOnExpand) ExpandWebhookEvents(context.Context, string, []string) (int, error) {
	s.cancel()
	return 0, context.Canceled
}

func (s cancelOnExpand) WebhookWindowRecords(context.Context, string, string) ([]store.WebhookDelivery, error) {
	s.cancel()
	return nil, context.Canceled
}

// Spec: §7.3.2 (Per-receiver debounce window, Delivery), §13.12 (Shutdown) —
// a window closes at the earliest close time among its records, also when a
// later record closes first; a record whose stored body is not JSON fails
// its window's formation, which is logged; a pass whose context ends inside
// a store call stops without logging; and a pass with no free attempt slot
// claims nothing.
func TestPass_WindowAndClaimEdges(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(io.Discard)
	s := newSink(t, false, nil)
	h := newHarness(t, s.srv.Client(), store.WebhookReceiver{ID: "ci", URL: s.srv.URL, Secret: "k", Debounce: time.Hour})
	ctx := context.Background()
	h.record(t, "layer.ingested", map[string]any{"layer": "a"})
	h.w.Pass(ctx)
	short := time.Minute
	if _, err := h.st.UpdateWebhookReceiver(ctx, "t", "ci", store.WebhookReceiverPatch{Debounce: &short}); err != nil {
		t.Fatal(err)
	}
	h.clk.advance(time.Second)
	h.record(t, "layer.ingested", map[string]any{"layer": "b"})
	h.w.Pass(ctx)
	h.clk.advance(time.Minute)
	h.w.Pass(ctx)
	if s.count() != 1 {
		t.Fatalf("batches at the later record's earlier close = %d, want 1", s.count())
	}

	if err := h.st.RecordWebhookEvents(ctx, store.EventRecord{TenantID: "t", ID: "bad", Type: "layer.ingested", Body: []byte("not json"), RecordedAt: h.clk.now()}); err != nil {
		t.Fatal(err)
	}
	h.w.Pass(ctx)
	h.clk.advance(time.Minute)
	h.w.Pass(ctx)
	if !strings.Contains(buf.String(), "form the batch of receiver ci in tenant t") || s.count() != 1 {
		t.Errorf("a window with a body that is not JSON: %d deliveries, log %q", s.count(), buf.String())
	}

	buf.Reset()
	h.record(t, "domain.published", map[string]any{"domain": "finance"})
	stopping, cancel := context.WithCancel(ctx)
	h.w.Store = cancelOnExpand{Memory: h.st, cancel: cancel}
	h.w.Pass(stopping)
	stopping, cancel = context.WithCancel(ctx)
	h.w.Store = cancelOnExpand{Memory: h.st, cancel: cancel}
	if err := h.st.DeleteWebhookReceiver(ctx, "t", "ci"); err != nil {
		t.Fatal(err)
	}
	if err := h.st.CreateWebhookReceiver(ctx, store.WebhookReceiver{TenantID: "t", ID: "w", URL: s.srv.URL, Secret: "k", Debounce: time.Second}); err != nil {
		t.Fatal(err)
	}
	h.w.Store = h.st
	h.record(t, "layer.ingested", map[string]any{"layer": "c"})
	h.w.Pass(ctx)
	h.clk.advance(time.Minute)
	h.w.Store = cancelOnExpand{Memory: h.st, cancel: cancel}
	h.w.Pass(stopping)
	if buf.String() != "" {
		t.Errorf("a pass whose context ended logged %q", buf.String())
	}

	release := make(chan struct{})
	busy := &webhook.Worker{Store: h.st, HTTPClient: s.srv.Client(), MaxConcurrent: 1,
		Go: func(_ string, fn func()) bool { go func() { <-release; fn() }(); return true }}
	h.record(t, "layer.ingested", map[string]any{"layer": "d"})
	if err := h.st.CreateWebhookReceiver(ctx, store.WebhookReceiver{TenantID: "t", ID: "plain", URL: s.srv.URL, Secret: "k"}); err != nil {
		t.Fatal(err)
	}
	h.record(t, "layer.ingested", map[string]any{"layer": "e"})
	before := s.count()
	busy.Pass(ctx)
	busy.Pass(ctx)
	close(release)
	deadline := time.Now().Add(3 * time.Second)
	for s.count() == before && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if s.count() != before+1 {
		t.Errorf("deliveries with one attempt slot over two passes = %d, want %d", s.count(), before+1)
	}
}

// Spec: §7.3.2 (Delivery guarantee), §13.12 (Cryptography profile) — under
// cnsa2 a delivery carries X-Podium-Signature-384 alone, both headers with a
// bare webhooks entry, and the SHA-384 header alone with webhooks:cnsa1. The
// test installs the process policy, so it does not run in parallel.
func TestPass_CNSA2OmitsTheSHA256Header(t *testing.T) {
	for _, tc := range []struct {
		entries string
		with256 bool
	}{{"", false}, {"webhooks", true}, {"webhooks:cnsa1", false}} {
		s, err := cryptoprofile.Parse("cnsa2", true, tc.entries)
		if err != nil {
			t.Fatal(err)
		}
		outbound.SetDefault(outbound.New(s))
		sk := newSink(t, false, nil)
		h := newHarness(t, sk.srv.Client(), store.WebhookReceiver{ID: "r1", URL: sk.srv.URL, Secret: "k"})
		h.record(t, "artifact.published", map[string]any{"id": "x", "layer": "l"})
		h.w.Pass(context.Background())
		outbound.SetDefault(nil)
		if sk.count() != 1 {
			t.Fatalf("%q: deliveries = %d, want 1", tc.entries, sk.count())
		}
		body, _, sig := sk.at(0)
		if (sig != "") != tc.with256 || webhook.VerifyBody384(body, sk.sig384(0), "k") != nil {
			t.Errorf("%q: X-Podium-Signature %q, X-Podium-Signature-384 %q; want the SHA-256 header %v", tc.entries, sig, sk.sig384(0), tc.with256)
		}
	}
}
