package webhook

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// recordTimeout bounds the after-commit write of an event record.
const recordTimeout = 10 * time.Second

// RecordedWithChange reports whether the registry records events of
// eventType in the transaction of the change they report, rather than after
// the change commits.
//
// Spec: §7.3.2 (Event records)
func RecordedWithChange(eventType string) bool {
	switch eventType {
	case "artifact.published", "artifact.deprecated", "domain.published",
		"layer.ingested", "layer.history_rewritten":
		return true
	}
	return false
}

// NewEvent builds the event record of one event: the complete single-event
// body {event, trace_id, timestamp, actor, data} with timestamp at, and the
// event's debounce key. actor is always an object, empty when no caller is
// resolved, so the body's schema stays stable.
//
// Spec: §7.3.2 (Event records, Per-receiver debounce window)
func NewEvent(tenantID, eventType, traceID string, actor, data map[string]any, at time.Time) (store.EventRecord, error) {
	at = at.UTC()
	body, err := json.Marshal(singleEventBody(eventType, traceID, at, actor, data))
	if err != nil {
		return store.EventRecord{}, fmt.Errorf("webhook: encode %s: %w", eventType, err)
	}
	return store.EventRecord{
		TenantID:   tenantID,
		ID:         newID(),
		Type:       eventType,
		DedupKey:   DedupKey(eventType, data),
		Body:       body,
		RecordedAt: at,
	}, nil
}

// singleEventBody builds the §7.3.2 single-event body.
func singleEventBody(eventType, traceID string, ts time.Time, actor, data map[string]any) map[string]any {
	if actor == nil {
		actor = map[string]any{}
	}
	return map[string]any{
		"event":     eventType,
		"trace_id":  traceID,
		"timestamp": ts.Format(time.RFC3339Nano),
		"actor":     actor,
		"data":      data,
	}
}

// DedupKey returns the §7.3.2 debounce key of an event: the layer and the
// artifact ID for artifact.published and artifact.deprecated, so the events
// of two copies of one ID stay apart, the layer for layer.ingested and
// layer.history_rewritten, and the domain path for domain.published. Another
// type, or a missing field, keys on the empty string, so such events of one
// type coalesce to one copy per window. The layer and the artifact ID are
// joined by a slash, which no layer ID holds (§4.6 Layer IDs), so the key
// is unambiguous and holds only text a TEXT column stores.
func DedupKey(eventType string, data map[string]any) string {
	field := func(name string) string {
		v, _ := data[name].(string)
		return v
	}
	switch eventType {
	case "artifact.published", "artifact.deprecated":
		return field("layer") + "/" + field("id")
	case "layer.ingested", "layer.history_rewritten":
		return field("layer")
	case "domain.published":
		return field("domain")
	}
	return ""
}

// Record stores the event record of an event whose change has committed, in
// a transaction of its own, and wakes the dispatcher. It serves every event
// type that RecordedWithChange does not name. A write the store refuses is
// logged with the event type, the trace ID, and the tenant, and the event
// reaches no receiver. An event with no tenant is not recorded. The write
// does not end with ctx, because the change has committed, and is bounded by
// its own timeout.
//
// Spec: §7.3.2 (Event records)
func (w *Worker) Record(ctx context.Context, tenantID, eventType, traceID string, actor, data map[string]any) {
	if tenantID == "" {
		return
	}
	ev, err := NewEvent(tenantID, eventType, traceID, actor, data, w.now())
	if err == nil {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
		err = w.Store.RecordWebhookEvents(wctx, ev)
		cancel()
	}
	if err != nil {
		log.Printf("webhook: event %s (trace %s) in tenant %s not recorded: %v", eventType, traceID, tenantID, err)
		return
	}
	w.Wake()
}

// Wake asks the dispatcher for a pass now, such as right after the caller
// committed event records.
func (w *Worker) Wake() {
	w.init()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}
