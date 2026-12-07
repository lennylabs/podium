package sync

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	gosync "sync"
	"testing"
	"time"
)

// scriptedEvents serves /v1/events from a list of scripts, one per
// connection: each script's lines are written, then the connection either
// closes or, for the last script, stays open until the client leaves. It
// records the query of each connection.
type scriptedEvents struct {
	mu      gosync.Mutex
	scripts [][]string
	queries []string
	// gate, when set, holds the second connection's lines until it closes.
	gate chan struct{}
}

func (s *scriptedEvents) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	n := len(s.queries)
	s.queries = append(s.queries, r.URL.RawQuery)
	var lines []string
	if n < len(s.scripts) {
		lines = s.scripts[n]
	}
	last := n >= len(s.scripts)-1
	gate := s.gate
	s.mu.Unlock()
	if n == 1 && gate != nil {
		<-gate
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	for _, l := range lines {
		_, _ = fmt.Fprintln(w, l)
	}
	w.(http.Flusher).Flush()
	if last {
		<-r.Context().Done()
	}
}

func (s *scriptedEvents) query(i int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i >= len(s.queries) {
		return ""
	}
	return s.queries[i]
}

// waitConnections waits until n connections have been opened.
func (s *scriptedEvents) waitConnections(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		got := len(s.queries)
		s.mu.Unlock()
		if got >= n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("fewer than %d connections within 2s", n)
}

// drain empties a pending trigger.
func drain(trigger <-chan struct{}) {
	select {
	case <-trigger:
	default:
	}
}

// waitTrigger fails unless trigger fires within two seconds.
func waitTrigger(t *testing.T, trigger <-chan struct{}, why string) {
	t.Helper()
	select {
	case <-trigger:
	case <-time.After(2 * time.Second):
		t.Fatalf("no rerun for %s", why)
	}
}

// noTrigger fails when trigger fires within d.
func noTrigger(t *testing.T, trigger <-chan struct{}, d time.Duration, why string) {
	t.Helper()
	select {
	case <-trigger:
		t.Fatalf("unexpected rerun: %s", why)
	case <-time.After(d):
	}
}

const (
	resumeIDOne = "0123456789abcdef0123456789abcdef"
	resumeIDTwo = "fedcba9876543210fedcba9876543210"
)

// Spec: §7.5.4, §7.6 (Resume) — the watcher reopens a dropped subscription
// with after set to the id of the last event it received, so a reconnect that
// reaches another replica misses no retained event, and it re-resolves when
// the reopened stream sends _resync. A heartbeat triggers nothing. On the base
// the reconnect carried no cursor.
func TestWatch_ServerSource_ReconnectResumesAfterLastEvent(t *testing.T) {
	t.Parallel()
	ev := &scriptedEvents{scripts: [][]string{
		{`{"event":"_heartbeat"}`, `{"event":"artifact.published","id":"` + resumeIDOne + `"}`, `{"event":"layer.config_changed","id":"` + resumeIDTwo + `"}`},
		{`{"event":"_resync"}`},
	}, gate: make(chan struct{})}
	srv := httptest.NewServer(ev)
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	trigger := make(chan struct{}, 1)
	go streamServerEvents(ctx, srv.URL, nil, "", "", trigger)

	waitTrigger(t, trigger, "the events of the first connection")
	ev.waitConnections(t, 2)
	drain(trigger)
	close(ev.gate)
	waitTrigger(t, trigger, "the _resync of the reopened stream")
	noTrigger(t, trigger, 200*time.Millisecond, "nothing else was sent")
	if q := ev.query(0); q != "type=artifact.published&type=artifact.deprecated&type=layer.config_changed" {
		t.Fatalf("first query = %q, want no after", q)
	}
	if q := ev.query(1); q != "type=artifact.published&type=artifact.deprecated&type=layer.config_changed&after="+resumeIDTwo {
		t.Fatalf("reconnect query = %q, want after the last id received", q)
	}
}

// Spec: §7.5.4 — a reconnect before any event arrived has no id to resume
// after, so the watcher re-resolves once after the reopened stream opens.
func TestWatch_ServerSource_ReconnectWithoutEventReruns(t *testing.T) {
	t.Parallel()
	ev := &scriptedEvents{scripts: [][]string{{`{"event":"_heartbeat"}`}, {}}}
	srv := httptest.NewServer(ev)
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	trigger := make(chan struct{}, 1)
	go streamServerEvents(ctx, srv.URL, nil, "", "", trigger)

	waitTrigger(t, trigger, "the reopened stream with no id to resume after")
	noTrigger(t, trigger, 200*time.Millisecond, "the first connection carried only a heartbeat")
	if q := ev.query(1); q != "type=artifact.published&type=artifact.deprecated&type=layer.config_changed" {
		t.Fatalf("reconnect query = %q, want no after", q)
	}
}

// Spec: §7.5.4 — a burst of events while a rerun is pending costs one rerun,
// and a subscription URL that cannot form a request opens nothing.
func TestWatch_ServerSource_TriggerCoalescesAndBadURLOpensNothing(t *testing.T) {
	t.Parallel()
	trigger := make(chan struct{}, 1)
	sub := &serverSubscription{url: "http://registry.invalid/\x7f", trigger: trigger}
	sub.fire()
	sub.fire()
	if len(trigger) != 1 {
		t.Fatalf("pending reruns = %d, want 1", len(trigger))
	}
	<-trigger
	sub.read(context.Background(), http.DefaultClient, true)
	if len(trigger) != 0 {
		t.Fatal("a subscription that formed no request triggered a rerun")
	}
}
