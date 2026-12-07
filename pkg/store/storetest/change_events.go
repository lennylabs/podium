package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
		parts = append(parts, fmt.Sprintf("%s|%s|%s|%v|%v", e.TenantID, e.Type, e.TraceID, data["layer"], e.RecordedAt.IsZero()))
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
	head, _, err := s.ChangeEventBounds(ctx)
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
	want := "order=true head=true all=[tenant-a|artifact.published|trace-artifact.published|team|false tenant-b|layer.ingested|trace-layer.ingested|team|false " +
		"tenant-a|layer.ingested|trace-layer.ingested|team|false] a-after-first=[tenant-a|layer.ingested|trace-layer.ingested|team|false] " +
		"limited=2 lookup=true/true cross=false unknown=false ids=true"
	wantText(t, "change-event log", got, want)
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
	wantText(t, "refusals (no tenant, no type, bad id, duplicate)", strings.Join(got, ","), "true,true,true,true")
}

// Spec: §7.6 (Retention), §8.4 — the store stamps each event with its own
// clock and ignores the publisher's, so an event that a replica with a clock
// two days behind records is not expired. A sweep deletes the events recorded
// more than the retention ago and every earlier one, raises the floor to the
// last deleted Seq, deletes nothing more when it runs again, and the store
// never hands a deleted Seq to a new event, even after the log was emptied.
func changeEventsRetention(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	s1 := mustRecord(t, s, changeEvent("tenant-a", "a", changeEventBase, `{}`))
	mustRecord(t, s, changeEvent("tenant-b", "b", changeEventBase, `{}`))
	skewed := mustRecord(t, s, changeEvent("tenant-a", "skewed", time.Now().Add(-48*time.Hour), `{}`))
	kept, err := s.DeleteExpiredChangeEvents(ctx, time.Hour)
	must(t, err)
	time.Sleep(2 * time.Millisecond)
	expired, err := s.DeleteExpiredChangeEvents(ctx, time.Millisecond)
	must(t, err)
	head, floor, err := s.ChangeEventBounds(ctx)
	must(t, err)
	again, err := s.DeleteExpiredChangeEvents(ctx, time.Millisecond)
	must(t, err)
	left, err := s.ListChangeEvents(ctx, "", 0, 0)
	must(t, err)
	next := mustRecord(t, s, changeEvent("tenant-a", "d", changeEventBase, `{}`))
	got := fmt.Sprintf("kept=%d expired=%d again=%d floor=%v head=%v left=%d next=%v",
		kept, expired, again, floor == skewed, head == skewed, len(left), next > skewed && s1 < skewed)
	wantText(t, "retention", got, "kept=0 expired=3 again=0 floor=true head=true left=0 next=true")
}

// Spec: §8.5 — an erasure matches the actors of the tenant's retained events
// against each identity it names, replaces both identity members of a
// matching actor and removes its groups, and leaves other tenants' events and
// other actors as they were.
func changeEventsRedact(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustRecord(t, s, changeEvent("tenant-a", "a", changeEventBase, `{"email":"alice@acme.com","groups":["eng"]}`))
	mustRecord(t, s, changeEvent("tenant-a", "b", changeEventBase, `{"type":"public","forwarded_user":"alice-sub"}`))
	mustRecord(t, s, changeEvent("tenant-a", "c", changeEventBase, `{"email":"bob@acme.com","groups":["eng"]}`))
	mustRecord(t, s, changeEvent("tenant-b", "d", changeEventBase, `{"email":"alice@acme.com"}`))
	n, err := s.RedactChangeEventActors(ctx, "tenant-a", []string{"alice-sub", "alice@acme.com"}, "redacted-x")
	must(t, err)
	all, err := s.ListChangeEvents(ctx, "", 0, 0)
	must(t, err)
	var actors []string
	for _, e := range all {
		var m map[string]any
		must(t, json.Unmarshal(e.Actor, &m))
		actors = append(actors, fmt.Sprintf("%v/%v/%v", m["email"], m["forwarded_user"], m["groups"]))
	}
	got := fmt.Sprintf("n=%d %s", n, strings.Join(actors, " "))
	wantText(t, "redaction", got, "n=2 redacted-x/<nil>/<nil> <nil>/redacted-x/<nil> bob@acme.com/<nil>/[eng] alice@acme.com/<nil>/<nil>")
}

// Spec: §7.6 (Change-event stream) — events recorded concurrently become
// visible in Seq order, so a reader that polls for events after the last Seq it
// read while writers record sees every event exactly once.
func changeEventsConcurrentRecord(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	const writers, each = 6, 20
	var wg sync.WaitGroup
	recErrs := make([]error, writers*each)
	for w := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				ev := changeEvent("tenant-a", fmt.Sprintf("w%d-%d", w, i), changeEventBase, `{}`)
				_, recErrs[w*each+i] = s.RecordChangeEvent(ctx, ev)
			}
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	seen := map[string]int{}
	var seqs []int64
	var pos int64
	read := func() {
		evs, err := s.ListChangeEvents(ctx, "", pos, 0)
		must(t, err)
		for _, e := range evs {
			seqs = append(seqs, e.Seq)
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
	increasing := slices.IsSorted(seqs) && len(slices.Compact(slices.Clone(seqs))) == len(seqs)
	got := fmt.Sprintf("distinct=%d read=%d increasing=%v errors=%v", len(seen), len(seqs), increasing, errors.Join(recErrs...))
	wantText(t, "poller", got, fmt.Sprintf("distinct=%d read=%d increasing=true errors=<nil>", writers*each, writers*each))
}

// wantText fails the test when got differs from want. The cases render their
// whole observed state in one string, so each asserts once.
func wantText(t *testing.T, label, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s:\n got %s\nwant %s", label, got, want)
	}
}
