package server

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §7.6 — a logged event whose actor, payload, or scope does not decode
// gets no audience, so every subscriber's delivery withholds it, as an event
// the registry cannot evaluate is withheld.
func TestDecodeChangeEvent_WithholdsAnUndecodableRecord(t *testing.T) {
	t.Parallel()
	srv := New(core.New(store.NewMemory(), "t", nil))
	good := store.ChangeEvent{ID: store.NewChangeEventID(), TenantID: "t", Type: "x", RecordedAt: time.Now(),
		Actor: json.RawMessage(`{}`), Data: json.RawMessage(`{"n":12345678901234567890}`), Scope: json.RawMessage(`{"tenant_id":"t","layers":["l"]}`)}
	ev := srv.decodeChangeEvent(good)
	if ev.audience == nil || ev.Data["n"].(json.Number).String() != "12345678901234567890" {
		t.Fatalf("good record = %+v, want an audience and the payload number kept digit for digit", ev)
	}
	for name, mutate := range map[string]func(*store.ChangeEvent){
		"actor": func(e *store.ChangeEvent) { e.Actor = json.RawMessage(`[`) },
		"data":  func(e *store.ChangeEvent) { e.Data = json.RawMessage(`"text"`) },
		"scope": func(e *store.ChangeEvent) { e.Scope = json.RawMessage(`{"layers":7}`) },
	} {
		rec := good
		mutate(&rec)
		ev := srv.decodeChangeEvent(rec)
		if _, ok := srv.deliverable(context.Background(), ev, layer.Identity{IsPublic: true}, "t"); ok || ev.audience != nil {
			t.Errorf("%s: an undecodable record was delivered", name)
		}
	}
}

// Spec: §7.6 — a payload that does not encode is not recorded, so no
// subscriber receives the event.
func TestPublishEvent_UnencodablePayloadIsNotRecorded(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	srv := New(core.New(st, "t", nil))
	srv.PublishEvent(context.Background(), core.EventScope{TenantID: "t", Layers: []string{"l"}}, "x", map[string]any{"f": func() {}})
	if evs, _ := st.ListChangeEvents(context.Background(), "", 0, 0); len(evs) != 0 {
		t.Fatalf("log holds %d events, want none for an unencodable payload", len(evs))
	}
}

// Spec: §7.6 — the bus's notify leaves one pending signal, so a burst of
// records costs one read of the log.
func TestNotify_KeepsOnePendingSignal(t *testing.T) {
	t.Parallel()
	ch := make(chan struct{}, 1)
	notify(ch)
	notify(ch)
	if len(ch) != 1 {
		t.Fatalf("pending signals = %d, want 1", len(ch))
	}
}
