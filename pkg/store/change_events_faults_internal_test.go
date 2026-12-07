package store

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// openChangeEventSQLite opens a SQLite store holding one event of tenant t
// whose actor names alice.
func openChangeEventSQLite(t *testing.T) *SQLite {
	t.Helper()
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ev := ChangeEvent{ID: NewChangeEventID(), TenantID: "t", Type: "x", Actor: json.RawMessage(`{"email":"alice"}`)}
	if _, err := s.RecordChangeEvent(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	return s
}

// errorsByName renders which named errors are nil, in name order, so a case
// asserts all of them at once.
func errorsByName(names []string, errs map[string]error) string {
	out := ""
	for _, n := range names {
		out += fmt.Sprintf("%s=%v ", n, errs[n] != nil)
	}
	return out
}

// Spec: §7.6 (Store reads) — every change-event log operation reports a store
// failure as an error, which the stream turns into a refusal or a retry,
// rather than returning an empty log that would read as no events.
func TestChangeEventLog_StoreFailuresAreErrors(t *testing.T) {
	t.Parallel()
	s := openChangeEventSQLite(t)
	ctx := context.Background()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	ev := ChangeEvent{ID: NewChangeEventID(), TenantID: "t", Type: "x", RecordedAt: time.Now()}
	_, recErr := s.RecordChangeEvent(ctx, ev)
	_, _, boundsErr := s.ChangeEventBounds(ctx)
	_, _, lookErr := s.LookupChangeEvent(ctx, "t", ev.ID)
	_, listErr := s.ListChangeEvents(ctx, "", 0, 0)
	_, tenantErr := s.ListChangeEvents(ctx, "t", 0, 0)
	_, delErr := s.DeleteExpiredChangeEvents(ctx, 0)
	_, redErr := s.RedactChangeEventActors(ctx, "t", []string{"alice"}, "x")
	names := []string{"record", "bounds", "lookup", "list", "list-tenant", "delete", "redact"}
	got := errorsByName(names, map[string]error{"record": recErr, "bounds": boundsErr, "lookup": lookErr, "list": listErr,
		"list-tenant": tenantErr, "delete": delErr, "redact": redErr})
	if got != "record=true bounds=true lookup=true list=true list-tenant=true delete=true redact=true " {
		t.Fatalf("errors on a closed store: %s", got)
	}
}

// Spec: §7.6 (Retention), §8.5 — a statement that fails inside the sweep's or
// the redaction's transaction fails the operation and leaves the log as it
// was: the expired event stays, and the actor keeps its value.
func TestChangeEventLog_FailedStatementsLeaveTheLog(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cases := map[string]string{
		"delete": `CREATE TRIGGER fail_delete BEFORE DELETE ON change_events BEGIN SELECT RAISE(FAIL, 'refused'); END`,
		"floor":  `CREATE TRIGGER fail_floor BEFORE INSERT ON change_event_floor BEGIN SELECT RAISE(FAIL, 'refused'); END`,
		"cutoff": `ALTER TABLE change_events RENAME TO change_events_moved`,
	}
	for name, ddl := range cases {
		s := openChangeEventSQLite(t)
		if _, err := s.db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
		if _, err := s.DeleteExpiredChangeEvents(ctx, 0); err == nil {
			t.Errorf("%s: the sweep succeeded although a statement failed", name)
		}
	}
	s := openChangeEventSQLite(t)
	if _, err := s.db.Exec(`CREATE TRIGGER fail_update BEFORE UPDATE ON change_events BEGIN SELECT RAISE(FAIL, 'refused'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RedactChangeEventActors(ctx, "t", []string{"alice"}, "x"); err == nil {
		t.Fatal("the redaction succeeded although its update failed")
	}
	evs, err := s.ListChangeEvents(ctx, "t", 0, 0)
	if err != nil || len(evs) != 1 || string(evs[0].Actor) != `{"email":"alice"}` {
		t.Fatalf("log after the failed redaction = %+v, %v", evs, err)
	}
}

// Spec: §7.6 (Store reads) — a stored time that does not decode fails the read
// rather than returning an event with a zero time, and an actor that does not
// decode stops the redaction with an error rather than skipping the event.
func TestChangeEventLog_UndecodableRowsAreErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openChangeEventSQLite(t)
	if _, err := s.db.Exec(`UPDATE change_events SET recorded_at = 'yesterday'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListChangeEvents(ctx, "", 0, 0); err == nil {
		t.Fatal("a row with an undecodable time was listed")
	}
	if _, _, err := redactActor(json.RawMessage(`not json`), []string{"alice"}, "x"); err == nil {
		t.Fatal("redactActor accepted an undecodable actor")
	}
	m := NewMemory()
	if _, err := m.RecordChangeEvent(ctx, ChangeEvent{ID: NewChangeEventID(), TenantID: "t", Type: "x", Actor: json.RawMessage(`[`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RedactChangeEventActors(ctx, "t", []string{"alice"}, "x"); err == nil {
		t.Fatal("memory redaction accepted an undecodable actor")
	}
	q := openChangeEventSQLite(t)
	if _, err := q.RecordChangeEvent(ctx, ChangeEvent{ID: NewChangeEventID(), TenantID: "t", Type: "x", Actor: json.RawMessage(`[`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.RedactChangeEventActors(ctx, "t", []string{"alice"}, "x"); err == nil {
		t.Fatal("SQL redaction accepted an undecodable actor")
	}
}

// Spec: §7.6 (Retention) — the sweep deletes a prefix of the log in store
// order: an event recorded after the cutoff goes with the expired event the
// store recorded after it, so a retained event implies every later one is
// retained. The SQLite store reads the process clock; the stored times are
// set directly to stand for events the store recorded at those times.
func TestChangeEventLog_SweepDeletesAPrefix(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openChangeEventSQLite(t)
	for range 2 {
		if _, err := s.RecordChangeEvent(ctx, ChangeEvent{ID: NewChangeEventID(), TenantID: "t", Type: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	at := func(seq int, d time.Duration) {
		if _, err := s.db.Exec(`UPDATE change_events SET recorded_at = ? WHERE seq = ?`, time.Now().Add(d).UTC().Format(changeEventTime), seq); err != nil {
			t.Fatal(err)
		}
	}
	at(1, -10*time.Minute)
	at(2, -2*time.Hour)
	at(3, -10*time.Minute)
	n, err := s.DeleteExpiredChangeEvents(ctx, time.Hour)
	_, floor, berr := s.ChangeEventBounds(ctx)
	left, lerr := s.ListChangeEvents(ctx, "", 0, 0)
	if err != nil || berr != nil || lerr != nil || n != 2 || floor != 2 || len(left) != 1 || left[0].Seq != 3 {
		t.Fatalf("sweep: n=%d floor=%d left=%+v errs=%v %v %v, want 2 deleted, floor 2, and seq 3 kept", n, floor, left, err, berr, lerr)
	}

	m := NewMemory()
	for range 3 {
		if _, err := m.RecordChangeEvent(ctx, ChangeEvent{ID: NewChangeEventID(), TenantID: "t", Type: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	m.changeEvents.events[1].RecordedAt = time.Now().Add(-2 * time.Hour)
	if n, err := m.DeleteExpiredChangeEvents(ctx, time.Hour); err != nil || n != 2 {
		t.Fatalf("memory sweep deleted %d, %v; want the prefix of 2", n, err)
	}
}
