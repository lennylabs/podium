package storetest

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// WebhookSuite runs the §7.3.2 outbound webhook conformance cases. Suite
// calls it.
func WebhookSuite(t *testing.T, factory Factory) {
	t.Helper()
	t.Run("WebhookReceiversPerTenant", func(t *testing.T) { webhookReceiversPerTenant(t, factory(t)) })
	t.Run("WebhookEventsCommitWithTheChange", func(t *testing.T) { webhookEventsCommitWithTheChange(t, factory(t)) })
	t.Run("WebhookEventFailureRollsBackTheChange", func(t *testing.T) { webhookEventFailureRollsBack(t, factory(t)) })
	t.Run("WebhookExpansionOnce", func(t *testing.T) { webhookExpansionOnce(t, factory(t)) })
	t.Run("WebhookBatchGathersInItsTransaction", func(t *testing.T) { webhookBatchGathers(t, factory(t)) })
	t.Run("WebhookClaimsAndOutcomes", func(t *testing.T) { webhookClaimsAndOutcomes(t, factory(t)) })
	t.Run("WebhookConcurrentOutcomes", func(t *testing.T) { webhookConcurrentOutcomes(t, factory(t)) })
	t.Run("WebhookWindows", func(t *testing.T) { webhookWindows(t, factory(t)) })
}

var hookT0 = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

func hookEvent(tenant, id, typ string, at time.Time) store.EventRecord {
	return store.EventRecord{TenantID: tenant, ID: id, Type: typ, DedupKey: "k-" + id, Body: []byte(`{"event":"` + typ + `"}`), RecordedAt: at}
}

// hookView renders a receiver for comparison.
func hookView(r store.WebhookReceiver) string {
	return fmt.Sprintf("%s/%s %s %s %v disabled=%t failures=%d delivered=%s failed=%s created=%s debounce=%s",
		r.TenantID, r.ID, r.URL, r.Secret, r.EventFilter, r.Disabled, r.FailureCount,
		r.LastDelivery.Format(time.RFC3339), r.LastFailure.Format(time.RFC3339), r.CreatedAt.Format(time.RFC3339), r.Debounce)
}

// Spec: §7.3.2 (Receiver storage) — receivers are kept per tenant; an update
// writes the members it names, re-enabling resets the failure count, and a
// delete removes the receiver's delivery records.
func webhookReceiversPerTenant(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	for _, tenant := range []string{"a", "b"} {
		mustCreateTenant(t, s, tenant)
		for _, id := range []string{"r2", "r1"} {
			debounce := time.Duration(0)
			if id == "r2" {
				debounce = time.Minute
			}
			must(t, s.CreateWebhookReceiver(ctx, store.WebhookReceiver{TenantID: tenant, ID: id, URL: "https://hooks.acme.com/" + tenant + id,
				Secret: "s-" + id, EventFilter: []string{"layer.ingested"}, CreatedAt: hookT0, Debounce: debounce}))
		}
	}
	got, err := s.ListWebhookReceivers(ctx, "a")
	must(t, err)
	var lines []string
	for _, r := range got {
		lines = append(lines, hookView(r))
	}
	if _, err := s.GetWebhookReceiver(ctx, "b", "missing"); !errors.Is(err, store.ErrNotFound) {
		lines = append(lines, fmt.Sprintf("get missing: %v", err))
	}
	if _, err := s.UpdateWebhookReceiver(ctx, "a", "missing", store.WebhookReceiverPatch{}); !errors.Is(err, store.ErrNotFound) {
		lines = append(lines, fmt.Sprintf("update missing: %v", err))
	}
	// A recorded failure survives an update that names only the URL, and a
	// re-enable resets it.
	must(t, s.RecordWebhookEvents(ctx, hookEvent("a", "e1", "layer.ingested", hookT0)))
	_, err = s.ExpandWebhookEvents(ctx, "a", []string{"e1"})
	must(t, err)
	claimed, err := s.ClaimWebhookDeliveries(ctx, hookT0, hookT0.Add(time.Minute), 10)
	must(t, err)
	for _, d := range claimed {
		_, err := s.FinishWebhookDelivery(ctx, d, &store.WebhookOutcome{At: hookT0, MaxFailures: 32})
		must(t, err)
	}
	url := "https://hooks.acme.com/moved"
	secret := "s-r1"
	updated, err := s.UpdateWebhookReceiver(ctx, "a", "r1", store.WebhookReceiverPatch{URL: &url, Secret: &secret})
	must(t, err)
	lines = append(lines, "url-only: "+hookView(updated))
	off, on := true, false
	none := time.Duration(0)
	filter := []string{}
	_, err = s.UpdateWebhookReceiver(ctx, "a", "r1", store.WebhookReceiverPatch{Disabled: &off, EventFilter: &filter, Debounce: &none})
	must(t, err)
	reenabled, err := s.UpdateWebhookReceiver(ctx, "a", "r1", store.WebhookReceiverPatch{Disabled: &on})
	must(t, err)
	lines = append(lines, "reenabled: "+hookView(reenabled))
	must(t, s.DeleteWebhookReceiver(ctx, "a", "r2"))
	must(t, s.DeleteWebhookReceiver(ctx, "a", "absent"))
	windows, err := s.WebhookWindowRecords(ctx, "a", "r2")
	must(t, err)
	left, err := s.ListWebhookReceivers(ctx, "a")
	must(t, err)
	other, err := s.ListWebhookReceivers(ctx, "b")
	must(t, err)
	lines = append(lines, fmt.Sprintf("after delete: a=%d r2-windows=%d b=%d", len(left), len(windows), len(other)))
	want := strings.Join([]string{
		"a/r1 https://hooks.acme.com/ar1 s-r1 [layer.ingested] disabled=false failures=0 delivered=0001-01-01T00:00:00Z failed=0001-01-01T00:00:00Z created=2026-12-06T12:00:00Z debounce=0s",
		"a/r2 https://hooks.acme.com/ar2 s-r2 [layer.ingested] disabled=false failures=0 delivered=0001-01-01T00:00:00Z failed=0001-01-01T00:00:00Z created=2026-12-06T12:00:00Z debounce=1m0s",
		"url-only: a/r1 https://hooks.acme.com/moved s-r1 [layer.ingested] disabled=false failures=1 delivered=0001-01-01T00:00:00Z failed=2026-12-06T12:00:00Z created=2026-12-06T12:00:00Z debounce=0s",
		"reenabled: a/r1 https://hooks.acme.com/moved s-r1 [] disabled=false failures=0 delivered=0001-01-01T00:00:00Z failed=2026-12-06T12:00:00Z created=2026-12-06T12:00:00Z debounce=0s",
		"after delete: a=1 r2-windows=0 b=2",
	}, "\n")
	if got := strings.Join(lines, "\n"); got != want {
		t.Errorf("receivers:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §7.3.2 (Event records) — the events of a manifest write commit
// only when it stores a new row or restores one, those of a DOMAIN.md write
// commit with it, and those of the ingest record commit only when the record
// applies.
func webhookEventsCommitWithTheChange(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "test-layer", SourceType: "git", Repo: "https://example.invalid/a.git", Ref: "main", Order: 10}))
	_, _, err := s.ClaimLayerIngest(ctx, "t", "test-layer", "c1")
	must(t, err)
	ev := func(id string) store.EventRecord { return hookEvent("t", id, "artifact.published", hookT0) }
	var notes []string
	note := func(op string, err error) {
		refs, lerr := s.ListWebhookEvents(ctx, 0)
		must(t, lerr)
		var ids []string
		for _, r := range refs {
			ids = append(ids, r.ID)
		}
		sort.Strings(ids)
		notes = append(notes, fmt.Sprintf("%s err=%t superseded=%t immutable=%t events=%v", op, err != nil,
			errors.Is(err, store.ErrIngestSuperseded), errors.Is(err, store.ErrImmutableViolation), ids))
	}
	rec := manifestRec("t", "x", "1.0.0", "sha:1")
	note("new", s.PutManifestClaimed(ctx, rec, "c1", ev("new")))
	note("idempotent", s.PutManifestClaimed(ctx, rec, "c1", ev("idem")))
	note("conflict", s.PutManifestClaimed(ctx, manifestRec("t", "x", "1.0.0", "sha:2"), "c1", ev("conflict")))
	note("unclaimed", s.PutManifestClaimed(ctx, manifestRec("t", "y", "1.0.0", "sha:y"), "", ev("unclaimed")))
	note("domain", s.PutDomain(ctx, store.DomainRecord{TenantID: "t", Layer: "test-layer", Path: "finance", Raw: []byte("x")}, "c1", ev("domain")))
	must(t, s.SoftDeleteArtifacts(ctx, "t", "test-layer", []string{"x"}, hookT0, "c1"))
	note("restore", s.PutManifestClaimed(ctx, rec, "c1", ev("restored")))
	note("record", s.RecordLayerIngest(ctx, "t", "test-layer", "c1", "ref1", nil, ev("ingested")))
	_, _, err = s.ClaimLayerIngest(ctx, "t", "test-layer", "c2")
	must(t, err)
	note("superseded-put", s.PutManifestClaimed(ctx, manifestRec("t", "z", "1.0.0", "sha:z"), "c1", ev("late-put")))
	note("superseded-domain", s.PutDomain(ctx, store.DomainRecord{TenantID: "t", Layer: "test-layer", Path: "hr", Raw: []byte("y")}, "c1", ev("late-domain")))
	note("superseded-record", s.RecordLayerIngest(ctx, "t", "test-layer", "c1", "ref2", nil, ev("late-ingested")))
	if vo, ok := s.(store.VectorOutbox); ok {
		pending := store.VectorPending{TenantID: "t", ArtifactID: "w", Version: "1.0.0", Text: "w", EnqueuedAt: hookT0, NextRetryAt: hookT0}
		note("outbox", vo.PutManifestWithVectorPending(ctx, manifestRec("t", "w", "1.0.0", "sha:w"), pending, "c2", ev("outbox")))
	}
	want := strings.Join([]string{
		"new err=false superseded=false immutable=false events=[new]",
		"idempotent err=false superseded=false immutable=false events=[new]",
		"conflict err=true superseded=false immutable=true events=[new]",
		"unclaimed err=false superseded=false immutable=false events=[new unclaimed]",
		"domain err=false superseded=false immutable=false events=[domain new unclaimed]",
		"restore err=false superseded=false immutable=false events=[domain new restored unclaimed]",
		"record err=false superseded=false immutable=false events=[domain ingested new restored unclaimed]",
		"superseded-put err=true superseded=true immutable=false events=[domain ingested new restored unclaimed]",
		"superseded-domain err=true superseded=true immutable=false events=[domain ingested new restored unclaimed]",
		"superseded-record err=true superseded=true immutable=false events=[domain ingested new restored unclaimed]",
		"outbox err=false superseded=false immutable=false events=[domain ingested new outbox restored unclaimed]",
	}, "\n")
	got := strings.Join(notes, "\n")
	if _, ok := s.(store.VectorOutbox); !ok {
		want = want[:strings.LastIndex(want, "\n")]
	}
	if got != want {
		t.Errorf("event records:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §7.3.2 (Expansion) — an expansion stores a delivery record for each
// enabled receiver whose filter matches, with a window record for a
// debounced receiver closing at the event's time plus the window, and an
// event that two expansions take at once is expanded once.
func webhookExpansionOnce(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	for _, r := range []store.WebhookReceiver{
		{TenantID: "t", ID: "all", URL: "https://hooks.acme.com/1", Secret: "s"},
		{TenantID: "t", ID: "window", URL: "https://hooks.acme.com/2", Secret: "s", Debounce: time.Minute},
		{TenantID: "t", ID: "other", URL: "https://hooks.acme.com/3", Secret: "s", EventFilter: []string{"domain.published"}},
		{TenantID: "t", ID: "off", URL: "https://hooks.acme.com/4", Secret: "s", Disabled: true},
	} {
		must(t, s.CreateWebhookReceiver(ctx, r))
	}
	const events = 20
	var ids []string
	for i := 0; i < events; i++ {
		id := fmt.Sprintf("e%02d", i)
		ids = append(ids, id)
		must(t, s.RecordWebhookEvents(ctx, hookEvent("t", id, "layer.ingested", hookT0.Add(time.Duration(i)*time.Second))))
	}
	refs, err := s.ListWebhookEvents(ctx, 5)
	must(t, err)
	var firsts []string
	for _, r := range refs {
		firsts = append(firsts, r.ID)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	stored := 0
	var errs []error
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := s.ExpandWebhookEvents(ctx, "t", ids)
			mu.Lock()
			defer mu.Unlock()
			stored += n
			if err != nil {
				errs = append(errs, err)
			}
		}()
	}
	wg.Wait()
	if len(errs) > 0 {
		t.Fatalf("concurrent expansions: %v", errs)
	}
	left, err := s.ListWebhookEvents(ctx, 0)
	must(t, err)
	windows, err := s.WebhookWindowRecords(ctx, "t", "window")
	must(t, err)
	singles, err := s.ClaimWebhookDeliveries(ctx, hookT0.Add(time.Hour), hookT0.Add(time.Hour), 100)
	must(t, err)
	got := fmt.Sprintf("first page %v; stored %d, events left %d, windows %d, singles %d", firsts, stored, len(left), len(windows), len(singles))
	want := fmt.Sprintf("first page [e00 e01 e02 e03 e04]; stored %d, events left 0, windows %d, singles %d", 2*events, events, events)
	if got != want {
		t.Fatalf("expansion: %s\nwant: %s", got, want)
	}
	w := windows[3]
	if w.Kind != store.WebhookWindow || !w.StoredAt.Equal(hookT0.Add(3*time.Second)) || !w.CloseAt.Equal(hookT0.Add(3*time.Second+time.Minute)) ||
		w.EventType != "layer.ingested" || w.DedupKey != "k-e03" || string(w.Body) != `{"event":"layer.ingested"}` || len(w.ID) != 32 {
		t.Errorf("window record = %+v", w)
	}
}

// Spec: §7.3.2 (Delivery) — a claim admits one holder until it lapses; an
// outcome or a reschedule applies only while the claim is the record's; a
// success resets the failure count, and the failure that reaches the
// threshold disables the receiver.
func webhookClaimsAndOutcomes(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	must(t, s.CreateWebhookReceiver(ctx, store.WebhookReceiver{TenantID: "t", ID: "r", URL: "https://hooks.acme.com/r", Secret: "s"}))
	for _, id := range []string{"e1", "e2", "e3"} {
		must(t, s.RecordWebhookEvents(ctx, hookEvent("t", id, "layer.ingested", hookT0)))
	}
	_, err := s.ExpandWebhookEvents(ctx, "t", []string{"e1", "e2", "e3"})
	must(t, err)
	var notes []string
	first, err := s.ClaimWebhookDeliveries(ctx, hookT0, hookT0.Add(time.Minute), 1)
	must(t, err)
	again, err := s.ClaimWebhookDeliveries(ctx, hookT0.Add(30*time.Second), hookT0.Add(2*time.Minute), 3)
	must(t, err)
	notes = append(notes, fmt.Sprintf("claims %d then %d", len(first), len(again)))
	held := map[string]bool{}
	for _, d := range again {
		held[d.ID] = true
	}
	notes = append(notes, fmt.Sprintf("held twice %t", held[first[0].ID]))
	lapsed, err := s.ClaimWebhookDeliveries(ctx, hookT0.Add(2*time.Minute), hookT0.Add(3*time.Minute), 3)
	must(t, err)
	notes = append(notes, fmt.Sprintf("after the lapse %d", len(lapsed)))
	stale, err := s.FinishWebhookDelivery(ctx, first[0], &store.WebhookOutcome{Success: true, At: hookT0})
	must(t, err)
	byID := map[string]store.WebhookDelivery{}
	for _, d := range lapsed {
		byID[d.ID] = d
	}
	cur := byID[first[0].ID]
	resched, err := s.RescheduleWebhookDelivery(ctx, first[0], hookT0.Add(time.Hour))
	must(t, err)
	okResched, err := s.RescheduleWebhookDelivery(ctx, cur, hookT0.Add(time.Hour))
	must(t, err)
	notes = append(notes, fmt.Sprintf("stale finish %t, stale reschedule %t, reschedule %t", stale, resched, okResched))
	later, err := s.ClaimWebhookDeliveries(ctx, hookT0.Add(time.Hour), hookT0.Add(2*time.Hour), 3)
	must(t, err)
	attempts := map[string]int{}
	for _, d := range later {
		attempts[d.ID] = d.Attempts
	}
	notes = append(notes, fmt.Sprintf("rescheduled due at the hour with %d attempt", attempts[first[0].ID]))
	for i, d := range later {
		outcome := &store.WebhookOutcome{At: hookT0.Add(time.Duration(i+1) * time.Minute), MaxFailures: 2}
		ok, err := s.FinishWebhookDelivery(ctx, d, outcome)
		must(t, err)
		r, err := s.GetWebhookReceiver(ctx, "t", "r")
		must(t, err)
		notes = append(notes, fmt.Sprintf("failure %d finished %t: failures %d disabled %t failed %s", i+1, ok, r.FailureCount, r.Disabled, r.LastFailure.Format(time.RFC3339)))
		if i == 1 {
			break
		}
	}
	on := false
	_, err = s.UpdateWebhookReceiver(ctx, "t", "r", store.WebhookReceiverPatch{Disabled: &on})
	must(t, err)
	ok, err := s.FinishWebhookDelivery(ctx, later[2], &store.WebhookOutcome{Success: true, At: hookT0.Add(time.Hour)})
	must(t, err)
	r, err := s.GetWebhookReceiver(ctx, "t", "r")
	must(t, err)
	notes = append(notes, fmt.Sprintf("success finished %t: failures %d delivered %s", ok, r.FailureCount, r.LastDelivery.Format(time.RFC3339)))
	want := strings.Join([]string{
		"claims 1 then 2",
		"held twice false",
		"after the lapse 3",
		"stale finish false, stale reschedule false, reschedule true",
		"rescheduled due at the hour with 1 attempt",
		"failure 1 finished true: failures 1 disabled false failed 2026-12-06T12:01:00Z",
		"failure 2 finished true: failures 2 disabled true failed 2026-12-06T12:02:00Z",
		"success finished true: failures 0 delivered 2026-12-06T13:00:00Z",
	}, "\n")
	if got := strings.Join(notes, "\n"); got != want {
		t.Errorf("claims:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §7.3.2 (Receiver storage) — outcomes recorded at once on different
// connections lose no change to failure_count.
func webhookConcurrentOutcomes(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	must(t, s.CreateWebhookReceiver(ctx, store.WebhookReceiver{TenantID: "t", ID: "r", URL: "https://hooks.acme.com/r", Secret: "s"}))
	const n = 12
	var ids []string
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("e%02d", i)
		ids = append(ids, id)
		must(t, s.RecordWebhookEvents(ctx, hookEvent("t", id, "layer.ingested", hookT0)))
	}
	_, err := s.ExpandWebhookEvents(ctx, "t", ids)
	must(t, err)
	claimed, err := s.ClaimWebhookDeliveries(ctx, hookT0, hookT0.Add(time.Minute), n)
	must(t, err)
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for _, d := range claimed {
		wg.Add(1)
		go func(d store.WebhookDelivery) {
			defer wg.Done()
			if _, err := s.FinishWebhookDelivery(ctx, d, &store.WebhookOutcome{At: hookT0}); err != nil {
				errs <- err
			}
		}(d)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent outcome: %v", err)
	}
	r, err := s.GetWebhookReceiver(ctx, "t", "r")
	must(t, err)
	// An outcome with no threshold disables no receiver.
	if len(claimed) != n || r.FailureCount != n || r.Disabled {
		t.Errorf("claimed %d, failure_count %d, disabled %t; want %d, %d, and false", len(claimed), r.FailureCount, r.Disabled, n, n)
	}
}

// Spec: §7.3.2 (Per-receiver debounce window) — a window is due once its
// earliest close time has passed; a batch replaces exactly the window
// records it names, and one whose records changed stores nothing.
func webhookWindows(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	must(t, s.CreateWebhookReceiver(ctx, store.WebhookReceiver{TenantID: "t", ID: "ci", URL: "https://hooks.acme.com/ci", Secret: "s", Debounce: time.Minute}))
	must(t, s.RecordWebhookEvents(ctx, hookEvent("t", "e2", "layer.ingested", hookT0.Add(10*time.Second)), hookEvent("t", "e1", "layer.ingested", hookT0)))
	// A record with no ID takes one the store assigns.
	must(t, s.RecordWebhookEvents(ctx, store.EventRecord{TenantID: "t", Type: "layer.ingested", Body: []byte("{}"), RecordedAt: hookT0.Add(time.Hour)}))
	if ids, err := s.ListTenantWebhookEvents(ctx, "t", 0); err != nil || len(ids) != 3 || ids[2] == "" {
		t.Fatalf("event IDs = %v (%v), want three with an assigned third", ids, err)
	}
	_, err := s.ExpandWebhookEvents(ctx, "t", []string{"e1", "e2"})
	must(t, err)
	var notes []string
	early, err := s.DueWebhookWindows(ctx, hookT0.Add(59*time.Second))
	must(t, err)
	due, err := s.DueWebhookWindows(ctx, hookT0.Add(time.Minute))
	must(t, err)
	notes = append(notes, fmt.Sprintf("due early %d, at the close %v", len(early), due))
	recs, err := s.WebhookWindowRecords(ctx, "t", "ci")
	must(t, err)
	notes = append(notes, fmt.Sprintf("records in order %s %s", recs[0].DedupKey, recs[1].DedupKey))
	batch := store.WebhookDelivery{TenantID: "t", ID: "b1", ReceiverID: "ci", Kind: store.WebhookBatch, EventType: "batch", Body: []byte(`{"event":"batch"}`), StoredAt: hookT0.Add(time.Minute), DueAt: hookT0.Add(time.Minute)}
	changed, err := s.CommitWebhookBatch(ctx, "t", "ci", []string{recs[0].ID, "gone"}, &batch)
	must(t, err)
	still, err := s.WebhookWindowRecords(ctx, "t", "ci")
	must(t, err)
	committed, err := s.CommitWebhookBatch(ctx, "t", "ci", []string{recs[0].ID, recs[1].ID}, &batch)
	must(t, err)
	after, err := s.WebhookWindowRecords(ctx, "t", "ci")
	must(t, err)
	claimed, err := s.ClaimWebhookDeliveries(ctx, hookT0.Add(time.Minute), hookT0.Add(2*time.Minute), 10)
	must(t, err)
	notes = append(notes, fmt.Sprintf("changed %t keeps %d; committed %t leaves %d; claimed %d %s %s", changed, len(still), committed, len(after), len(claimed), claimed[0].ID, claimed[0].Kind))
	dropped, err := s.CommitWebhookBatch(ctx, "t", "ci", nil, nil)
	must(t, err)
	notes = append(notes, fmt.Sprintf("empty commit %t", dropped))
	want := strings.Join([]string{
		"due early 0, at the close [{t ci}]",
		"records in order k-e1 k-e2",
		"changed false keeps 2; committed true leaves 0; claimed 1 b1 batch",
		"empty commit true",
	}, "\n")
	if got := strings.Join(notes, "\n"); got != want {
		t.Errorf("windows:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §7.3.2 (Event records) — an event record that cannot be stored
// rolls back the change it reports: each write that carries an event whose
// ID a stored record holds is refused and leaves the manifest, the restored
// row, the outbox row, the DOMAIN.md record, and the ingest record as they
// were, on every store.
func webhookEventFailureRollsBack(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "test-layer", SourceType: "git", Repo: "https://example.invalid/a.git", Ref: "main", Order: 10}))
	_, _, err := s.ClaimLayerIngest(ctx, "t", "test-layer", "c1")
	must(t, err)
	must(t, s.RecordWebhookEvents(ctx, hookEvent("t", "dup", "layer.ingested", hookT0)))
	dup := hookEvent("t", "dup", "artifact.published", hookT0)
	must(t, s.PutManifestClaimed(ctx, manifestRec("t", "x", "1.0.0", "sha:x"), "c1"))
	must(t, s.SoftDeleteArtifacts(ctx, "t", "test-layer", []string{"x"}, hookT0, "c1"))
	var notes []string
	note := func(op string, err error) {
		notes = append(notes, fmt.Sprintf("%s refused=%t", op, err != nil))
	}
	note("claimed put", s.PutManifestClaimed(ctx, manifestRec("t", "y", "1.0.0", "sha:y"), "c1", dup))
	note("unclaimed put", s.PutManifestClaimed(ctx, manifestRec("t", "z", "1.0.0", "sha:z"), "", dup))
	note("restore", s.PutManifestClaimed(ctx, manifestRec("t", "x", "1.0.0", "sha:x"), "c1", dup))
	note("claimed domain", s.PutDomain(ctx, store.DomainRecord{TenantID: "t", Layer: "test-layer", Path: "finance", Raw: []byte("x")}, "c1", dup))
	note("unclaimed domain", s.PutDomain(ctx, store.DomainRecord{TenantID: "t", Layer: "test-layer", Path: "hr", Raw: []byte("y")}, "", dup))
	note("ingest record", s.RecordLayerIngest(ctx, "t", "test-layer", "c1", "ref1", nil, dup))
	vo, outbox := s.(store.VectorOutbox)
	if outbox {
		pending := store.VectorPending{TenantID: "t", ArtifactID: "w", Version: "1.0.0", Text: "w", EnqueuedAt: hookT0, NextRetryAt: hookT0}
		note("outbox put", vo.PutManifestWithVectorPending(ctx, manifestRec("t", "w", "1.0.0", "sha:w"), pending, "c1", dup))
	}
	for _, id := range []string{"x", "y", "z", "w"} {
		_, err := s.GetManifest(ctx, "t", "test-layer", id, "1.0.0")
		notes = append(notes, fmt.Sprintf("manifest %s served=%t", id, err == nil))
	}
	domains, err := s.ListDomains(ctx, "t")
	must(t, err)
	lc, err := s.GetLayerConfig(ctx, "t", "test-layer")
	must(t, err)
	refs, err := s.ListWebhookEvents(ctx, 0)
	must(t, err)
	notes = append(notes, fmt.Sprintf("domains %d, ingested ref %q, event records %d", len(domains), lc.LastIngestedRef, len(refs)))
	if outbox {
		keys, err := vo.ListVectorPendingKeys(ctx, "t")
		must(t, err)
		notes = append(notes, fmt.Sprintf("outbox rows %d", len(keys)))
	}
	want := []string{
		"claimed put refused=true", "unclaimed put refused=true", "restore refused=true",
		"claimed domain refused=true", "unclaimed domain refused=true", "ingest record refused=true",
	}
	if outbox {
		want = append(want, "outbox put refused=true")
	}
	want = append(want, "manifest x served=false", "manifest y served=false", "manifest z served=false", "manifest w served=false",
		`domains 0, ingested ref "", event records 1`)
	if outbox {
		want = append(want, "outbox rows 0")
	}
	if got, w := strings.Join(notes, "\n"), strings.Join(want, "\n"); got != w {
		t.Errorf("writes carrying a duplicate event record:\n%s\nwant:\n%s", got, w)
	}
}

// Spec: §7.3.2 (Per-receiver debounce window) — a batch commit gathers the
// receiver's window records in its own transaction: one that names fewer
// records than the window holds, because a record was stored after the
// caller read the window, stores nothing, and a commit that names them all
// applies.
func webhookBatchGathers(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	must(t, s.CreateWebhookReceiver(ctx, store.WebhookReceiver{TenantID: "t", ID: "ci", URL: "https://hooks.acme.com/ci", Secret: "s", Debounce: time.Second}))
	must(t, s.RecordWebhookEvents(ctx, hookEvent("t", "e1", "layer.ingested", hookT0)))
	_, err := s.ExpandWebhookEvents(ctx, "t", []string{"e1"})
	must(t, err)
	read, err := s.WebhookWindowRecords(ctx, "t", "ci")
	must(t, err)
	must(t, s.RecordWebhookEvents(ctx, hookEvent("t", "e2", "layer.ingested", hookT0.Add(time.Second))))
	_, err = s.ExpandWebhookEvents(ctx, "t", []string{"e2"})
	must(t, err)
	batch := store.WebhookDelivery{TenantID: "t", ID: "b1", ReceiverID: "ci", Kind: store.WebhookBatch, EventType: "batch", Body: []byte(`{}`), StoredAt: hookT0, DueAt: hookT0}
	stale, err := s.CommitWebhookBatch(ctx, "t", "ci", []string{read[0].ID}, &batch)
	must(t, err)
	all, err := s.WebhookWindowRecords(ctx, "t", "ci")
	must(t, err)
	ids := []string{all[0].ID, all[1].ID}
	fresh, err := s.CommitWebhookBatch(ctx, "t", "ci", ids, &batch)
	must(t, err)
	left, err := s.WebhookWindowRecords(ctx, "t", "ci")
	must(t, err)
	if got := fmt.Sprintf("stale %t, window %d, fresh %t, left %d", stale, len(all), fresh, len(left)); got != "stale false, window 2, fresh true, left 0" {
		t.Errorf("batch gathering: %s", got)
	}
}
