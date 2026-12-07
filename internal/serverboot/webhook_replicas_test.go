package serverboot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/webhook"
)

// replicaSink records each delivery's ID and body.
type replicaSink struct {
	srv    *httptest.Server
	mu     sync.Mutex
	ids    []string
	bodies []string
}

func newReplicaSink(t *testing.T) *replicaSink {
	t.Helper()
	s := &replicaSink{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.ids = append(s.ids, r.Header.Get("X-Podium-Delivery-Id"))
		s.bodies = append(s.bodies, string(b))
		s.mu.Unlock()
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *replicaSink) snapshot() ([]string, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.ids...), append([]string(nil), s.bodies...)
}

// replica is one registry process of the test: its own store handle, server,
// and worker, over the metadata store every replica shares.
type replica struct {
	tenant string
	st     store.Store
	srv    *server.Server
	worker *webhook.Worker
	ts     *httptest.Server
}

// finishFails is a store whose delivery outcomes never land, as on a
// replica that ends after a receiver accepted a delivery and before it
// removed the record.
type finishFails struct{ store.Store }

func (finishFails) FinishWebhookDelivery(context.Context, store.WebhookDelivery, *store.WebhookOutcome) (bool, error) {
	return false, errors.New("the replica ended")
}

func newReplica(t *testing.T, st store.Store, tenant string, client *http.Client) *replica {
	t.Helper()
	worker := &webhook.Worker{Store: st, HTTPClient: client, AttemptTimeout: 100 * time.Millisecond,
		Go: func(_ string, fn func()) bool { fn(); return true }}
	srv := server.New(core.New(st, tenant, nil), server.WithWebhooks(worker),
		server.WithIdentityResolver(func(r *http.Request) layer.Identity {
			sub := r.Header.Get("X-Test-User")
			return layer.Identity{Sub: sub, IsAuthenticated: sub != ""}
		}))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &replica{tenant: tenant, st: st, srv: srv, worker: worker, ts: ts}
}

func (r *replica) call(t *testing.T, method, path, body string) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, r.ts.URL+path, bytes.NewBufferString(body))
	req.Header.Set("X-Test-User", "alice")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

func (r *replica) configChanged(layerID string) {
	r.srv.PublishEvent(context.Background(), core.EventScope{TenantID: r.tenant, Layers: []string{layerID}},
		"layer.config_changed", map[string]any{"layer": layerID, "action": "update"})
}

// Spec: §7.3.2 (Receiver storage, Event records, Expansion, Delivery,
// Delivery guarantee, Per-receiver debounce window) — two registry processes
// over one metadata store list and update the same receivers, deliver each
// other's events, finish the deliveries of a process that ended, and close
// a debounce window holding both processes' events once. It runs on SQLite,
// and on Postgres when PODIUM_POSTGRES_DSN names a database the test may
// write.
func TestWebhookReplicas_ShareReceiversAndDeliveries(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "podium.db")
		runWebhookReplicas(t, "default", func() store.Store {
			st, err := store.OpenSQLite(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = st.Close() })
			return st
		})
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("PODIUM_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("PODIUM_POSTGRES_DSN is not set")
		}
		tenant := orgIDForName(fmt.Sprintf("hooks-%d", time.Now().UnixNano()))
		runWebhookReplicas(t, tenant, func() store.Store {
			st, err := store.OpenPostgres(dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = st.Close() })
			return st
		})
	})
}

func runWebhookReplicas(t *testing.T, tenant string, open func() store.Store) {
	ctx := context.Background()
	stA, stB := open(), open()
	if err := stA.CreateTenant(ctx, store.Tenant{ID: tenant, Name: tenant, Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := stA.GrantAdmin(ctx, store.AdminGrant{UserID: "alice", OrgID: tenant}); err != nil {
		t.Fatal(err)
	}
	sink := newReplicaSink(t)
	a := newReplica(t, stA, tenant, sink.srv.Client())
	b := newReplica(t, stB, tenant, sink.srv.Client())

	// A receiver created through A is listed through B.
	code, out := a.call(t, http.MethodPost, "/v1/webhooks", `{"url":"`+sink.srv.URL+`","secret":"s","event_filter":["layer.config_changed"]}`)
	if code != http.StatusCreated {
		t.Fatalf("create through A: %d %s", code, out)
	}
	var created struct{ ID string }
	_ = json.Unmarshal(out, &created)
	code, out = b.call(t, http.MethodGet, "/v1/webhooks", "")
	if code != http.StatusOK || !bytes.Contains(out, []byte(created.ID)) {
		t.Fatalf("list through B: %d %s", code, out)
	}

	// A disable made through B governs the next event A publishes.
	if code, out := b.call(t, http.MethodPut, "/v1/webhooks/"+created.ID, `{"disabled":true}`); code != http.StatusOK {
		t.Fatalf("disable through B: %d %s", code, out)
	}
	a.configChanged("off")
	b.worker.Pass(ctx)
	if ids, _ := sink.snapshot(); len(ids) != 0 {
		t.Fatalf("deliveries to a disabled receiver: %v", ids)
	}
	if code, out := a.call(t, http.MethodPut, "/v1/webhooks/"+created.ID, `{"disabled":false}`); code != http.StatusOK {
		t.Fatalf("re-enable through A: %d %s", code, out)
	}

	// A records an event and runs no dispatcher, as a process that ended
	// after its change committed; B expands and delivers it once.
	a.configChanged("before-expansion")
	b.worker.Pass(ctx)
	ids, bodies := sink.snapshot()
	if len(ids) != 1 || !bytes.Contains([]byte(bodies[0]), []byte("before-expansion")) {
		t.Fatalf("deliveries after B's pass = %v %v, want A's event once", ids, bodies)
	}

	// A's attempt reaches the receiver, and A ends before it removes the
	// record; B sends the record again, with the same ID and body, once
	// A's claim lapses, and records one success.
	dying := &webhook.Worker{Store: finishFails{stA}, HTTPClient: sink.srv.Client(), AttemptTimeout: 100 * time.Millisecond,
		Go: func(_ string, fn func()) bool { fn(); return true }}
	a.configChanged("accepted-then-ended")
	dying.Pass(ctx)
	b.worker.Pass(ctx)
	if ids, _ := sink.snapshot(); len(ids) != 2 {
		t.Fatalf("B attempted a record A's claim still held: %v", ids)
	}
	time.Sleep(250 * time.Millisecond)
	b.worker.Pass(ctx)
	ids, bodies = sink.snapshot()
	if len(ids) != 3 || ids[1] != ids[2] || bodies[1] != bodies[2] {
		t.Fatalf("redelivery: ids %v, want the second and third equal", ids)
	}
	rec, err := stB.GetWebhookReceiver(ctx, tenant, created.ID)
	if err != nil || rec.FailureCount != 0 || rec.LastDelivery.IsZero() {
		t.Fatalf("receiver after the redelivery = %+v (%v)", rec, err)
	}

	// An ingest event's record, whose debounce key joins the layer and the
	// artifact ID, is stored and delivered on both stores.
	if err := stA.CreateWebhookReceiver(ctx, store.WebhookReceiver{TenantID: tenant, ID: "published", URL: sink.srv.URL, Secret: "s",
		EventFilter: []string{"artifact.published"}}); err != nil {
		t.Fatal(err)
	}
	ev, ok := a.srv.WebhookEvent(ctx, core.EventScope{TenantID: tenant, Layers: []string{"team"}}, "artifact.published",
		map[string]any{"id": "finance/ap/run", "layer": "team", "version": "1.0.0"})
	if !ok {
		t.Fatal("WebhookEvent declined the event")
	}
	if err := stA.RecordWebhookEvents(ctx, ev); err != nil {
		t.Fatalf("record an artifact event: %v", err)
	}
	b.worker.Pass(ctx)
	if ids, bodies := sink.snapshot(); len(ids) != 4 || !bytes.Contains([]byte(bodies[3]), []byte("finance/ap/run")) {
		t.Fatalf("artifact event deliveries = %v", ids)
	}

	// A debounced receiver's window holds the events both replicas
	// recorded and closes once, through either replica.
	window := 300 * time.Millisecond
	if err := stA.CreateWebhookReceiver(ctx, store.WebhookReceiver{TenantID: tenant, ID: "ci", URL: sink.srv.URL, Secret: "s",
		EventFilter: []string{"layer.config_changed"}, Debounce: window}); err != nil {
		t.Fatal(err)
	}
	a.configChanged("from-a")
	b.configChanged("from-b")
	a.worker.Pass(ctx)
	b.worker.Pass(ctx)
	before, _ := sink.snapshot()
	time.Sleep(window + 50*time.Millisecond)
	a.worker.Pass(ctx)
	b.worker.Pass(ctx)
	_, bodies = sink.snapshot()
	batches := 0
	for _, body := range bodies[len(before):] {
		var env struct {
			Event string
			Count int
		}
		_ = json.Unmarshal([]byte(body), &env)
		if env.Event == "batch" {
			batches++
			// layer.config_changed keys on the empty string, so the
			// window coalesces the two events.
			if env.Count != 1 {
				t.Errorf("batch count = %d, want 1", env.Count)
			}
		}
	}
	if batches != 1 {
		t.Fatalf("batches after the close = %d, want 1: %v", batches, bodies[len(before):])
	}
}
