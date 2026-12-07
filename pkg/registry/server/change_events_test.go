package server_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
)

// seedEventsStore seeds the tenants and layers newEventsRegistry seeds.
func seedEventsStore(t *testing.T) *store.Memory {
	t.Helper()
	ctx := context.Background()
	mem := store.NewMemory()
	for _, tenant := range []string{"t", "B"} {
		if err := mem.CreateTenant(ctx, store.Tenant{ID: tenant}); err != nil {
			t.Fatalf("CreateTenant %s: %v", tenant, err)
		}
	}
	for _, cfg := range []store.LayerConfig{
		{TenantID: "t", ID: "eng", SourceType: "local", Order: 1, Groups: []string{"eng"}},
		{TenantID: "t", ID: "pub", SourceType: "local", Order: 2, Public: true},
		{TenantID: "B", ID: "pub-b", SourceType: "local", Order: 1, Public: true},
	} {
		if err := mem.PutLayerConfig(ctx, cfg); err != nil {
			t.Fatalf("PutLayerConfig %s: %v", cfg.ID, err)
		}
	}
	return mem
}

// eventReplica is one registry process of a test deployment.
type eventReplica struct {
	srv *server.Server
	ts  *httptest.Server
}

// newEventReplicas serves n registries bound to tenant "t" over one store, as
// replicas that share a metadata store do. The poll interval is short so a
// replica learns another's events quickly.
func newEventReplicas(t *testing.T, st store.Store, n int) []eventReplica {
	t.Helper()
	out := make([]eventReplica, n)
	for i := range out {
		srv := server.New(core.New(st, "t", nil), withEventsIdentities(),
			server.WithChangeEventPollInterval(20*time.Millisecond))
		srv.SetHeartbeatForTesting(50 * time.Millisecond)
		ts := httptest.NewServer(srv.Handler())
		t.Cleanup(ts.Close)
		out[i] = eventReplica{srv: srv, ts: ts}
	}
	return out
}

// streamLines opens GET /v1/events as user with the given query and returns
// the response status and a channel of every line other than _heartbeat.
func streamLines(t *testing.T, base, user, query string) (int, <-chan map[string]any) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/events"+query, nil)
	if user != "" {
		req.Header.Set(eventsUserHeader, user)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /v1/events%s: %v", query, err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	out := make(chan map[string]any, 64)
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		var env map[string]any
		_ = json.Unmarshal(body, &env)
		out <- env
		close(out)
		return resp.StatusCode, out
	}
	go func() {
		defer close(out)
		scan := bufio.NewScanner(resp.Body)
		for scan.Scan() {
			var ev map[string]any
			if json.Unmarshal(scan.Bytes(), &ev) != nil || ev["event"] == "_heartbeat" {
				continue
			}
			out <- ev
		}
	}()
	return http.StatusOK, out
}

// takeLines reads n lines from ch, failing after two seconds.
func takeLines(t *testing.T, who string, ch <-chan map[string]any, n int) []map[string]any {
	t.Helper()
	var got []map[string]any
	for len(got) < n {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("%s: stream closed after %d of %d lines", who, len(got), n)
			}
			got = append(got, ev)
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: %d of %d lines within 2s", who, len(got), n)
		}
	}
	return got
}

// expectQuiet fails when ch carries a line within d.
func expectQuiet(t *testing.T, who string, ch <-chan map[string]any, d time.Duration) {
	t.Helper()
	select {
	case ev := <-ch:
		t.Fatalf("%s: unexpected line %v", who, ev)
	case <-time.After(d):
	}
}

// summarize renders lines as event:data.id:id-present, in order.
func summarize(lines []map[string]any) string {
	parts := make([]string, 0, len(lines))
	for _, ev := range lines {
		data, _ := ev["data"].(map[string]any)
		parts = append(parts, ev["event"].(string)+":"+asString(data["id"]))
	}
	return strings.Join(parts, " ")
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func ids(lines []map[string]any) []string {
	out := make([]string, 0, len(lines))
	for _, ev := range lines {
		out = append(out, asString(ev["id"]))
	}
	return out
}

// Spec: §7.6 (Change-event stream) — every replica that shares one metadata
// store delivers every event of the subscriber's tenant, whichever replica
// published it, in the order the store recorded it, under one id. On the base
// the stream was an in-process bus, so the other replica's subscriber
// received nothing.
func TestChangeEvents_EveryReplicaDeliversEveryEvent(t *testing.T) {
	t.Parallel()
	reps := newEventReplicas(t, seedEventsStore(t), 2)
	_, onA := streamLines(t, reps[0].ts.URL, "bob", "")
	_, onB := streamLines(t, reps[1].ts.URL, "bob", "")

	publishArtifact(reps[0].srv, pubScope, "one")
	publishArtifact(reps[1].srv, pubScope, "two")
	publishArtifact(reps[0].srv, pubScope, "three")

	a := takeLines(t, "A", onA, 3)
	b := takeLines(t, "B", onB, 3)
	want := "artifact.published:one artifact.published:two artifact.published:three"
	if summarize(a) != want || summarize(b) != want {
		t.Fatalf("A = %s\nB = %s\nwant %s", summarize(a), summarize(b), want)
	}
	for i, id := range ids(a) {
		if !store.ChangeEventIDPattern.MatchString(id) || id != ids(b)[i] {
			t.Fatalf("ids A=%v B=%v, want the same 32-hex ids on both replicas", ids(a), ids(b))
		}
	}
}

// Spec: §7.6 (Resume) — a stream reopened on another replica with after set to
// the last id received delivers the later events, oldest first, and none up to
// and including the named one, then continues live.
func TestChangeEvents_ResumeOnAnotherReplica(t *testing.T) {
	t.Parallel()
	reps := newEventReplicas(t, seedEventsStore(t), 2)
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, reps[0].ts.URL+"/v1/events", nil)
	req.Header.Set(eventsUserHeader, "bob")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	publishArtifact(reps[0].srv, pubScope, "one")
	publishArtifact(reps[0].srv, pubScope, "two")
	scan := bufio.NewScanner(resp.Body)
	var last string
	for seen := 0; seen < 2 && scan.Scan(); {
		var ev map[string]any
		_ = json.Unmarshal(scan.Bytes(), &ev)
		if ev["event"] == "artifact.published" {
			last = asString(ev["id"])
			seen++
		}
	}
	cancel()
	_ = resp.Body.Close()

	publishArtifact(reps[1].srv, pubScope, "three")
	publishArtifact(reps[0].srv, engScope, "withheld-from-bob")
	publishArtifact(reps[1].srv, pubScope, "four")
	_, resumed := streamLines(t, reps[1].ts.URL, "bob", "?after="+last)
	got := takeLines(t, "resumed", resumed, 2)
	if s := summarize(got); s != "artifact.published:three artifact.published:four" {
		t.Fatalf("resumed backlog = %s, want three then four", s)
	}
	publishArtifact(reps[0].srv, pubScope, "five")
	if s := summarize(takeLines(t, "resumed", resumed, 1)); s != "artifact.published:five" {
		t.Fatalf("live after backlog = %s, want five", s)
	}
}

// Spec: §7.6 (Resume) — an after that names no event the log retains for the
// subscriber's tenant opens with _resync and continues as a stream opened
// without after; a malformed after is refused before any stream opens.
func TestChangeEvents_ResyncAndMalformedAfter(t *testing.T) {
	t.Parallel()
	mem := seedEventsStore(t)
	reps := newEventReplicas(t, mem, 1)
	ctx := context.Background()
	old := store.ChangeEvent{ID: store.NewChangeEventID(), TenantID: "t", Type: "artifact.published"}
	if _, err := mem.RecordChangeEvent(ctx, old); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if _, err := mem.DeleteExpiredChangeEvents(ctx, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	other := store.ChangeEvent{ID: store.NewChangeEventID(), TenantID: "B", Type: "artifact.published"}
	if _, err := mem.RecordChangeEvent(ctx, other); err != nil {
		t.Fatal(err)
	}
	for name, after := range map[string]string{
		"never issued":  store.NewChangeEventID(),
		"other tenant":  other.ID,
		"deleted event": old.ID,
	} {
		_, ch := streamLines(t, reps[0].ts.URL, "bob", "?after="+after)
		first := takeLines(t, name, ch, 1)[0]
		if first["event"] != "_resync" || first["id"] != nil {
			t.Fatalf("%s: first line %v, want {\"event\":\"_resync\"}", name, first)
		}
		publishArtifact(reps[0].srv, pubScope, name)
		if s := summarize(takeLines(t, name, ch, 1)); s != "artifact.published:"+name {
			t.Fatalf("%s: after _resync got %s", name, s)
		}
	}
	for _, bad := range []string{"xyz", "", strings.Repeat("A", 32)} {
		status, ch := streamLines(t, reps[0].ts.URL, "bob", "?after="+bad)
		env := <-ch
		if status != http.StatusBadRequest || env["code"] != "registry.invalid_argument" {
			t.Fatalf("after=%q: status %d body %v, want 400 registry.invalid_argument", bad, status, env)
		}
	}
}

// faultLog fails the change-event log methods it is armed for.
type faultLog struct {
	store.Store
	mu         sync.Mutex
	failHead   bool
	failRec    bool
	failLookup bool
}

func (f *faultLog) ChangeEventBounds(ctx context.Context) (int64, int64, error) {
	f.mu.Lock()
	fail := f.failHead
	f.mu.Unlock()
	if fail {
		return 0, 0, errors.New("head unreadable")
	}
	return f.Store.ChangeEventBounds(ctx)
}

func (f *faultLog) LookupChangeEvent(ctx context.Context, tenant, id string) (int64, bool, error) {
	f.mu.Lock()
	fail := f.failLookup
	f.mu.Unlock()
	if fail {
		return 0, false, errors.New("lookup failed")
	}
	return f.Store.LookupChangeEvent(ctx, tenant, id)
}

// arm sets the faults under the mutex.
func (f *faultLog) arm(head, rec, lookup bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failHead, f.failRec, f.failLookup = head, rec, lookup
}

func (f *faultLog) RecordChangeEvent(ctx context.Context, ev store.ChangeEvent) (int64, error) {
	f.mu.Lock()
	fail := f.failRec
	f.mu.Unlock()
	if fail {
		return 0, errors.New("record refused")
	}
	return f.Store.RecordChangeEvent(ctx, ev)
}

// Spec: §7.6 (Store reads, Change-event stream) — a stream whose starting point
// cannot be read is refused with 503 registry.unavailable; an event the
// registry fails to record reaches no subscriber and is logged with its type,
// trace ID, and tenant; an event with no tenant is not recorded.
//
// Not parallel: it redirects the standard logger.
func TestChangeEvents_StoreFailures(t *testing.T) {
	logs := captureLog(t)
	f := &faultLog{Store: seedEventsStore(t)}
	reps := newEventReplicas(t, f, 1)

	f.mu.Lock()
	f.failHead = true
	f.mu.Unlock()
	status, ch := streamLines(t, reps[0].ts.URL, "bob", "")
	if env := <-ch; status != http.StatusServiceUnavailable || env["code"] != "registry.unavailable" {
		t.Fatalf("unreadable head: status %d body %v, want 503 registry.unavailable", status, env)
	}
	f.mu.Lock()
	f.failHead, f.failRec = false, true
	f.mu.Unlock()
	_, live := streamLines(t, reps[0].ts.URL, "bob", "")
	publishArtifact(reps[0].srv, pubScope, "lost")
	expectQuiet(t, "unrecorded", live, 200*time.Millisecond)
	if !strings.Contains(logs.String(), "change events: record artifact.published trace  tenant t: record refused") {
		t.Fatalf("log = %q, want the record failure with type, trace, and tenant", logs.String())
	}
	f.mu.Lock()
	f.failRec = false
	f.mu.Unlock()
	publishArtifact(reps[0].srv, core.EventScope{Layers: []string{"pub"}}, "no-tenant")
	if evs, _ := f.ListChangeEvents(context.Background(), "", 0, 0); len(evs) != 0 {
		t.Fatalf("log holds %d events, want none for a failed record and a tenantless event", len(evs))
	}
}

// blockingWriter is a ResponseWriter whose body writes block until release
// closes, so the stream cannot take events while the test publishes.
type blockingWriter struct {
	header  http.Header
	release chan struct{}
	mu      sync.Mutex
	body    bytes.Buffer
	wrote   chan struct{}
	once    sync.Once
}

func (b *blockingWriter) Header() http.Header { return b.header }
func (b *blockingWriter) WriteHeader(int)     {}
func (b *blockingWriter) Flush()              {}
func (b *blockingWriter) Write(p []byte) (int, error) {
	b.once.Do(func() { close(b.wrote) })
	<-b.release
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.body.Write(p)
}

// Spec: §7.6 (Slow subscribers) — a subscriber that reads more slowly than
// events arrive receives every event, later, from the log. On the base the
// bus dropped what a full buffer could not take.
func TestChangeEvents_SlowSubscriberReceivesEveryEvent(t *testing.T) {
	t.Parallel()
	reps := newEventReplicas(t, seedEventsStore(t), 1)
	srv := reps[0].srv
	srv.SetEventBufferForTesting(2)
	w := &blockingWriter{header: http.Header{}, release: make(chan struct{}), wrote: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/events?type=artifact.published", nil)
	req.Header.Set(eventsUserHeader, "bob")
	done := make(chan struct{})
	go func() { defer close(done); srv.Handler().ServeHTTP(w, req) }()

	time.Sleep(50 * time.Millisecond) // the stream is registered
	publishArtifact(srv, pubScope, "e0")
	<-w.wrote // the stream holds e0 and blocks writing it
	const total = 20
	for i := 1; i < total; i++ {
		publishArtifact(srv, pubScope, "e"+string(rune('a'+i)))
	}
	time.Sleep(100 * time.Millisecond) // the feed dispatched all of them
	close(w.release)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		w.mu.Lock()
		n := strings.Count(w.body.String(), `"artifact.published"`)
		w.mu.Unlock()
		if n == total {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	var got []string
	for _, line := range strings.Split(strings.TrimSpace(w.body.String()), "\n") {
		var ev map[string]any
		if json.Unmarshal([]byte(line), &ev) == nil && ev["event"] == "artifact.published" {
			got = append(got, asString(ev["data"].(map[string]any)["id"]))
		}
	}
	want := []string{"e0"}
	for i := 1; i < total; i++ {
		want = append(want, "e"+string(rune('a'+i)))
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("slow subscriber got %v, want every event in order %v", got, want)
	}
}

// Spec: §7.6 (Change-event stream visibility) — a backlog delivery withholds
// what a live delivery withholds, and the prior-visibility arm of a
// layer.config_changed applies on a replica that did not publish it.
func TestChangeEvents_VisibilityOnBacklogAndOtherReplica(t *testing.T) {
	t.Parallel()
	reps := newEventReplicas(t, seedEventsStore(t), 2)
	// An anchor event both subscribers can resume after.
	_, anchorCh := streamLines(t, reps[0].ts.URL, "bob", "")
	publishArtifact(reps[0].srv, pubScope, "anchor")
	anchor := asString(takeLines(t, "anchor", anchorCh, 1)[0]["id"])

	publishArtifact(reps[0].srv, engScope, "eng-only")
	publishArtifact(reps[0].srv, pubScope, "everyone")
	_, bob := streamLines(t, reps[1].ts.URL, "bob", "?after="+anchor)
	_, alice := streamLines(t, reps[1].ts.URL, "alice", "?after="+anchor)
	if s := summarize(takeLines(t, "bob", bob, 1)); s != "artifact.published:everyone" {
		t.Fatalf("bob backlog = %s, want only the public event", s)
	}
	if s := summarize(takeLines(t, "alice", alice, 2)); s != "artifact.published:eng-only artifact.published:everyone" {
		t.Fatalf("alice backlog = %s", s)
	}

	// bob could see "pub" before it was made eng-only: the withdrawal reaches
	// him on replica B although replica A published it.
	prior := layer.Visibility{Public: true}
	reps[0].srv.PublishEvent(context.Background(),
		core.EventScope{TenantID: "t", Layers: []string{"eng"}, Prior: &prior},
		"layer.config_changed", map[string]any{"layer": "eng", "action": "update"})
	got := takeLines(t, "bob", bob, 1)[0]
	if got["event"] != "layer.config_changed" {
		t.Fatalf("bob got %v, want the withdrawing layer.config_changed", got)
	}
}

// listFaults fails ListChangeEvents while armed.
type listFaults struct {
	store.Store
	failing atomic.Bool
	calls   atomic.Int64
}

func (l *listFaults) ListChangeEvents(ctx context.Context, tenant string, after int64, limit int) ([]store.ChangeEvent, error) {
	l.calls.Add(1)
	if l.failing.Load() {
		return nil, errors.New("log unreadable")
	}
	return l.Store.ListChangeEvents(ctx, tenant, after, limit)
}

// Spec: §7.6 (Store reads) — a failed read of the log delays delivery and
// loses no retained event: a resumed stream whose backlog read fails, and a
// feed whose read fails, deliver every event once the reads succeed, and the
// feed logs the failure once.
//
// Not parallel: it redirects the standard logger.
func TestChangeEvents_FailedReadsDelayDelivery(t *testing.T) {
	logs := captureLog(t)
	f := &listFaults{Store: seedEventsStore(t)}
	reps := newEventReplicas(t, f, 1)
	_, anchorCh := streamLines(t, reps[0].ts.URL, "bob", "")
	publishArtifact(reps[0].srv, pubScope, "anchor")
	anchor := asString(takeLines(t, "anchor", anchorCh, 1)[0]["id"])

	f.failing.Store(true)
	publishArtifact(reps[0].srv, pubScope, "while-failing")
	_, resumed := streamLines(t, reps[0].ts.URL, "bob", "?after="+anchor)
	before := f.calls.Load()
	deadline := time.Now().Add(2 * time.Second)
	for f.calls.Load() < before+3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	expectQuiet(t, "resumed while the log fails", resumed, 50*time.Millisecond)
	f.failing.Store(false)
	if s := summarize(takeLines(t, "resumed", resumed, 1)); s != "artifact.published:while-failing" {
		t.Fatalf("resumed after the failure = %s", s)
	}
	if s := summarize(takeLines(t, "live", anchorCh, 1)); s != "artifact.published:while-failing" {
		t.Fatalf("live after the failure = %s", s)
	}
	if n := strings.Count(logs.String(), "change events: read the log: log unreadable"); n != 1 {
		t.Fatalf("feed logged the failure %d times, want once:\n%s", n, logs.String())
	}
}

// Spec: §7.6 (Slow subscribers) — when retention deletes an event before a
// slow stream delivered it, the stream sends _resync and continues with the
// events recorded later.
func TestChangeEvents_SlowSubscriberResyncsAfterRetention(t *testing.T) {
	t.Parallel()
	mem := seedEventsStore(t)
	reps := newEventReplicas(t, mem, 1)
	srv := reps[0].srv
	srv.SetEventBufferForTesting(1)
	w := &blockingWriter{header: http.Header{}, release: make(chan struct{}), wrote: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/events", nil)
	req.Header.Set(eventsUserHeader, "bob")
	done := make(chan struct{})
	go func() { defer close(done); srv.Handler().ServeHTTP(w, req) }()
	time.Sleep(50 * time.Millisecond)
	publishArtifact(srv, pubScope, "held")
	<-w.wrote
	for _, id := range []string{"lost-1", "lost-2", "lost-3"} {
		publishArtifact(srv, pubScope, id)
	}
	time.Sleep(100 * time.Millisecond)
	if _, err := mem.DeleteExpiredChangeEvents(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	close(w.release)
	time.Sleep(200 * time.Millisecond)
	publishArtifact(srv, pubScope, "after")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		w.mu.Lock()
		ok := strings.Contains(w.body.String(), `"after"`)
		w.mu.Unlock()
		if ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	var got []string
	for _, line := range strings.Split(strings.TrimSpace(w.body.String()), "\n") {
		var ev map[string]any
		if json.Unmarshal([]byte(line), &ev) != nil || ev["event"] == "_heartbeat" {
			continue
		}
		if ev["event"] == "_resync" {
			got = append(got, "_resync")
			continue
		}
		got = append(got, asString(ev["data"].(map[string]any)["id"]))
	}
	// The stream may deliver the live events its buffer held before it
	// notices the deletion, depending on which it reads first; the events the
	// buffer could not hold are gone, and _resync precedes the next event.
	joined := strings.Join(got, ",")
	if !strings.HasSuffix(joined, "_resync,after") || strings.Contains(joined, "lost-2") || strings.Contains(joined, "lost-3") {
		t.Fatalf("slow stream after retention = %v, want _resync then after, and none of the events retention deleted unread", got)
	}
}

// Spec: §7.6 — /v1/events answers only GET.
func TestChangeEvents_MethodNotAllowed(t *testing.T) {
	t.Parallel()
	reps := newEventReplicas(t, seedEventsStore(t), 1)
	resp, err := http.Post(reps[0].ts.URL+"/v1/events", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST /v1/events = %d, want 405", resp.StatusCode)
	}
}

// noFlushWriter is a ResponseWriter that cannot stream.
type noFlushWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *noFlushWriter) Header() http.Header         { return w.header }
func (w *noFlushWriter) WriteHeader(code int)        { w.status = code }
func (w *noFlushWriter) Write(p []byte) (int, error) { return w.body.Write(p) }

// Spec: §7.6 — a response writer that cannot flush cannot carry the stream,
// so the request is refused rather than buffered without end.
func TestChangeEvents_RefusesAWriterThatCannotStream(t *testing.T) {
	t.Parallel()
	reps := newEventReplicas(t, seedEventsStore(t), 1)
	w := &noFlushWriter{header: http.Header{}}
	reps[0].srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/events", nil))
	if w.status != http.StatusInternalServerError || !strings.Contains(w.body.String(), "registry.unavailable") {
		t.Fatalf("status %d body %s, want 500 registry.unavailable", w.status, w.body.String())
	}
}

// Spec: §7.6 (Store reads) — a stream whose starting point cannot be read is
// refused with 503 registry.unavailable also when the replica's feed is
// already running, and so is a resume whose after event cannot be looked up.
func TestChangeEvents_StartFailuresAreRefused(t *testing.T) {
	t.Parallel()
	f := &faultLog{Store: seedEventsStore(t)}
	reps := newEventReplicas(t, f, 1)
	streamLines(t, reps[0].ts.URL, "bob", "") // the feed runs from here on
	for name, arm := range map[string][3]bool{"head": {true, false, false}, "lookup": {false, false, true}} {
		f.arm(arm[0], arm[1], arm[2])
		status, ch := streamLines(t, reps[0].ts.URL, "bob", "?after="+store.NewChangeEventID())
		if env := <-ch; status != http.StatusServiceUnavailable || env["code"] != "registry.unavailable" {
			t.Errorf("%s failure: status %d body %v, want 503 registry.unavailable", name, status, env)
		}
	}
}

// failingWriter is a streaming ResponseWriter whose body writes fail, as the
// writes to a client that left do.
type failingWriter struct {
	header http.Header
	writes atomic.Int64
}

func (w *failingWriter) Header() http.Header { return w.header }
func (w *failingWriter) WriteHeader(int)     {}
func (w *failingWriter) Flush()              {}
func (w *failingWriter) Write([]byte) (int, error) {
	w.writes.Add(1)
	return 0, errors.New("client gone")
}

// Spec: §7.6 — a stream ends at its first failed write, whether it was
// writing _resync, a backlog event, a live event, or the keepalive.
func TestChangeEvents_StreamEndsAtTheFirstFailedWrite(t *testing.T) {
	t.Parallel()
	reps := newEventReplicas(t, seedEventsStore(t), 1)
	srv := reps[0].srv
	_, anchorCh := streamLines(t, reps[0].ts.URL, "bob", "")
	publishArtifact(srv, pubScope, "anchor")
	anchor := asString(takeLines(t, "anchor", anchorCh, 1)[0]["id"])
	publishArtifact(srv, pubScope, "backlog")
	takeLines(t, "backlog", anchorCh, 1)

	serve := func(name, query string, act func()) {
		t.Helper()
		w := &failingWriter{header: http.Header{}}
		req := httptest.NewRequest(http.MethodGet, "/v1/events"+query, nil)
		req.Header.Set(eventsUserHeader, "bob")
		done := make(chan struct{})
		go func() { defer close(done); srv.Handler().ServeHTTP(w, req) }()
		if act != nil {
			time.Sleep(50 * time.Millisecond)
			act()
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: the stream did not end after its write failed", name)
		}
		if w.writes.Load() != 1 {
			t.Fatalf("%s: %d writes, want the stream to end at the first", name, w.writes.Load())
		}
	}
	serve("_resync", "?after="+store.NewChangeEventID(), nil)
	serve("backlog", "?after="+anchor, nil)
	serve("live", "", func() { publishArtifact(srv, pubScope, "live") })
	serve("heartbeat", "", nil)
}

// Spec: §7.6 (Slow subscribers) — more events than one read of the log holds
// reach both a live stream and a stream that resumes before them, in order.
func TestChangeEvents_MoreEventsThanOnePage(t *testing.T) {
	t.Parallel()
	mem := seedEventsStore(t)
	reps := newEventReplicas(t, mem, 1)
	_, live := streamLines(t, reps[0].ts.URL, "bob", "?type=artifact.published")
	publishArtifact(reps[0].srv, pubScope, "first")
	first := asString(takeLines(t, "first", live, 1)[0]["id"])
	const n = 600
	for i := range n {
		publishArtifact(reps[0].srv, pubScope, "e"+strings.Repeat("x", i%3)+string(rune('0'+i%10)))
	}
	if got := len(takeLines(t, "live", live, n)); got != n {
		t.Fatalf("live stream got %d events, want %d", got, n)
	}
	_, resumed := streamLines(t, reps[0].ts.URL, "bob", "?type=artifact.published&after="+first)
	if got := len(takeLines(t, "resumed", resumed, n)); got != n {
		t.Fatalf("resumed stream got %d events, want %d", got, n)
	}
}

// Spec: §7.6 (Resume) — a stream resumed after an event of its tenant, while
// another tenant's event is the newest the replica's feed read, delivers the
// later events of its tenant and reads the log a bounded number of times. The
// review reproduction of this case read the log about five million times in
// half a second.
func TestChangeEvents_ResumeWithAnotherTenantAtTheHead(t *testing.T) {
	t.Parallel()
	f := &listFaults{Store: seedEventsStore(t)}
	reps := newEventReplicas(t, f, 1)
	_, anchorCh := streamLines(t, reps[0].ts.URL, "bob", "")
	publishArtifact(reps[0].srv, pubScope, "anchor")
	anchor := asString(takeLines(t, "anchor", anchorCh, 1)[0]["id"])
	publishArtifact(reps[0].srv, core.EventScope{TenantID: "B", Layers: []string{"pub-b"}}, "other-tenant")
	time.Sleep(100 * time.Millisecond)
	_, resumed := streamLines(t, reps[0].ts.URL, "bob", "?after="+anchor)
	time.Sleep(50 * time.Millisecond)
	before := f.calls.Load()
	time.Sleep(500 * time.Millisecond)
	// The feed reads every 20ms; a stream that waits reads nothing more.
	if n := f.calls.Load() - before; n > 60 {
		t.Fatalf("%d log reads in 500ms with one resumed stream, want about 25 from the feed", n)
	}
	publishArtifact(reps[0].srv, pubScope, "next")
	if s := summarize(takeLines(t, "resumed", resumed, 1)); s != "artifact.published:next" {
		t.Fatalf("resumed stream got %s, want next", s)
	}
}

// Spec: §7.6 (Slow subscribers) — a stream that fell behind catches up from
// the log and rejoins the feed although another tenant's event is the newest
// the feed read, delivering every event of its tenant once and reading the log
// a bounded number of times.
func TestChangeEvents_LagWithAnotherTenantAtTheHead(t *testing.T) {
	t.Parallel()
	f := &listFaults{Store: seedEventsStore(t)}
	reps := newEventReplicas(t, f, 1)
	srv := reps[0].srv
	srv.SetEventBufferForTesting(1)
	w := &blockingWriter{header: http.Header{}, release: make(chan struct{}), wrote: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/events?type=artifact.published", nil)
	req.Header.Set(eventsUserHeader, "bob")
	done := make(chan struct{})
	go func() { defer close(done); srv.Handler().ServeHTTP(w, req) }()
	time.Sleep(50 * time.Millisecond)
	publishArtifact(srv, pubScope, "t0")
	<-w.wrote
	for _, id := range []string{"t1", "t2", "t3"} {
		publishArtifact(srv, pubScope, id)
	}
	publishArtifact(srv, core.EventScope{TenantID: "B", Layers: []string{"pub-b"}}, "other-tenant")
	time.Sleep(100 * time.Millisecond)
	before := f.calls.Load()
	close(w.release)
	time.Sleep(500 * time.Millisecond)
	if n := f.calls.Load() - before; n > 60 {
		t.Fatalf("%d log reads in 500ms after the lag, want about 25 from the feed", n)
	}
	publishArtifact(srv, pubScope, "t4")
	time.Sleep(100 * time.Millisecond)
	cancel()
	<-done
	var got []string
	for _, line := range strings.Split(strings.TrimSpace(w.body.String()), "\n") {
		var ev map[string]any
		if json.Unmarshal([]byte(line), &ev) == nil && ev["event"] == "artifact.published" {
			got = append(got, asString(ev["data"].(map[string]any)["id"]))
		}
	}
	if strings.Join(got, ",") != "t0,t1,t2,t3,t4" {
		t.Fatalf("lagging stream got %v, want t0 to t4 once each, in order", got)
	}
}

// retentionBetween runs a retention sweep once, right before the first
// tenant-scoped read of the log: a sweep on another replica that commits
// while a stream reads its backlog.
type retentionBetween struct {
	store.Store
	once      sync.Once
	retention time.Duration
}

func (r *retentionBetween) ListChangeEvents(ctx context.Context, tenant string, after int64, limit int) ([]store.ChangeEvent, error) {
	if tenant != "" {
		r.once.Do(func() { _, _ = r.DeleteExpiredChangeEvents(ctx, r.retention) })
	}
	return r.Store.ListChangeEvents(ctx, tenant, after, limit)
}

// Spec: §7.6 (Retention, Resume) — a sweep that deletes an event the resumed
// stream had not read, while the stream reads its backlog, makes the stream
// send _resync rather than skip the event. This is the review's reproduction.
func TestChangeEvents_RetentionDuringTheBacklogRead(t *testing.T) {
	t.Parallel()
	mem := seedEventsStore(t)
	ctx := context.Background()
	rec := func(id string) string {
		ev := store.ChangeEvent{ID: store.NewChangeEventID(), TenantID: "t", Type: "artifact.published",
			Scope: []byte(`{"tenant_id":"t","layers":["pub"]}`), Data: []byte(`{"id":"` + id + `"}`)}
		if _, err := mem.RecordChangeEvent(ctx, ev); err != nil {
			t.Fatal(err)
		}
		return ev.ID
	}
	anchor := rec("anchor")
	rec("expired-unread")
	time.Sleep(400 * time.Millisecond)
	rec("kept")
	r := &retentionBetween{Store: mem, retention: 200 * time.Millisecond}
	reps := newEventReplicas(t, r, 1)
	_, resumed := streamLines(t, reps[0].ts.URL, "bob", "?after="+anchor)
	if got := takeLines(t, "resumed", resumed, 1); got[0]["event"] != "_resync" {
		t.Fatalf("first line after the resume = %s, want _resync for the event retention deleted unread", summarize(got))
	}
}

// Spec: §7.6 (Retention) — when the replica's feed cannot read the log while
// retention deletes events it had not read, an open stream receives _resync
// before the next event once the feed reads again.
func TestChangeEvents_FeedBelowTheFloorResyncsStreams(t *testing.T) {
	t.Parallel()
	f := &listFaults{Store: seedEventsStore(t)}
	reps := newEventReplicas(t, f, 1)
	_, live := streamLines(t, reps[0].ts.URL, "bob", "")
	f.failing.Store(true)
	publishArtifact(reps[0].srv, pubScope, "lost")
	time.Sleep(50 * time.Millisecond)
	if _, err := f.DeleteExpiredChangeEvents(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	f.failing.Store(false)
	time.Sleep(100 * time.Millisecond)
	publishArtifact(reps[0].srv, pubScope, "after")
	got := takeLines(t, "live", live, 2)
	if got[0]["event"] != "_resync" || summarize(got[1:]) != "artifact.published:after" {
		t.Fatalf("live stream got %v, want _resync and then after", got)
	}
}

// Spec: §7.6 (Retention) — a stream whose tenant is quiet moves its position
// with the feed at each keepalive, so a sweep of another tenant's events does
// not send it _resync when it later falls behind.
func TestChangeEvents_QuietStreamFollowsTheFeed(t *testing.T) {
	t.Parallel()
	mem := seedEventsStore(t)
	reps := newEventReplicas(t, mem, 1)
	srv := reps[0].srv
	srv.SetEventBufferForTesting(1)
	w := &blockingWriter{header: http.Header{}, release: make(chan struct{}), wrote: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/events", nil)
	req.Header.Set(eventsUserHeader, "bob")
	done := make(chan struct{})
	go func() { defer close(done); srv.Handler().ServeHTTP(w, req) }()
	time.Sleep(10 * time.Millisecond)
	publishArtifact(srv, core.EventScope{TenantID: "B", Layers: []string{"pub-b"}}, "other-tenant")
	<-w.wrote // the first keepalive moved the position and now blocks
	if _, err := mem.DeleteExpiredChangeEvents(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"own-1", "own-2", "own-3"} {
		publishArtifact(srv, pubScope, id)
	}
	time.Sleep(100 * time.Millisecond)
	close(w.release)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		w.mu.Lock()
		ok := strings.Contains(w.body.String(), "own-3")
		w.mu.Unlock()
		if ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	body := w.body.String()
	if strings.Contains(body, "_resync") || !strings.Contains(body, "own-1") || !strings.Contains(body, "own-3") {
		t.Fatalf("quiet stream wrote %s, want own-1 to own-3 and no _resync", body)
	}
}

// Spec: §7.6 (Stop) — EndEventStreams ends every open stream, including one
// that waits on a failing read of the log, and refuses a stream request from
// then on with 503 registry.unavailable.
func TestChangeEvents_EndEventStreams(t *testing.T) {
	t.Parallel()
	f := &listFaults{Store: seedEventsStore(t)}
	reps := newEventReplicas(t, f, 1)
	_, anchorCh := streamLines(t, reps[0].ts.URL, "bob", "")
	publishArtifact(reps[0].srv, pubScope, "anchor")
	anchor := asString(takeLines(t, "anchor", anchorCh, 1)[0]["id"])
	publishArtifact(reps[0].srv, pubScope, "unread")
	takeLines(t, "unread", anchorCh, 1)
	f.failing.Store(true)
	_, waiting := streamLines(t, reps[0].ts.URL, "bob", "?after="+anchor)
	time.Sleep(50 * time.Millisecond)
	reps[0].srv.EndEventStreams()
	reps[0].srv.EndEventStreams()
	for name, ch := range map[string]<-chan map[string]any{"live": anchorCh, "waiting": waiting} {
		select {
		case ev, ok := <-ch:
			if ok {
				t.Fatalf("%s stream delivered %v after the stop, want it to end", name, ev)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s stream did not end after the stop", name)
		}
	}
	status, ch := streamLines(t, reps[0].ts.URL, "bob", "")
	if env := <-ch; status != http.StatusServiceUnavailable || env["code"] != "registry.unavailable" {
		t.Fatalf("stream request after the stop = %d %v, want 503 registry.unavailable", status, env)
	}
}

// Spec: §7.6 (Stop), §13.12 (Shutdown) — a resumed stream that is writing a
// line of a multi-page backlog when the registry stops ends after that line.
// This is the review's reproduction, which delivered all 700 lines.
func TestChangeEvents_StopDuringBacklogEndsAfterTheLine(t *testing.T) {
	t.Parallel()
	reps := newEventReplicas(t, seedEventsStore(t), 1)
	srv := reps[0].srv
	_, anchorCh := streamLines(t, reps[0].ts.URL, "bob", "")
	publishArtifact(srv, pubScope, "anchor")
	anchor := asString(takeLines(t, "anchor", anchorCh, 1)[0]["id"])
	const n = 700
	for i := range n {
		publishArtifact(srv, pubScope, fmt.Sprintf("b%d", i))
	}
	w := &blockingWriter{header: http.Header{}, release: make(chan struct{}), wrote: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/events?after="+anchor, nil)
	req.Header.Set(eventsUserHeader, "bob")
	done := make(chan struct{})
	go func() { defer close(done); srv.Handler().ServeHTTP(w, req) }()
	<-w.wrote
	srv.EndEventStreams()
	close(w.release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream did not end after the stop")
	}
	w.mu.Lock()
	got := strings.Count(w.body.String(), `"artifact.published"`)
	w.mu.Unlock()
	if got > 1 {
		t.Fatalf("the stream wrote %d backlog lines after the stop arrived mid-write, want at most the line it was writing", got)
	}
}

// Spec: §7.6 (Stop), §13.12 (Shutdown) — a stream whose write is blocked on a
// client that stopped reading ends at the stop, rather than at the shutdown
// deadline, because the stop sets a past write deadline.
func TestChangeEvents_StopEndsAStreamBlockedOnItsClient(t *testing.T) {
	t.Parallel()
	reps := newEventReplicas(t, seedEventsStore(t), 1)
	srv := reps[0].srv
	ended := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.Handler().ServeHTTP(w, r)
		if r.URL.Path == "/v1/events" {
			close(ended)
		}
	}))
	t.Cleanup(ts.Close)
	conn, err := net.Dial("tcp", strings.TrimPrefix(ts.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := fmt.Fprintf(conn, "GET /v1/events HTTP/1.1\r\nHost: registry\r\n%s: bob\r\n\r\n", eventsUserHeader); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	// The client reads nothing; events of 64 KiB each fill the socket
	// buffers until the stream's write blocks.
	big := strings.Repeat("x", 64<<10)
	for i := range 300 {
		srv.PublishEvent(context.Background(), pubScope, "artifact.published", map[string]any{"id": fmt.Sprint(i), "pad": big})
	}
	time.Sleep(300 * time.Millisecond)
	select {
	case <-ended:
		t.Fatal("the stream ended before the stop; its client never read")
	default:
	}
	srv.EndEventStreams()
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		t.Fatal("a stream blocked on its client did not end at the stop")
	}
}

// Spec: §7.6 (Stop), §13.12 (Shutdown) — a stream whose visibility read of an
// event hangs ends at the stop, because the stop ends the stream's context,
// which the read runs under.
func TestChangeEvents_StopCutsAHangingVisibilityRead(t *testing.T) {
	t.Parallel()
	srv, ts, cs := newEventsRegistry(t, withEventsIdentities())
	cs.armed.Store(true)
	t.Cleanup(func() { close(cs.release) })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/v1/events", nil)
	req.Header.Set(eventsUserHeader, "alice")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	ended := make(chan struct{})
	go func() { defer close(ended); _, _ = io.Copy(io.Discard, resp.Body) }()
	before := cs.reads.Load()
	publishArtifact(srv, engScope, "held")
	for deadline := time.Now().Add(2 * time.Second); cs.reads.Load() == before; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the delivery never read the layer visibility")
		}
	}
	srv.EndEventStreams()
	select {
	case <-ended:
	case <-time.After(2 * time.Second):
		t.Fatal("a stream inside a hanging visibility read did not end at the stop")
	}
}

// hangingLog makes ListChangeEvents block, ignoring its context, while armed,
// as a read that lib/pq holds on an unresponsive Postgres does.
type hangingLog struct {
	store.Store
	armed   atomic.Bool
	entered chan struct{}
	once    sync.Once
	release chan struct{}
}

func (h *hangingLog) ListChangeEvents(ctx context.Context, tenant string, after int64, limit int) ([]store.ChangeEvent, error) {
	if h.armed.Load() {
		h.once.Do(func() { close(h.entered) })
		<-h.release
	}
	return h.Store.ListChangeEvents(ctx, tenant, after, limit)
}

// Spec: §7.6 (Stop), §13.12 (Shutdown) — the stop returns at once although
// the feed is blocked in a read that ignores its cancellation, and the feed's
// exit is reported once the read returns, so the shutdown can wait for it
// within its deadline.
func TestChangeEvents_StopDoesNotWaitForABlockedFeed(t *testing.T) {
	t.Parallel()
	h := &hangingLog{Store: seedEventsStore(t), entered: make(chan struct{}), release: make(chan struct{})}
	reps := newEventReplicas(t, h, 1)
	if done := reps[0].srv.EventFeedExited(); done == nil {
		t.Fatal("no feed channel before any stream")
	} else {
		select {
		case <-done:
		default:
			t.Fatal("the feed channel is open although no feed ran")
		}
	}
	_, live := streamLines(t, reps[0].ts.URL, "bob", "")
	h.armed.Store(true)
	publishArtifact(reps[0].srv, pubScope, "x")
	select {
	case <-h.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the feed never read the log")
	}
	start := time.Now()
	reps[0].srv.EndEventStreams()
	if took := time.Since(start); took > 100*time.Millisecond {
		t.Fatalf("the stop took %v with the feed blocked, want it to return at once", took)
	}
	exited := reps[0].srv.EventFeedExited()
	select {
	case <-exited:
		t.Fatal("the feed reported its exit while its read was still blocked")
	default:
	}
	for range live {
	}
	close(h.release)
	select {
	case <-exited:
	case <-time.After(2 * time.Second):
		t.Fatal("the feed did not exit after its read returned")
	}
}

// Spec: §7.6 (Stop) — a subscription that races the stop does not start the
// feed again, and its request is refused with 503.
func TestChangeEvents_SubscribeAfterTheStopStartsNoFeed(t *testing.T) {
	t.Parallel()
	f := &listFaults{Store: seedEventsStore(t)}
	reps := newEventReplicas(t, f, 1)
	reps[0].srv.EndEventStreams()
	status, ch := streamLines(t, reps[0].ts.URL, "bob", "")
	if env := <-ch; status != http.StatusServiceUnavailable || env["code"] != "registry.unavailable" {
		t.Fatalf("stream after the stop = %d %v", status, env)
	}
	time.Sleep(100 * time.Millisecond)
	if n := f.calls.Load(); n != 0 {
		t.Fatalf("the feed read the log %d times after the stop", n)
	}
}
