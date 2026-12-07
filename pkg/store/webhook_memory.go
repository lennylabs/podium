package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"
)

// memWebhooks holds the memory store's §7.3.2 webhook state. Memory.mu
// guards it, so an event record lands under the same lock as the change it
// reports.
type memWebhooks struct {
	receivers  map[string]map[string]WebhookReceiver // tenant → id → receiver
	events     []EventRecord                         // in recording order
	deliveries map[WebhookEventRef]WebhookDelivery   // tenant and delivery ID
}

func newMemWebhooks() memWebhooks {
	return memWebhooks{
		receivers:  map[string]map[string]WebhookReceiver{},
		deliveries: map[WebhookEventRef]WebhookDelivery{},
	}
}

// ErrWebhookEventExists reports an event record whose tenant and ID a stored
// record holds. The memory store refuses it as the SQL stores' primary key
// does, so a write that carries it changes nothing.
var ErrWebhookEventExists = errors.New("store: webhook event record already stored")

// checkEventsLocked refuses events that hold the tenant and ID of a stored
// record, or of another of events, before the write that carries them
// changes anything. The caller holds s.mu.
func (s *Memory) checkEventsLocked(events []EventRecord) error {
	seen := map[WebhookEventRef]bool{}
	for _, e := range s.hooks.events {
		seen[WebhookEventRef{TenantID: e.TenantID, ID: e.ID}] = true
	}
	for _, e := range events {
		if e.ID == "" {
			continue
		}
		k := WebhookEventRef{TenantID: e.TenantID, ID: e.ID}
		if seen[k] {
			return fmt.Errorf("%w: %s", ErrWebhookEventExists, e.ID)
		}
		seen[k] = true
	}
	return nil
}

// addEventsLocked appends events, assigning an ID to each that has none. The
// caller holds s.mu.
func (s *Memory) addEventsLocked(events []EventRecord) {
	for _, e := range events {
		if e.ID == "" {
			e.ID = newEnqueueID()
		}
		e.Body = slices.Clone(e.Body)
		s.hooks.events = append(s.hooks.events, e)
	}
}

// CreateWebhookReceiver implements WebhookStore.
func (s *Memory) CreateWebhookReceiver(_ context.Context, r WebhookReceiver) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	bucket := s.hooks.receivers[r.TenantID]
	if bucket == nil {
		bucket = map[string]WebhookReceiver{}
		s.hooks.receivers[r.TenantID] = bucket
	}
	r.EventFilter = slices.Clone(r.EventFilter)
	bucket[r.ID] = r
	return nil
}

// GetWebhookReceiver implements WebhookStore.
func (s *Memory) GetWebhookReceiver(_ context.Context, tenantID, id string) (WebhookReceiver, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.hooks.receivers[tenantID][id]
	if !ok {
		return WebhookReceiver{}, ErrNotFound
	}
	r.EventFilter = slices.Clone(r.EventFilter)
	return r, nil
}

// ListWebhookReceivers implements WebhookStore.
func (s *Memory) ListWebhookReceivers(_ context.Context, tenantID string) ([]WebhookReceiver, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]WebhookReceiver, 0, len(s.hooks.receivers[tenantID]))
	for _, r := range s.hooks.receivers[tenantID] {
		r.EventFilter = slices.Clone(r.EventFilter)
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// UpdateWebhookReceiver implements WebhookStore.
func (s *Memory) UpdateWebhookReceiver(_ context.Context, tenantID, id string, p WebhookReceiverPatch) (WebhookReceiver, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.hooks.receivers[tenantID][id]
	if !ok {
		return WebhookReceiver{}, ErrNotFound
	}
	r = p.apply(r)
	s.hooks.receivers[tenantID][id] = r
	r.EventFilter = slices.Clone(r.EventFilter)
	return r, nil
}

// apply returns r with the members p names written.
func (p WebhookReceiverPatch) apply(r WebhookReceiver) WebhookReceiver {
	if p.URL != nil {
		r.URL = *p.URL
	}
	if p.Secret != nil {
		r.Secret = *p.Secret
	}
	if p.EventFilter != nil {
		r.EventFilter = slices.Clone(*p.EventFilter)
	}
	if p.Debounce != nil {
		r.Debounce = *p.Debounce
	}
	if p.Disabled != nil {
		r.Disabled = *p.Disabled
		if !*p.Disabled {
			r.FailureCount = 0
		}
	}
	return r
}

// DeleteWebhookReceiver implements WebhookStore.
func (s *Memory) DeleteWebhookReceiver(_ context.Context, tenantID, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.hooks.receivers[tenantID], id)
	for k, d := range s.hooks.deliveries {
		if d.TenantID == tenantID && d.ReceiverID == id {
			delete(s.hooks.deliveries, k)
		}
	}
	return nil
}

// RecordWebhookEvents implements WebhookStore.
func (s *Memory) RecordWebhookEvents(_ context.Context, events ...EventRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkEventsLocked(events); err != nil {
		return err
	}
	s.addEventsLocked(events)
	return nil
}

// ListWebhookEvents implements WebhookStore.
func (s *Memory) ListWebhookEvents(_ context.Context, limit int) ([]WebhookEventRef, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]WebhookEventRef, 0, len(s.hooks.events))
	for _, e := range s.hooks.events {
		if limit > 0 && len(out) == limit {
			break
		}
		out = append(out, WebhookEventRef{TenantID: e.TenantID, ID: e.ID})
	}
	return out, nil
}

// WebhookEventTenants implements WebhookStore.
func (s *Memory) WebhookEventTenants(_ context.Context) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, e := range s.hooks.events {
		if !seen[e.TenantID] {
			seen[e.TenantID] = true
			out = append(out, e.TenantID)
		}
	}
	sort.Strings(out)
	return out, nil
}

// ListTenantWebhookEvents implements WebhookStore.
func (s *Memory) ListTenantWebhookEvents(_ context.Context, tenantID string, limit int) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, e := range s.hooks.events {
		if e.TenantID != tenantID {
			continue
		}
		if limit > 0 && len(out) == limit {
			break
		}
		out = append(out, e.ID)
	}
	return out, nil
}

// ExpandWebhookEvents implements WebhookStore.
func (s *Memory) ExpandWebhookEvents(_ context.Context, tenantID string, eventIDs []string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	receivers := s.hooks.receivers[tenantID]
	stored := 0
	for _, id := range eventIDs {
		i := slices.IndexFunc(s.hooks.events, func(e EventRecord) bool { return e.TenantID == tenantID && e.ID == id })
		if i < 0 {
			continue
		}
		ev := s.hooks.events[i]
		s.hooks.events = slices.Delete(s.hooks.events, i, i+1)
		for _, r := range receivers {
			if r.Disabled || !r.Matches(ev.Type) {
				continue
			}
			d := deliveryFor(ev, r)
			s.hooks.deliveries[WebhookEventRef{TenantID: tenantID, ID: d.ID}] = d
			stored++
		}
	}
	return stored, nil
}

// deliveryFor returns the delivery record an expansion stores for ev and r:
// a window record when r has a debounce window, closing at ev's recorded
// time plus the window, and a single-event record otherwise.
//
// Spec: §7.3.2 (Expansion, Per-receiver debounce window)
func deliveryFor(ev EventRecord, r WebhookReceiver) WebhookDelivery {
	d := WebhookDelivery{
		TenantID:   ev.TenantID,
		ID:         newEnqueueID(),
		ReceiverID: r.ID,
		Kind:       WebhookSingle,
		EventType:  ev.Type,
		DedupKey:   ev.DedupKey,
		Body:       slices.Clone(ev.Body),
		StoredAt:   ev.RecordedAt,
		DueAt:      ev.RecordedAt,
	}
	if r.Debounce > 0 {
		d.Kind = WebhookWindow
		d.CloseAt = ev.RecordedAt.Add(r.Debounce)
	}
	return d
}

// DueWebhookWindows implements WebhookStore.
func (s *Memory) DueWebhookWindows(_ context.Context, now time.Time) ([]WebhookDueWindow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	earliest := map[WebhookDueWindow]time.Time{}
	for _, d := range s.hooks.deliveries {
		if d.Kind != WebhookWindow {
			continue
		}
		k := WebhookDueWindow{TenantID: d.TenantID, ReceiverID: d.ReceiverID}
		if t, ok := earliest[k]; !ok || d.CloseAt.Before(t) {
			earliest[k] = d.CloseAt
		}
	}
	var out []WebhookDueWindow
	for k, t := range earliest {
		if !t.After(now) {
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TenantID != out[j].TenantID {
			return out[i].TenantID < out[j].TenantID
		}
		return out[i].ReceiverID < out[j].ReceiverID
	})
	return out, nil
}

// WebhookWindowRecords implements WebhookStore.
func (s *Memory) WebhookWindowRecords(_ context.Context, tenantID, receiverID string) ([]WebhookDelivery, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []WebhookDelivery
	for _, d := range s.hooks.deliveries {
		if d.Kind == WebhookWindow && d.TenantID == tenantID && d.ReceiverID == receiverID {
			d.Body = slices.Clone(d.Body)
			out = append(out, d)
		}
	}
	sortByStored(out)
	return out, nil
}

// sortByStored orders records by their stored time, then by ID.
func sortByStored(ds []WebhookDelivery) {
	sort.Slice(ds, func(i, j int) bool {
		if !ds[i].StoredAt.Equal(ds[j].StoredAt) {
			return ds[i].StoredAt.Before(ds[j].StoredAt)
		}
		return ds[i].ID < ds[j].ID
	})
}

// CommitWebhookBatch implements WebhookStore.
func (s *Memory) CommitWebhookBatch(_ context.Context, tenantID, receiverID string, windowIDs []string, batch *WebhookDelivery) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	named := map[string]bool{}
	for _, id := range windowIDs {
		named[id] = true
	}
	held := 0
	for _, d := range s.hooks.deliveries {
		if d.Kind == WebhookWindow && d.TenantID == tenantID && d.ReceiverID == receiverID {
			if !named[d.ID] {
				return false, nil
			}
			held++
		}
	}
	if held != len(named) {
		return false, nil
	}
	for _, id := range windowIDs {
		delete(s.hooks.deliveries, WebhookEventRef{TenantID: tenantID, ID: id})
	}
	if batch != nil {
		b := *batch
		b.Body = slices.Clone(b.Body)
		s.hooks.deliveries[WebhookEventRef{TenantID: b.TenantID, ID: b.ID}] = b
	}
	return true, nil
}

// ClaimWebhookDeliveries implements WebhookStore.
func (s *Memory) ClaimWebhookDeliveries(_ context.Context, now, until time.Time, limit int) ([]WebhookDelivery, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var due []WebhookDelivery
	for _, d := range s.hooks.deliveries {
		if d.Kind == WebhookWindow || d.DueAt.After(now) || d.ClaimUntil.After(now) {
			continue
		}
		due = append(due, d)
	}
	sort.Slice(due, func(i, j int) bool {
		if !due[i].DueAt.Equal(due[j].DueAt) {
			return due[i].DueAt.Before(due[j].DueAt)
		}
		return due[i].ID < due[j].ID
	})
	if limit > 0 && len(due) > limit {
		due = due[:limit]
	}
	token := newEnqueueID()
	for i := range due {
		due[i].ClaimToken, due[i].ClaimUntil = token, until
		s.hooks.deliveries[WebhookEventRef{TenantID: due[i].TenantID, ID: due[i].ID}] = due[i]
		due[i].Body = slices.Clone(due[i].Body)
	}
	return due, nil
}

// heldLocked reports whether the stored record of d still holds d's claim.
func (s *Memory) heldLocked(d WebhookDelivery) bool {
	cur, ok := s.hooks.deliveries[WebhookEventRef{TenantID: d.TenantID, ID: d.ID}]
	return ok && cur.ClaimToken == d.ClaimToken
}

// FinishWebhookDelivery implements WebhookStore.
func (s *Memory) FinishWebhookDelivery(_ context.Context, d WebhookDelivery, outcome *WebhookOutcome) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.heldLocked(d) {
		return false, nil
	}
	delete(s.hooks.deliveries, WebhookEventRef{TenantID: d.TenantID, ID: d.ID})
	r, ok := s.hooks.receivers[d.TenantID][d.ReceiverID]
	if outcome == nil || !ok {
		return true, nil
	}
	if outcome.Success {
		r.FailureCount = 0
		r.LastDelivery = outcome.At
	} else {
		r.FailureCount++
		r.LastFailure = outcome.At
		if outcome.MaxFailures > 0 && r.FailureCount >= outcome.MaxFailures {
			r.Disabled = true
		}
	}
	s.hooks.receivers[d.TenantID][d.ReceiverID] = r
	return true, nil
}

// RescheduleWebhookDelivery implements WebhookStore.
func (s *Memory) RescheduleWebhookDelivery(_ context.Context, d WebhookDelivery, due time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.heldLocked(d) {
		return false, nil
	}
	k := WebhookEventRef{TenantID: d.TenantID, ID: d.ID}
	cur := s.hooks.deliveries[k]
	cur.Attempts++
	cur.DueAt = due
	cur.ClaimToken, cur.ClaimUntil = "", time.Time{}
	s.hooks.deliveries[k] = cur
	return true, nil
}
