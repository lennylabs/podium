package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// ChangeEventSuite runs the §7.6 change-event log cases.
func ChangeEventSuite(t *testing.T, factory Factory) {
	t.Helper()
	t.Run("ChangeEventsOrderAndLookup", func(t *testing.T) { changeEventsOrderAndLookup(t, factory(t)) })
	t.Run("ChangeEventsInvalid", func(t *testing.T) { changeEventsInvalid(t, factory(t)) })
	t.Run("ChangeEventsRetention", func(t *testing.T) { changeEventsRetention(t, factory(t)) })
	t.Run("ChangeEventsRedact", func(t *testing.T) { changeEventsRedact(t, factory(t)) })
	t.Run("ChangeEventsConcurrentRecord", func(t *testing.T) { changeEventsConcurrentRecord(t, factory(t)) })
}

var changeEventBase = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

func changeEvent(tenant, typ string, at time.Time, actor string) store.ChangeEvent {
	return store.ChangeEvent{
		ID: store.NewChangeEventID(), TenantID: tenant, Type: typ, TraceID: "trace-" + typ,
		RecordedAt: at, Actor: json.RawMessage(actor),
		Data: json.RawMessage(`{"layer":"team"}`), Scope: json.RawMessage(`{"layers":["team"]}`),
	}
}

func mustRecord(t *testing.T, s store.Store, ev store.ChangeEvent) int64 {
	t.Helper()
	seq, err := s.RecordChangeEvent(context.Background(), ev)
	must(t, err)
	return seq
}

// changeEventSummary renders listed events in one comparable string.
func changeEventSummary(evs []store.ChangeEvent) string {
	parts := make([]string, 0, len(evs))
	for _, e := range evs {
		var data map[string]any
		_ = json.Unmarshal(e.Data, &data)
		parts = append(parts, fmt.Sprintf("%s|%s|%s|%s|%v", e.TenantID, e.Type, e.TraceID,
			e.RecordedAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano), data["layer"]))
	}
	return strings.Join(parts, " ")
}

// Spec: §7.6 (Change-event stream) — the log returns events in the order it
// recorded them, filtered by tenant when one is named, and resolves an ID only
// within the tenant that recorded it.
func changeEventsOrderAndLookup(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	a1 := changeEvent("tenant-a", "artifact.published", changeEventBase, `{}`)
	b1 := changeEvent("tenant-b", "layer.ingested", changeEventBase.Add(time.Second), `{}`)
	a2 := changeEvent("tenant-a", "layer.ingested", changeEventBase.Add(2*time.Second), `{}`)
	s1, s2, s3 := mustRecord(t, s, a1), mustRecord(t, s, b1), mustRecord(t, s, a2)
	head, err := s.ChangeEventHead(ctx)
	must(t, err)
	all, err := s.ListChangeEvents(ctx, "", 0, 0)
	must(t, err)
	onlyA, err := s.ListChangeEvents(ctx, "tenant-a", s1, 10)
	must(t, err)
	limited, err := s.ListChangeEvents(ctx, "", 0, 2)
	must(t, err)
	found, ok, err := s.LookupChangeEvent(ctx, "tenant-a", a2.ID)
	must(t, err)
	_, crossOK, err := s.LookupChangeEvent(ctx, "tenant-b", a2.ID)
	must(t, err)
	_, unknownOK, err := s.LookupChangeEvent(ctx, "tenant-a", store.NewChangeEventID())
	must(t, err)

	got := fmt.Sprintf("order=%v head=%v all=[%s] a-after-first=[%s] limited=%d lookup=%v/%v cross=%v unknown=%v ids=%v",
		s1 < s2 && s2 < s3, head == s3, changeEventSummary(all), changeEventSummary(onlyA), len(limited),
		found == s3, ok, crossOK, unknownOK, len(all) == 3 && all[0].ID == a1.ID && all[2].ID == a2.ID)
	want := fmt.Sprintf("order=true head=true all=[%s] a-after-first=[%s] limited=2 lookup=true/true cross=false unknown=false ids=true",
		changeEventSummary([]store.ChangeEvent{a1, b1, a2}), changeEventSummary([]store.ChangeEvent{a2}))
	if got != want {
		t.Fatalf("change-event log:\n got %s\nwant %s", got, want)
	}
}

// Spec: §7.6 (Change-event stream) — the log holds no event without a tenant,
// and every event carries a well-formed ID that no other event shares.
func changeEventsInvalid(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	noTenant := changeEvent("", "artifact.published", changeEventBase, `{}`)
	noType := changeEvent("tenant-a", "", changeEventBase, `{}`)
	badID := changeEvent("tenant-a", "artifact.published", changeEventBase, `{}`)
	badID.ID = "ABC"
	dup := changeEvent("tenant-a", "artifact.published", changeEventBase, `{}`)
	mustRecord(t, s, dup)
	var got []string
	for _, ev := range []store.ChangeEvent{noTenant, noType, badID} {
		_, err := s.RecordChangeEvent(ctx, ev)
		got = append(got, fmt.Sprint(errors.Is(err, store.ErrInvalidChangeEvent)))
	}
	_, dupErr := s.RecordChangeEvent(ctx, dup)
	got = append(got, fmt.Sprint(dupErr != nil))
	if strings.Join(got, ",") != "true,true,true,true" {
		t.Fatalf("refusals (no tenant, no type, bad id, duplicate) = %v", got)
	}
}

// Spec: §7.6 (Retention), §8.4 — the sweep deletes the expired events and
// every earlier one, raises the floor to the last deleted Seq, deletes nothing
// more when it runs again, and the store never hands a deleted Seq to a new
// event, even after the log was emptied.
func changeEventsRetention(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	// The first event is recorded later than the second, as a replica with
	// a clock ahead of another's records it: the sweep still deletes it,
	// because it deletes every event recorded before an expired one.
	s1 := mustRecord(t, s, changeEvent("tenant-a", "a", changeEventBase.Add(3*time.Minute), `{}`))
	s2 := mustRecord(t, s, changeEvent("tenant-a", "b", changeEventBase.Add(time.Minute), `{}`))
	s3 := mustRecord(t, s, changeEvent("tenant-b", "c", changeEventBase.Add(5*time.Minute), `{}`))
	n1, err := s.DeleteChangeEventsBefore(ctx, changeEventBase.Add(2*time.Minute))
	must(t, err)
	floor, err := s.ChangeEventFloor(ctx)
	must(t, err)
	n2, err := s.DeleteChangeEventsBefore(ctx, changeEventBase.Add(2*time.Minute))
	must(t, err)
	left, err := s.ListChangeEvents(ctx, "", 0, 0)
	must(t, err)
	n3, err := s.DeleteChangeEventsBefore(ctx, changeEventBase.Add(time.Hour))
	must(t, err)
	emptyHead, err := s.ChangeEventHead(ctx)
	must(t, err)
	s4 := mustRecord(t, s, changeEvent("tenant-a", "d", changeEventBase.Add(2*time.Hour), `{}`))
	got := fmt.Sprintf("deleted=%d/%d/%d floor=%v left=%d/%v emptyHead=%v next=%v",
		n1, n2, n3, floor == s2, len(left), len(left) == 1 && left[0].Seq == s3, emptyHead == s3, s4 > s3 && s1 < s2)
	if want := "deleted=2/0/1 floor=true left=1/true emptyHead=true next=true"; got != want {
		t.Fatalf("retention:\n got %s\nwant %s", got, want)
	}
}

// Spec: §8.5 — an erasure replaces the identity in the email and
// forwarded_user members of the actor of the tenant's retained events, and
// leaves other tenants' events and other actors as they were.
func changeEventsRedact(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustRecord(t, s, changeEvent("tenant-a", "a", changeEventBase, `{"email":"alice@acme.com","groups":["eng"]}`))
	mustRecord(t, s, changeEvent("tenant-a", "b", changeEventBase, `{"type":"public","forwarded_user":"alice@acme.com"}`))
	mustRecord(t, s, changeEvent("tenant-a", "c", changeEventBase, `{"email":"bob@acme.com"}`))
	mustRecord(t, s, changeEvent("tenant-b", "d", changeEventBase, `{"email":"alice@acme.com"}`))
	n, err := s.RedactChangeEventActors(ctx, "tenant-a", "alice@acme.com", "redacted-x")
	must(t, err)
	all, err := s.ListChangeEvents(ctx, "", 0, 0)
	must(t, err)
	var actors []string
	for _, e := range all {
		var m map[string]any
		must(t, json.Unmarshal(e.Actor, &m))
		actors = append(actors, fmt.Sprintf("%v/%v", m["email"], m["forwarded_user"]))
	}
	got := fmt.Sprintf("n=%d %s", n, strings.Join(actors, " "))
	if want := "n=2 redacted-x/<nil> <nil>/redacted-x bob@acme.com/<nil> alice@acme.com/<nil>"; got != want {
		t.Fatalf("redaction:\n got %s\nwant %s", got, want)
	}
}

// Spec: §7.6 (Change-event stream) — events recorded concurrently become
// visible in Seq order, so a reader that polls for events after the last Seq it
// read while writers record sees every event exactly once.
func changeEventsConcurrentRecord(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	const writers, each = 6, 20
	var wg sync.WaitGroup
	errs := make(chan error, writers*each)
	for w := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				ev := changeEvent("tenant-a", fmt.Sprintf("w%d-%d", w, i), changeEventBase, `{}`)
				if _, err := s.RecordChangeEvent(ctx, ev); err != nil {
					errs <- err
				}
			}
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	seen := map[string]int{}
	var pos int64
	read := func() {
		evs, err := s.ListChangeEvents(ctx, "", pos, 0)
		must(t, err)
		for _, e := range evs {
			if e.Seq <= pos {
				t.Fatalf("seq %d after position %d", e.Seq, pos)
			}
			pos = e.Seq
			seen[e.Type]++
		}
	}
	for polling := true; polling; {
		select {
		case <-done:
			polling = false
		default:
		}
		read()
	}
	read()
	close(errs)
	for err := range errs {
		t.Fatalf("record: %v", err)
	}
	dups := 0
	for _, n := range seen {
		if n != 1 {
			dups++
		}
	}
	if len(seen) != writers*each || dups != 0 {
		t.Fatalf("poller saw %d distinct events (%d seen more than once), want %d each once", len(seen), dups, writers*each)
	}
}
