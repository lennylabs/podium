package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"time"
)

// ChangeEvent is one event of the §7.6 change-event log. The log is the one
// record every replica that shares the metadata store delivers the change-event
// stream from, so a subscriber connected to any replica receives the events
// every replica published, in Seq order.
//
// Spec: §7.6 (Change-event stream)
type ChangeEvent struct {
	// Seq is the store order of the event. The store assigns it when it
	// records the event, in commit order, and never reuses a value, so a
	// reader that has read every event up to Seq has missed none before it.
	// It never reaches a client.
	Seq int64
	// ID is the event's wire `id`: 32 lowercase hexadecimal characters drawn
	// from a cryptographically secure source. It carries no store order, so the
	// IDs a subscriber receives disclose nothing of the events withheld from it.
	ID string
	// TenantID is the tenant the event belongs to. The log holds no event
	// without a tenant.
	TenantID string
	// Type is the event name, such as artifact.published.
	Type    string
	TraceID string
	// RecordedAt is the time the publishing replica recorded the event. It is
	// the event's wire `timestamp` and the time retention compares.
	RecordedAt time.Time
	// Actor, Data, and Scope are JSON documents: the §7.3.2 actor object, the
	// event payload, and the publisher's description of what the event
	// concerns, which the stream's visibility evaluation reads.
	Actor json.RawMessage
	Data  json.RawMessage
	Scope json.RawMessage
}

// ChangeEventLog is the §7.6 change-event log a RegistryStore holds.
//
// Spec: §7.6 (Change-event stream), §9.1
type ChangeEventLog interface {
	// RecordChangeEvent appends ev and returns the Seq the store assigned.
	// Events recorded by concurrent callers, on this process or another one
	// that shares the store, become visible to readers in Seq order.
	RecordChangeEvent(ctx context.Context, ev ChangeEvent) (int64, error)
	// ChangeEventHead returns the Seq of the latest recorded event, or the
	// retention floor when it is later, so every event recorded afterwards
	// carries a larger Seq.
	ChangeEventHead(ctx context.Context) (int64, error)
	// LookupChangeEvent returns the Seq of the retained event with id in
	// tenantID. ok is false when the log retains no such event.
	LookupChangeEvent(ctx context.Context, tenantID, id string) (seq int64, ok bool, err error)
	// ListChangeEvents returns up to limit retained events with a Seq above
	// after, in Seq order. An empty tenantID lists every tenant's events.
	ListChangeEvents(ctx context.Context, tenantID string, after int64, limit int) ([]ChangeEvent, error)
	// ChangeEventFloor returns the largest Seq retention has deleted, or 0.
	// Every retained event has a larger Seq.
	ChangeEventFloor(ctx context.Context) (int64, error)
	// DeleteChangeEventsBefore deletes the events recorded before cutoff
	// together with every event recorded before them, raises the floor to the
	// largest Seq it deleted, and returns the number deleted. It deletes a
	// prefix of the log in Seq order, so it is idempotent, and two processes
	// that run it at the same time leave what one run leaves.
	DeleteChangeEventsBefore(ctx context.Context, cutoff time.Time) (int, error)
	// RedactChangeEventActors replaces identity with replacement in the
	// `email` and `forwarded_user` members of the actor of each retained event
	// of tenantID, and returns the number of events it changed.
	RedactChangeEventActors(ctx context.Context, tenantID, identity, replacement string) (int, error)
}

// ChangeEventIDPattern is the form of a §7.6 event ID.
//
// Spec: §7.6 (Event ID)
var ChangeEventIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// NewChangeEventID draws a §7.6 event ID.
func NewChangeEventID() string { return newEnqueueID() }

// ErrInvalidChangeEvent reports an event the log refuses to record.
var ErrInvalidChangeEvent = errors.New("store: invalid change event")

// validateChangeEvent refuses an event without a tenant, a type, or a valid ID,
// and fills the JSON documents a caller left empty.
func validateChangeEvent(ev ChangeEvent) (ChangeEvent, error) {
	switch {
	case ev.TenantID == "":
		return ev, fmt.Errorf("%w: no tenant", ErrInvalidChangeEvent)
	case ev.Type == "":
		return ev, fmt.Errorf("%w: no type", ErrInvalidChangeEvent)
	case !ChangeEventIDPattern.MatchString(ev.ID):
		return ev, fmt.Errorf("%w: id %q", ErrInvalidChangeEvent, ev.ID)
	}
	for _, doc := range []*json.RawMessage{&ev.Actor, &ev.Data, &ev.Scope} {
		if len(*doc) == 0 {
			*doc = json.RawMessage(`{}`)
		}
	}
	ev.RecordedAt = ev.RecordedAt.UTC()
	return ev, nil
}

// redactActor returns actor with identity replaced in its email and
// forwarded_user members, and whether it changed anything.
func redactActor(actor json.RawMessage, identity, replacement string) (json.RawMessage, bool, error) {
	var m map[string]any
	if err := json.Unmarshal(actor, &m); err != nil {
		return actor, false, fmt.Errorf("store: decode change event actor: %w", err)
	}
	changed := false
	for _, k := range []string{"email", "forwarded_user"} {
		if v, ok := m[k].(string); ok && v == identity {
			m[k] = replacement
			changed = true
		}
	}
	if !changed {
		return actor, false, nil
	}
	out, err := json.Marshal(m)
	return out, true, err
}

// memChangeEvents is the Memory store's change-event log. mu guards events,
// next, and floor; it is separate from Memory.mu because no other part of the
// store reads the log.
type memChangeEvents struct {
	mu     sync.Mutex
	events []ChangeEvent
	next   int64
	floor  int64
}

// RecordChangeEvent appends ev under the log's mutex.
func (s *Memory) RecordChangeEvent(_ context.Context, ev ChangeEvent) (int64, error) {
	ev, err := validateChangeEvent(ev)
	if err != nil {
		return 0, err
	}
	l := &s.changeEvents
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, e := range l.events {
		if e.ID == ev.ID {
			return 0, fmt.Errorf("%w: duplicate id", ErrInvalidChangeEvent)
		}
	}
	l.next++
	ev.Seq = l.next
	l.events = append(l.events, ev)
	return ev.Seq, nil
}

// ChangeEventHead returns the latest Seq, or the floor when the log is empty.
func (s *Memory) ChangeEventHead(context.Context) (int64, error) {
	l := &s.changeEvents
	l.mu.Lock()
	defer l.mu.Unlock()
	return max(l.next, l.floor), nil
}

// LookupChangeEvent finds a retained event by tenant and ID.
func (s *Memory) LookupChangeEvent(_ context.Context, tenantID, id string) (int64, bool, error) {
	l := &s.changeEvents
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, e := range l.events {
		if e.ID == id && e.TenantID == tenantID {
			return e.Seq, true, nil
		}
	}
	return 0, false, nil
}

// ListChangeEvents returns retained events after the given Seq.
func (s *Memory) ListChangeEvents(_ context.Context, tenantID string, after int64, limit int) ([]ChangeEvent, error) {
	l := &s.changeEvents
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []ChangeEvent
	for _, e := range l.events {
		if limit > 0 && len(out) == limit {
			break
		}
		if e.Seq > after && (tenantID == "" || e.TenantID == tenantID) {
			out = append(out, e)
		}
	}
	return out, nil
}

// ChangeEventFloor returns the largest deleted Seq.
func (s *Memory) ChangeEventFloor(context.Context) (int64, error) {
	l := &s.changeEvents
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.floor, nil
}

// DeleteChangeEventsBefore deletes the expired prefix of the log.
func (s *Memory) DeleteChangeEventsBefore(_ context.Context, cutoff time.Time) (int, error) {
	l := &s.changeEvents
	l.mu.Lock()
	defer l.mu.Unlock()
	cut := -1
	for i, e := range l.events {
		if e.RecordedAt.Before(cutoff) {
			cut = i
		}
	}
	if cut < 0 {
		return 0, nil
	}
	l.floor = max(l.floor, l.events[cut].Seq)
	l.events = append([]ChangeEvent(nil), l.events[cut+1:]...)
	return cut + 1, nil
}

// RedactChangeEventActors rewrites the matching actors of a tenant's events.
func (s *Memory) RedactChangeEventActors(_ context.Context, tenantID, identity, replacement string) (int, error) {
	l := &s.changeEvents
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for i, e := range l.events {
		if e.TenantID != tenantID {
			continue
		}
		actor, changed, err := redactActor(e.Actor, identity, replacement)
		if err != nil {
			return n, err
		}
		if changed {
			l.events[i].Actor = actor
			n++
		}
	}
	return n, nil
}
