package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/webhook"
)

// registryEvent is the on-the-wire form clients see (§7.6 + the TS SDK's
// RegistryEvent type). The fields are intentionally permissive: callers add
// or remove keys as the registry-side surface evolves without breaking older
// subscribers.
type registryEvent struct {
	Event     string         `json:"event"`
	ID        string         `json:"id,omitempty"`
	TraceID   string         `json:"trace_id,omitempty"`
	Timestamp string         `json:"timestamp,omitempty"`
	Actor     map[string]any `json:"actor,omitempty"`
	Data      map[string]any `json:"data,omitempty"`
	// audience decides which stream subscribers receive the event. It is
	// unexported, so encoding/json never writes it. A nil audience reaches
	// no subscriber.
	audience *core.EventAudience
}

// SetHeartbeatForTesting overrides the per-connection heartbeat
// interval. Test-only: production code uses the 30s default.
func (s *Server) SetHeartbeatForTesting(d time.Duration) {
	if d > 0 {
		s.events.heartbeat = d
	}
}

// SetEventBufferForTesting overrides the number of live events one stream
// holds before it falls behind and reads from the change-event log. Test-only:
// production code uses defaultEventBuffer.
func (s *Server) SetEventBufferForTesting(n int) {
	s.events.buffer = max(n, 0)
}

// WithChangeEventPollInterval sets how often the replica reads the §7.6
// change-event log for the events other replicas recorded
// (PODIUM_CHANGE_EVENT_POLL_INTERVAL, §13.12). A value of zero or less keeps
// the default.
//
// Spec: §13.12 (Change events)
func WithChangeEventPollInterval(d time.Duration) Option {
	return func(s *Server) {
		if d > 0 {
			s.events.pollInterval = d
		}
	}
}

// EndEventStreams ends every open §7.6 change-event stream after the line it
// is writing, and from then on refuses a stream request with 503
// registry.unavailable. The registry calls it when its drain delay begins, so
// subscribers reconnect through the load balancer to another replica and
// resume with after while this one is still serving other requests.
//
// Spec: §7.6 (Stop), §13.12 (Shutdown)
func (s *Server) EndEventStreams() { s.events.stop() }

// EventFeedExited returns a channel that closes when the replica's
// change-event feed has returned. The shutdown waits on it, within its
// deadline, before it closes the store, so no read of the log outlives the
// store while the registry is within its time.
//
// Spec: §13.12 (Shutdown)
func (s *Server) EventFeedExited() <-chan struct{} { return s.events.feedExited() }

// handleEvents serves §7.6 GET /v1/events?type=...&after=... as a JSON Lines
// stream delivered from the change-event log. The connection stays open until
// the client disconnects or the writer fails.
//
// Spec: §7.6 (Change-event stream)
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "registry.unavailable",
			"streaming not supported")
		return
	}
	if s.events.isStopped() {
		writeStopping(w)
		return
	}
	q := r.URL.Query()
	after := q.Get("after")
	if q.Has("after") && !store.ChangeEventIDPattern.MatchString(after) {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument",
			"after must be the id of a change event: 32 lowercase hexadecimal characters")
		return
	}
	// Spec: §7.6 — the subscriber's identity and tenant are resolved once,
	// when the stream opens; each event re-reads the stored layer visibility
	// and SCIM groups it needs.
	st := &eventStream{
		s:      s,
		w:      w,
		flush:  flusher.Flush,
		enc:    json.NewEncoder(w),
		id:     s.identity(r),
		tenant: s.core.TenantFor(r.Context()),
		filter: eventFilter(q["type"]),
	}
	// Spec: §7.6 (Stop), §13.12 (Shutdown) — the stream's context ends when
	// the registry stops, which cuts a read of the log or of the visibility
	// that is still running, and the stop also sets a past write deadline,
	// so a write blocked on a client that stopped reading returns. Each loop
	// checks for the stop before its next line, so the stream ends after the
	// line it is writing.
	ctx, endStream := context.WithCancel(r.Context())
	defer endStream()
	go st.endOnStop(ctx, endStream, http.NewResponseController(w))
	// The subscription is registered before the starting point is read, so
	// every event the feed dispatches after the starting point reaches it.
	sub, pos, cancel, err := s.events.subscribe(ctx, st.tenant, st.filter)
	if errors.Is(err, errEventsStopped) {
		writeStopping(w)
		return
	}
	if err != nil {
		writeLogUnavailable(w, r, err)
		return
	}
	defer cancel()
	backlog, resync, err := st.start(ctx, after, pos)
	if err != nil {
		writeLogUnavailable(w, r, err)
		return
	}

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", privateRevalidateCacheControl) // §7.2 Response caching
	w.Header().Set("X-Accel-Buffering", "no")                      // disable nginx buffering
	w.WriteHeader(http.StatusOK)
	// The starting point is fixed above, so once the client observes the 200
	// every event recorded afterwards reaches this stream (§7.6 Start).
	flusher.Flush()
	if resync && !st.write(registryEvent{Event: "_resync"}) {
		return
	}
	if backlog && !st.catchUp(ctx, sub) {
		return
	}
	st.serve(ctx, sub)
}

// writeStopping refuses a stream request once the registry has stopped.
//
// Spec: §7.6 (Stop)
func writeStopping(w http.ResponseWriter) {
	writeError(w, http.StatusServiceUnavailable, "registry.unavailable",
		"the registry is stopping; reconnect to another replica and resume with after")
}

// writeLogUnavailable answers a stream whose starting point the change-event
// log could not supply with 503 registry.unavailable, before any stream opens.
//
// Spec: §7.6 (Store reads)
func writeLogUnavailable(w http.ResponseWriter, r *http.Request, err error) {
	writeInternalError(w, r, http.StatusServiceUnavailable, "registry.unavailable", err)
}

// endOnStop waits for the registry's stop, or for the stream to end, and on
// the stop ends the stream's context and sets a write deadline in the past.
// A writer that supports no deadline still ends after its current write.
func (st *eventStream) endOnStop(ctx context.Context, endStream context.CancelFunc, rc *http.ResponseController) {
	select {
	case <-ctx.Done():
	case <-st.s.events.stopped:
		endStream()
		_ = rc.SetWriteDeadline(time.Now())
	}
}

// ended reports whether the stream must stop before its next line: its
// client left or the registry stopped.
func (st *eventStream) ended(ctx context.Context) bool {
	return ctx.Err() != nil || st.s.events.isStopped()
}

// eventFilter returns the set of requested event types; empty means every
// type.
func eventFilter(types []string) map[string]bool {
	filter := map[string]bool{}
	for _, t := range types {
		if t != "" {
			filter[t] = true
		}
	}
	return filter
}

// eventStream is one open /v1/events response.
type eventStream struct {
	s      *Server
	w      http.ResponseWriter
	flush  func()
	enc    *json.Encoder
	id     layer.Identity
	tenant string
	filter map[string]bool
	// last is the Seq of the last event this stream has passed, delivered or
	// withheld. An event at or below it is never delivered again.
	last int64
}

// start fixes the stream's starting point. Without after the stream starts
// at the log's head; with an after that the log retains for the tenant it
// starts at that event and reads the events after it from the log first
// (backlog); otherwise it starts at the head and sends _resync.
//
// Spec: §7.6 (Start, Resume)
func (st *eventStream) start(ctx context.Context, after string, pos int64) (backlog, resync bool, err error) {
	logs := st.s.events.log
	if after != "" {
		seq, ok, err := logs.LookupChangeEvent(ctx, st.tenant, after)
		if err != nil {
			return false, false, err
		}
		if ok {
			st.last = seq
			return true, false, nil
		}
		resync = true
	}
	head, _, err := logs.ChangeEventBounds(ctx)
	st.last = max(head, pos)
	return false, resync, err
}

// serve delivers live events, catches up from the log when the stream fell
// behind, and sends the keepalive, until the client leaves or a write fails.
// At each keepalive a stream that has taken every event the feed sent it moves
// its position to the feed's, so a stream whose tenant is quiet does not fall
// below the floor while it is open.
func (st *eventStream) serve(ctx context.Context, sub *eventSubscription) {
	heartbeat := time.NewTicker(st.s.events.heartbeat)
	defer heartbeat.Stop()
	for ok := true; ok && !st.ended(ctx); {
		select {
		case <-ctx.Done():
			return
		case fe := <-sub.ch:
			ok = st.live(ctx, fe)
		case <-sub.lag:
			ok = st.catchUp(ctx, sub)
		case <-heartbeat.C:
			st.last = st.s.events.position(sub, st.last)
			ok = st.write(registryEvent{Event: "_heartbeat"})
		}
	}
}

// live delivers one dispatched event unless the stream has already passed it.
// It returns false only when the write failed.
func (st *eventStream) live(ctx context.Context, fe feedEvent) bool {
	if fe.seq <= st.last {
		return true
	}
	st.last = fe.seq
	return st.deliver(ctx, fe.ev)
}

// catchUp rejoins the feed and reads the tenant's events after the stream's
// position from the log, each evaluated for this subscriber at its delivery.
// It reads until a page is short, and then the stream has every event of its
// tenant up to the feed's position at the rejoin, so its position moves
// there; the events after it reach the stream live, or a later catch-up when
// the stream falls behind again. It returns false when a write failed or the
// client left. A failed read of the log waits one poll interval and reads
// again (§7.6 Store reads).
//
// Spec: §7.6 (Resume, Slow subscribers)
func (st *eventStream) catchUp(ctx context.Context, sub *eventSubscription) bool {
	target := st.s.events.rejoin(sub)
	for !st.ended(ctx) {
		page, resync, err := st.readBacklog(ctx)
		var ok bool
		switch {
		case err != nil:
			ok = st.wait(ctx)
		case resync:
			ok = st.write(registryEvent{Event: "_resync"})
		default:
			ok = st.deliverPage(ctx, page)
			if ok && len(page) < changeEventPage {
				st.last = max(st.last, target)
				return true
			}
		}
		if !ok {
			return false
		}
	}
	return false
}

// readBacklog reads the next page of the tenant's events after the stream's
// position. It reads the floor after the page: the floor only rises, and it
// rises in the transaction that deletes, so a floor above the position means
// retention deleted an event the stream had not passed, before or during the
// read. The page is then discarded, resync is reported, and the position
// moves to the head.
func (st *eventStream) readBacklog(ctx context.Context) (page []store.ChangeEvent, resync bool, err error) {
	logs := st.s.events.log
	page, err = logs.ListChangeEvents(ctx, st.tenant, st.last, changeEventPage)
	if err != nil {
		return nil, false, err
	}
	head, floor, err := logs.ChangeEventBounds(ctx)
	if err == nil && floor > st.last {
		st.last = max(head, st.last)
		return nil, true, nil
	}
	return page, false, err
}

// deliverPage delivers the page's events the stream's filter takes and moves
// the stream past every event of the page.
func (st *eventStream) deliverPage(ctx context.Context, page []store.ChangeEvent) bool {
	for _, rec := range page {
		if st.ended(ctx) {
			return false
		}
		st.last = rec.Seq
		if (len(st.filter) == 0 || st.filter[rec.Type]) && !st.deliver(ctx, st.s.decodeChangeEvent(rec)) {
			return false
		}
	}
	return true
}

// wait pauses one poll interval, or returns false when ctx ends first.
func (st *eventStream) wait(ctx context.Context) bool {
	t := time.NewTimer(st.s.events.pollInterval)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// deliver writes ev when the §7.6 visibility rule admits it for this
// subscriber. It returns false only when the write failed.
func (st *eventStream) deliver(ctx context.Context, ev registryEvent) bool {
	ev, ok := st.s.deliverable(ctx, ev, st.id, st.tenant)
	if !ok {
		return true
	}
	return st.write(ev)
}

// write encodes one line and flushes it.
func (st *eventStream) write(ev registryEvent) bool {
	err := st.enc.Encode(ev)
	st.flush()
	return err == nil
}

// deliverable applies the §7.6 visibility rule to one dequeued event for
// the subscriber id routed to tenant. An event with no audience, or one the
// audience withholds, is not delivered and leaves no trace on the stream. A
// reorder is rewritten so its `layer` value names only the layers this
// subscriber can see, on a copy of the payload because every subscriber of
// the replica shares the dispatched map.
//
// ctx is the subscriber's request context. Evaluating under it keeps a read
// that failed because this subscriber disconnected out of the event's shared
// memo, so the next subscriber reads again.
//
// Spec: §7.6
func (s *Server) deliverable(ctx context.Context, ev registryEvent, id layer.Identity, tenant string) (registryEvent, bool) {
	if ev.audience == nil {
		return ev, false
	}
	visible, rewrite, ok := ev.audience.Visible(ctx, id, tenant)
	if !ok {
		return ev, false
	}
	if rewrite {
		data := maps.Clone(ev.Data)
		if data == nil {
			data = map[string]any{}
		}
		data["layer"] = strings.Join(visible, ",")
		ev.Data = data
	}
	return ev, true
}

// decodeChangeEvent turns a logged event into the wire event with a fresh
// audience built from the recorded scope. A record that does not decode gets
// no audience, so deliverable withholds it from every subscriber, as an event
// the registry cannot evaluate is withheld (§7.6).
func (s *Server) decodeChangeEvent(rec store.ChangeEvent) registryEvent {
	ev := registryEvent{
		Event:     rec.Type,
		ID:        rec.ID,
		TraceID:   rec.TraceID,
		Timestamp: rec.RecordedAt.UTC().Format(time.RFC3339Nano),
	}
	var scope core.EventScope
	actor, aerr := decodeJSONObject(rec.Actor)
	data, derr := decodeJSONObject(rec.Data)
	if err := errors.Join(aerr, derr, json.Unmarshal(rec.Scope, &scope)); err != nil {
		log.Printf("change events: decode event %s: withheld: %v", rec.ID, err)
		return ev
	}
	ev.Actor, ev.Data, ev.audience = actor, data, s.core.NewEventAudience(scope)
	return ev
}

// decodeJSONObject decodes a JSON object, keeping numbers as json.Number so a
// payload integer is written back with the digits it was recorded with.
func decodeJSONObject(raw json.RawMessage) (map[string]any, error) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var m map[string]any
	err := dec.Decode(&m)
	return m, err
}

// PublishEvent records a change event in the §7.6 change-event log, from
// which every replica that shares the metadata store delivers it, and hands it
// to the §7.3.2 outbound webhook worker. The signature matches
// ingest.EventEmitter so the orchestrator passes this method directly.
//
// The §7.3.2 trace id and actor are recovered from the per-request audit
// metadata on ctx (set by withAuditMetaMiddleware). Both are recorded with
// the event and threaded into the outbound webhook delivery so receivers can
// correlate (trace_id) and attribute (actor). When ctx carries no metadata
// the trace id is empty and actor is an empty object, keeping the wire schema
// stable.
//
// When a §7.3.2 outbound webhook worker is wired (WithWebhooks), an event
// of a type that the registry records in the transaction of its change
// (webhook.RecordedWithChange; the ingest paths pass that record to their
// store write through WebhookEvent) only wakes the dispatcher here, and an
// event of any other type, which is layer.config_changed, is recorded now,
// after its change committed, before PublishEvent returns. An event with no
// tenant reaches no receiver. Receivers are matched when the dispatcher
// expands the record, and their event filter is the only narrowing applied;
// the §7.6 layer and path conditions do not apply to receivers (§7.3.2).
//
// scope names the tenant and layers the event concerns. It is recorded with
// the event, and each replica evaluates it per subscriber at delivery. The
// event is recorded before PublishEvent returns, so the operation that
// published it continues only after the record; the record runs on a context
// that the caller's cancellation does not end, because the change it reports
// has already committed. An event with no tenant is not recorded, and a
// record that fails is logged and reaches no subscriber.
//
// Spec: §7.6 (Change-event stream)
// Spec: §7.3.2
func (s *Server) PublishEvent(ctx context.Context, scope core.EventScope, eventType string, data map[string]any) {
	meta, ok := AuditMetaFromContext(ctx)
	traceID := meta.TraceID
	actor := actorFromMeta(meta, ok)
	if s.webhooks != nil {
		// Spec: §7.3.2 (Event records) — the ingest events committed their
		// record with their change; every other event is recorded now, after
		// its commit, in a transaction of its own.
		if !webhook.RecordedWithChange(eventType) {
			s.webhooks.Record(ctx, scope.TenantID, eventType, traceID, actor, data)
		}
		s.webhooks.Wake()
	}
	if s.events == nil || s.events.log == nil || scope.TenantID == "" {
		return
	}
	rec, err := changeEventRecord(scope, eventType, traceID, actor, data)
	if err == nil {
		_, err = s.events.log.RecordChangeEvent(context.WithoutCancel(ctx), rec)
	}
	if err != nil {
		log.Printf("change events: record %s trace %s tenant %s: %v", eventType, traceID, scope.TenantID, err)
		return
	}
	s.events.wake()
}

// changeEventRecord builds the log record of one published event. A payload
// that does not encode, such as one holding a function value, is an error and
// the event is not recorded.
func changeEventRecord(scope core.EventScope, eventType, traceID string, actor, data map[string]any) (store.ChangeEvent, error) {
	if data == nil {
		data = map[string]any{}
	}
	var docs [3]json.RawMessage
	var errs [3]error
	for i, v := range []any{actor, data, scope} {
		docs[i], errs[i] = json.Marshal(v)
	}
	return store.ChangeEvent{
		ID: store.NewChangeEventID(), TenantID: scope.TenantID, Type: eventType, TraceID: traceID,
		RecordedAt: time.Now().UTC(), Actor: docs[0], Data: docs[1], Scope: docs[2],
	}, errors.Join(errs[:]...)
}

// WebhookEvent builds the §7.3.2 event record of an event that an ingest
// path stores in the transaction of the change the event reports, with the
// trace ID and actor of the request on ctx, as PublishEvent stamps them. It
// reports false when no webhook worker is wired or the event has no tenant,
// and then the caller records nothing.
//
// Spec: §7.3.2 (Event records)
func (s *Server) WebhookEvent(ctx context.Context, scope core.EventScope, eventType string, data map[string]any) (store.EventRecord, bool) {
	if s.webhooks == nil || scope.TenantID == "" {
		return store.EventRecord{}, false
	}
	meta, ok := AuditMetaFromContext(ctx)
	ev, err := webhook.NewEvent(scope.TenantID, eventType, meta.TraceID, actorFromMeta(meta, ok), data, s.webhooks.Time())
	if err != nil {
		log.Printf("webhook: event %s (trace %s) in tenant %s not recorded: %v", eventType, meta.TraceID, scope.TenantID, err)
		return store.EventRecord{}, false
	}
	return ev, true
}

// actorFromMeta renders the §7.3.2 webhook `actor` object from the
// per-request audit metadata. It always returns a non-nil map so the
// outbound body carries a stable `actor` key even for events that
// resolve no caller (the map is then empty). Authenticated callers
// contribute their email and groups; public-mode callers contribute
// the source IP and any upstream forwarded user.
func actorFromMeta(m AuditMeta, ok bool) map[string]any {
	actor := map[string]any{}
	if !ok {
		return actor
	}
	if m.PublicMode {
		actor["type"] = "public"
		if m.SourceIP != "" {
			actor["source_ip"] = m.SourceIP
		}
		if m.ForwardedUser != "" {
			actor["forwarded_user"] = m.ForwardedUser
		}
		return actor
	}
	if m.Email != "" {
		actor["email"] = m.Email
	}
	if len(m.Groups) > 0 {
		actor["groups"] = m.Groups
	}
	return actor
}
