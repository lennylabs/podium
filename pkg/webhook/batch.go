package webhook

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// buildBatch builds the batch delivery of one closed window from its window
// records, which the store returns ordered by their stored time. Records are
// deduplicated by event type and key: each pair keeps the body of its last
// record in the position of its first. The envelope's trace_id is the first
// record's, its window starts at the earliest stored time, and its end and
// timestamp are now.
//
// Spec: §7.3.2 (Per-receiver debounce window)
func buildBatch(tenantID, receiverID string, recs []store.WebhookDelivery, now time.Time) (store.WebhookDelivery, error) {
	type pair struct{ eventType, key string }
	var order []pair
	latest := map[pair][]byte{}
	for _, r := range recs {
		k := pair{r.EventType, r.DedupKey}
		if _, seen := latest[k]; !seen {
			order = append(order, k)
		}
		latest[k] = r.Body
	}
	events := make([]json.RawMessage, 0, len(order))
	for _, k := range order {
		events = append(events, json.RawMessage(latest[k]))
	}
	now = now.UTC()
	body, err := json.Marshal(map[string]any{
		"event":     "batch",
		"trace_id":  traceOf(recs[0].Body),
		"timestamp": now.Format(time.RFC3339Nano),
		"window": map[string]any{
			"start": recs[0].StoredAt.UTC().Format(time.RFC3339Nano),
			"end":   now.Format(time.RFC3339Nano),
		},
		"count":  len(events),
		"events": events,
	})
	if err != nil {
		return store.WebhookDelivery{}, fmt.Errorf("webhook: encode batch: %w", err)
	}
	return store.WebhookDelivery{
		TenantID:   tenantID,
		ID:         newID(),
		ReceiverID: receiverID,
		Kind:       store.WebhookBatch,
		EventType:  "batch",
		Body:       body,
		StoredAt:   now,
		DueAt:      now,
	}, nil
}
