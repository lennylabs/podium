package store

import (
	"context"
	"time"
)

// WebhookReceiver is one §7.3.2 outbound webhook receiver of a tenant. The
// store keeps every tenant's receivers, so every replica that shares the
// store lists and delivers to the same ones.
//
// Spec: §7.3.2 (Receiver storage)
type WebhookReceiver struct {
	TenantID     string
	ID           string
	URL          string
	Secret       string
	EventFilter  []string
	Disabled     bool
	FailureCount int
	LastDelivery time.Time
	LastFailure  time.Time
	CreatedAt    time.Time
	// Debounce is the receiver's trailing window; zero delivers each event
	// on its own.
	Debounce time.Duration
}

// Matches reports whether the receiver's event filter accepts an event of
// eventType. An empty filter accepts every event.
func (r WebhookReceiver) Matches(eventType string) bool {
	if len(r.EventFilter) == 0 {
		return true
	}
	for _, t := range r.EventFilter {
		if t == eventType {
			return true
		}
	}
	return false
}

// WebhookReceiverPatch names the members an update writes. A nil member is
// left as stored. Re-enabling a receiver (Disabled pointing at false) also
// resets its failure count.
//
// Spec: §7.3.2 (Receiver storage)
type WebhookReceiverPatch struct {
	URL         *string
	Secret      *string
	EventFilter *[]string
	Disabled    *bool
	Debounce    *time.Duration
}

// EventRecord is one §7.3.2 event the registry recorded for its outbound
// receivers. Body holds the complete single-event body, whose timestamp is
// RecordedAt. DedupKey is the event's debounce key. An empty ID is assigned
// by the store.
//
// Spec: §7.3.2 (Event records)
type EventRecord struct {
	TenantID   string
	ID         string
	Type       string
	DedupKey   string
	Body       []byte
	RecordedAt time.Time
}

// WebhookEventRef names one stored event record.
type WebhookEventRef struct {
	TenantID string
	ID       string
}

// Kinds of a webhook delivery record.
const (
	// WebhookSingle is a single-event delivery.
	WebhookSingle = "single"
	// WebhookWindow is an event held in a receiver's debounce window; it is
	// never delivered on its own.
	WebhookWindow = "window"
	// WebhookBatch is the batch delivery of a closed window.
	WebhookBatch = "batch"
)

// WebhookDelivery is one §7.3.2 delivery record. ID is the delivery ID every
// attempt sends. StoredAt is the recorded time of the record's event, and of
// a batch the time the batch was formed. CloseAt is set on a window record.
// ClaimToken identifies the claim a replica holds on the record.
//
// Spec: §7.3.2 (Expansion, Delivery, Per-receiver debounce window)
type WebhookDelivery struct {
	TenantID   string
	ID         string
	ReceiverID string
	Kind       string
	EventType  string
	DedupKey   string
	Body       []byte
	StoredAt   time.Time
	CloseAt    time.Time
	Attempts   int
	DueAt      time.Time
	ClaimToken string
	ClaimUntil time.Time
}

// WebhookDueWindow names a receiver whose debounce window has closed.
type WebhookDueWindow struct {
	TenantID   string
	ReceiverID string
}

// WebhookOutcome is the result a finished delivery records on its receiver.
// A success resets the failure count and stamps LastDelivery; a failure adds
// one to the count, stamps LastFailure, and disables the receiver when the
// count reaches MaxFailures.
type WebhookOutcome struct {
	Success     bool
	At          time.Time
	MaxFailures int
}

// WebhookStore keeps the §7.3.2 outbound webhook receivers, event records,
// and delivery records of every tenant. Every receiver method is scoped to
// one tenant. The event and delivery methods that take no tenant read every
// tenant's records, for the expansion and delivery that any replica runs.
//
// Spec: §7.3.2, §9.1
type WebhookStore interface {
	// CreateWebhookReceiver stores r.
	CreateWebhookReceiver(ctx context.Context, r WebhookReceiver) error
	// GetWebhookReceiver returns the receiver or ErrNotFound.
	GetWebhookReceiver(ctx context.Context, tenantID, id string) (WebhookReceiver, error)
	// ListWebhookReceivers returns the tenant's receivers ordered by ID.
	ListWebhookReceivers(ctx context.Context, tenantID string) ([]WebhookReceiver, error)
	// UpdateWebhookReceiver writes the members p names in one statement and
	// returns the stored receiver, or ErrNotFound.
	UpdateWebhookReceiver(ctx context.Context, tenantID, id string, p WebhookReceiverPatch) (WebhookReceiver, error)
	// DeleteWebhookReceiver removes the receiver and its delivery records. A
	// missing receiver is no error.
	DeleteWebhookReceiver(ctx context.Context, tenantID, id string) error

	// RecordWebhookEvents stores events in one transaction of their own.
	RecordWebhookEvents(ctx context.Context, events ...EventRecord) error
	// ListWebhookEvents returns up to limit stored event records of every
	// tenant, oldest first.
	ListWebhookEvents(ctx context.Context, limit int) ([]WebhookEventRef, error)
	// WebhookEventTenants returns the tenants that hold stored event records,
	// ordered by ID, so the dispatcher expands each tenant's records on their
	// own and one tenant's records cannot crowd out another's.
	WebhookEventTenants(ctx context.Context) ([]string, error)
	// ListTenantWebhookEvents returns the IDs of up to limit stored event
	// records of one tenant, oldest first.
	ListTenantWebhookEvents(ctx context.Context, tenantID string, limit int) ([]string, error)
	// ExpandWebhookEvents expands the named event records of one tenant in
	// one transaction: for each record it removes, it stores a delivery
	// record for every enabled receiver of the tenant whose filter matches.
	// A record another expansion removed first is skipped. It returns the
	// number of delivery records stored.
	ExpandWebhookEvents(ctx context.Context, tenantID string, eventIDs []string) (int, error)

	// DueWebhookWindows returns the receivers whose earliest window record
	// closes at or before now.
	DueWebhookWindows(ctx context.Context, now time.Time) ([]WebhookDueWindow, error)
	// WebhookWindowRecords returns the window records of one receiver,
	// ordered by their stored time.
	WebhookWindowRecords(ctx context.Context, tenantID, receiverID string) ([]WebhookDelivery, error)
	// CommitWebhookBatch removes the named window records and stores batch,
	// when batch is not nil, in one transaction. The transaction gathers the
	// receiver's window records itself, and it stores nothing and reports
	// false unless they are exactly the named ones, so a window record
	// committed before the batch's transaction is in the batch, or the
	// caller reads the window again.
	CommitWebhookBatch(ctx context.Context, tenantID, receiverID string, windowIDs []string, batch *WebhookDelivery) (bool, error)

	// ClaimWebhookDeliveries claims up to limit single and batch records of
	// every tenant that are due at now and hold no claim in force, until
	// until, under a new claim token, and returns them.
	ClaimWebhookDeliveries(ctx context.Context, now, until time.Time, limit int) ([]WebhookDelivery, error)
	// FinishWebhookDelivery removes d while it holds d.ClaimToken and, with
	// an outcome, records the outcome on d's receiver in the same
	// transaction. It reports false, and writes nothing, when a later claim
	// replaced d's.
	FinishWebhookDelivery(ctx context.Context, d WebhookDelivery, outcome *WebhookOutcome) (bool, error)
	// RescheduleWebhookDelivery counts one more attempt on d, makes it due
	// at due, and releases its claim, while it holds d.ClaimToken.
	RescheduleWebhookDelivery(ctx context.Context, d WebhookDelivery, due time.Time) (bool, error)
}
