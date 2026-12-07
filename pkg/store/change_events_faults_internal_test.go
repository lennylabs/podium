package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

// Spec: §7.6 (Store reads) — every change-event log operation reports a store
// failure as an error, which the stream turns into a refusal or a retry,
// rather than returning an empty log that would read as no events.
func TestChangeEventLog_StoreFailuresAreErrors(t *testing.T) {
	t.Parallel()
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ev := ChangeEvent{ID: NewChangeEventID(), TenantID: "t", Type: "x", RecordedAt: time.Now(), Actor: json.RawMessage(`{"email":"alice"}`)}
	if _, err := s.RecordChangeEvent(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	ev.ID = NewChangeEventID()
	_, recErr := s.RecordChangeEvent(ctx, ev)
	_, headErr := s.ChangeEventHead(ctx)
	_, _, lookErr := s.LookupChangeEvent(ctx, "t", ev.ID)
	_, listErr := s.ListChangeEvents(ctx, "", 0, 0)
	_, tenantErr := s.ListChangeEvents(ctx, "t", 0, 0)
	_, floorErr := s.ChangeEventFloor(ctx)
	_, delErr := s.DeleteChangeEventsBefore(ctx, time.Now())
	_, redErr := s.RedactChangeEventActors(ctx, "t", "alice", "x")
	for name, err := range map[string]error{
		"record": recErr, "head": headErr, "lookup": lookErr, "list": listErr, "list tenant": tenantErr,
		"floor": floorErr, "delete": delErr, "redact": redErr,
	} {
		if err == nil {
			t.Errorf("%s on a closed store returned no error", name)
		}
	}
}

// Spec: §8.5 — an actor that does not decode stops the redaction with an
// error rather than skipping the event.
func TestChangeEventLog_RedactRefusesAnUndecodableActor(t *testing.T) {
	t.Parallel()
	if _, _, err := redactActor(json.RawMessage(`not json`), "alice", "x"); err == nil {
		t.Fatal("redactActor accepted an undecodable actor")
	}
	m := NewMemory()
	ctx := context.Background()
	if _, err := m.RecordChangeEvent(ctx, ChangeEvent{ID: NewChangeEventID(), TenantID: "t", Type: "x", Actor: json.RawMessage(`[`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RedactChangeEventActors(ctx, "t", "alice", "x"); err == nil {
		t.Fatal("memory redaction accepted an undecodable actor")
	}
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if _, err := s.RecordChangeEvent(ctx, ChangeEvent{ID: NewChangeEventID(), TenantID: "t", Type: "x", Actor: json.RawMessage(`[`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RedactChangeEventActors(ctx, "t", "alice", "x"); err == nil {
		t.Fatal("SQL redaction accepted an undecodable actor")
	}
}
