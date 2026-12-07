package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// Run is the replica's dispatcher. It makes a pass when woken and every
// poll interval until ctx ends: it expands stored event records, forms the
// batches of closed debounce windows, and claims due delivery records for
// the free attempt slots. The registry passes a context that ends when its
// shutdown begins, so a stopping replica expands, forms, and claims nothing
// more, while the attempts it claimed run under Ctx (§13.12).
//
// Spec: §7.3.2 (Expansion, Delivery), §13.12 (Shutdown)
func (w *Worker) Run(ctx context.Context) {
	w.init()
	ticker := time.NewTicker(w.pollInterval())
	defer ticker.Stop()
	for {
		w.Pass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-w.wake:
		}
	}
}

// Pass runs one dispatcher pass. It is exported for tests that drive the
// dispatcher step by step; Run calls it.
func (w *Worker) Pass(ctx context.Context) {
	w.init()
	if ctx.Err() != nil {
		return
	}
	if err := w.expand(ctx); err != nil && ctx.Err() == nil {
		log.Printf("webhook: expand event records: %v", err)
	}
	if err := w.formBatches(ctx); err != nil && ctx.Err() == nil {
		log.Printf("webhook: form debounce batches: %v", err)
	}
	if err := w.claim(ctx); err != nil && ctx.Err() == nil {
		log.Printf("webhook: claim deliveries: %v", err)
	}
}

// expand expands up to one page of each tenant's event records, one
// transaction per tenant. A tenant whose listing or expansion fails is
// logged and skipped, and each tenant is listed on its own, so one tenant's
// failing records neither stop nor crowd out another tenant's. A full page
// wakes the next pass at once.
//
// Spec: §7.3.2 (Expansion)
func (w *Worker) expand(ctx context.Context) error {
	tenants, err := w.Store.WebhookEventTenants(ctx)
	if err != nil {
		return err
	}
	for _, tenant := range tenants {
		ids, err := w.Store.ListTenantWebhookEvents(ctx, tenant, eventPage)
		if err == nil && len(ids) > 0 {
			_, err = w.Store.ExpandWebhookEvents(ctx, tenant, ids)
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			log.Printf("webhook: expand the event records of tenant %s: %v", tenant, err)
			continue
		}
		if len(ids) == eventPage {
			w.Wake()
		}
	}
	return nil
}

// batchAttempts bounds the formations of one window in one pass: a commit
// that finds the window changed since its read reads it again.
const batchAttempts = 3

// formBatches forms the batch of every closed window. A window whose
// formation fails is logged and skipped, so one receiver's failure does not
// stop the others.
//
// Spec: §7.3.2 (Per-receiver debounce window)
func (w *Worker) formBatches(ctx context.Context) error {
	now := w.now()
	windows, err := w.Store.DueWebhookWindows(ctx, now)
	if err != nil {
		return err
	}
	for _, win := range windows {
		if err := w.formBatch(ctx, win, now); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			log.Printf("webhook: form the batch of receiver %s in tenant %s: %v", win.ReceiverID, win.TenantID, err)
		}
	}
	return nil
}

// formBatch gathers one receiver's window records, and commits the batch in
// place of them, or removes them without a batch when the receiver is gone
// or disabled. The commit applies only while the window holds exactly the
// records read, so a record that another replica stored after the read
// makes this read the window again rather than leave the record for a
// second batch.
func (w *Worker) formBatch(ctx context.Context, win store.WebhookDueWindow, now time.Time) error {
	for range batchAttempts {
		recs, err := w.Store.WebhookWindowRecords(ctx, win.TenantID, win.ReceiverID)
		if err != nil || len(recs) == 0 || !windowClosed(recs, now) {
			// A window that another replica's batch replaced since the due
			// check can hold only the records of the next window, which
			// closes at its own time.
			return err
		}
		ids := make([]string, len(recs))
		for i, r := range recs {
			ids[i] = r.ID
		}
		var batch *store.WebhookDelivery
		r, err := w.Store.GetWebhookReceiver(ctx, win.TenantID, win.ReceiverID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			// A delete removes the receiver's records with it, so this arm
			// runs only when a delete commits between the read of the
			// records and the read of the receiver; the commit below then
			// finds the records gone and stores nothing.
		case err != nil:
			return err
		case !r.Disabled:
			b, err := buildBatch(win.TenantID, win.ReceiverID, recs, now)
			if err != nil {
				return err
			}
			batch = &b
		}
		committed, err := w.Store.CommitWebhookBatch(ctx, win.TenantID, win.ReceiverID, ids, batch)
		if err != nil || committed {
			return err
		}
	}
	return nil
}

// windowClosed reports whether the earliest close time among recs has
// passed at now (§7.3.2: a window closes at the earliest close time among
// its records).
func windowClosed(recs []store.WebhookDelivery, now time.Time) bool {
	earliest := recs[0].CloseAt
	for _, r := range recs[1:] {
		if r.CloseAt.Before(earliest) {
			earliest = r.CloseAt
		}
	}
	return !earliest.After(now)
}

// claim claims due records for the free attempt slots and starts an attempt
// for each.
func (w *Worker) claim(ctx context.Context) error {
	free := cap(w.sem) - len(w.sem)
	if free <= 0 {
		return nil
	}
	now := w.now()
	claimed, err := w.Store.ClaimWebhookDeliveries(ctx, now, now.Add(2*w.attemptTimeout()), free)
	if err != nil {
		return err
	}
	for _, d := range claimed {
		w.sem <- struct{}{}
		d := d
		run := func() {
			defer func() { <-w.sem }()
			w.attempt(d)
		}
		if w.Go == nil {
			go run()
			continue
		}
		if !w.Go("webhook delivery", run) {
			<-w.sem
			log.Printf("webhook: delivery %s of %s (trace %s) to receiver %s not started: the registry stopped; it is attempted again once its claim lapses",
				d.ID, d.EventType, traceOf(d.Body), d.ReceiverID)
		}
	}
	return nil
}

// attempt makes one attempt of d and records its outcome, unless the
// shutdown deadline cut it, in which case it writes nothing and its claim
// lapses.
//
// Spec: §7.3.2 (Delivery), §13.12 (Shutdown)
func (w *Worker) attempt(d store.WebhookDelivery) {
	ctx := w.lifecycle()
	r, err := w.Store.GetWebhookReceiver(ctx, d.TenantID, d.ReceiverID)
	switch {
	case errors.Is(err, store.ErrNotFound) || (err == nil && r.Disabled):
		// A record whose receiver is deleted or disabled is removed without
		// a delivery.
		w.finish(ctx, d, nil)
		return
	case err != nil:
		if ctx.Err() == nil {
			log.Printf("webhook: delivery %s to receiver %s: read the receiver: %v", d.ID, d.ReceiverID, err)
		}
		return
	}
	actx, cancel := context.WithTimeout(ctx, w.attemptTimeout())
	sendErr := w.postOnce(actx, r, d)
	cancel()
	if ctx.Err() != nil {
		log.Printf("webhook: delivery %s of %s (trace %s) to receiver %s stopped at the shutdown deadline before it finished; it is attempted again once its claim lapses",
			d.ID, d.EventType, traceOf(d.Body), d.ReceiverID)
		return
	}
	now := w.now()
	backoff := w.backoff()
	switch {
	case sendErr == nil:
		w.finish(ctx, d, &store.WebhookOutcome{Success: true, At: now})
	case errors.Is(sendErr, ErrUnreachable) && d.Attempts < len(backoff):
		if _, err := w.Store.RescheduleWebhookDelivery(ctx, d, now.Add(backoff[d.Attempts])); err != nil {
			log.Printf("webhook: delivery %s: reschedule: %v", d.ID, err)
		}
	default:
		log.Printf("webhook: delivery %s of %s (trace %s) to receiver %s failed: %v", d.ID, d.EventType, traceOf(d.Body), d.ReceiverID, sendErr)
		w.finish(ctx, d, &store.WebhookOutcome{At: now, MaxFailures: w.maxFailures()})
	}
}

func (w *Worker) finish(ctx context.Context, d store.WebhookDelivery, outcome *store.WebhookOutcome) {
	if _, err := w.Store.FinishWebhookDelivery(ctx, d, outcome); err != nil && ctx.Err() == nil {
		log.Printf("webhook: delivery %s: finish: %v", d.ID, err)
	}
}

// traceOf reads the trace_id of a stored body for a log line.
func traceOf(body []byte) string {
	var b struct {
		TraceID string `json:"trace_id"`
	}
	_ = json.Unmarshal(body, &b)
	return b.TraceID
}
