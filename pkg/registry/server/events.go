package server

import (
	"context"
	"encoding/json"
	"log"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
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
	if s.events != nil {
		s.events.heartbeat = d
	}
}

// SetEventBufferForTesting overrides the number of live events one stream
// holds before it falls behind and reads from the change-event log. Test-only:
// production code uses defaultEventBuffer.
func (s *Server) SetEventBufferForTesting(n int) {
	if s.events != nil {
		s.events.buffer = n
	}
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
	ctx := r.Context()
	// The subscription is registered before the starting point is read, so
	// every event the feed dispatches after the starting point reaches it.
	sub, pos, cancel, err := s.events.subscribe(ctx, st.tenant, st.filter)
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

// writeLogUnavailable answers a stream whose starting point the change-event
// log could not supply with 503 registry.unavailable, before any stream opens.
//
// Spec: §7.6 (Store reads)
func writeLogUnavailable(w http.ResponseWriter, r *http.Request, err error) {
	writeInternalError(w, r, http.StatusServiceUnavailable, "registry.unavailable", err)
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
	head, err := logs.ChangeEventHead(ctx)
	if err != nil {
		return false, false, err
	}
	st.last = max(head, pos)
	return false, resync, nil
}

// serve delivers live events, catches up from the log when the stream fell
// behind, and sends the keepalive, until the client leaves.
func (st *eventStream) serve(ctx context.Context, sub *eventSubscription) {
	hb := st.s.events.heartbeat
	if hb <= 0 {
		hb = defaultEventHeartbeat
	}
	heartbeat := time.NewTicker(hb)
	defer heartbeat.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case fe, ok := <-sub.ch:
			if !ok {
				return
			}
			if fe.seq <= st.last {
				continue
			}
			st.last = fe.seq
			if !st.deliver(ctx, fe.ev) {
				return
			}
		case <-sub.lag:
			if !st.catchUp(ctx, sub) {
				return
			}
		case <-heartbeat.C:
			if !st.write(registryEvent{Event: "_heartbeat"}) {
				return
			}
		}
	}
}

// catchUp reads the tenant's events after the stream's position from the log
// and delivers them, each evaluated for this subscriber at its delivery. It
// returns false when the client is gone. When retention deleted an event the
// stream had not passed, it sends _resync and continues from the head.
//
// Spec: §7.6 (Resume, Slow subscribers)
func (st *eventStream) catchUp(ctx context.Context, sub *eventSubscription) bool {
	logs := st.s.events.log
	for {
		floor, err := logs.ChangeEventFloor(ctx)
		if err == nil && floor > st.last {
			head, herr := logs.ChangeEventHead(ctx)
			if herr == nil {
				st.last = max(head, st.last)
				if !st.write(registryEvent{Event: "_resync"}) {
					return false
				}
				continue
			}
			err = herr
		}
		var page []store.ChangeEvent
		if err == nil {
			page, err = logs.ListChangeEvents(ctx, st.tenant, st.last, changeEventPage)
		}
		if err != nil {
			// Spec: §7.6 (Store reads) — a failed read delays delivery and
			// loses no retained event: wait one poll interval and read again.
			if !st.wait(ctx) {
				return false
			}
			continue
		}
		for _, rec := range page {
			st.last = rec.Seq
			if !st.filter[rec.Type] && len(st.filter) > 0 {
				continue
			}
			ev, ok := st.s.decodeChangeEvent(rec)
			if !ok {
				continue
			}
			if !st.deliver(ctx, ev) {
				return false
			}
		}
		if len(page) < changeEventPage && st.s.events.caughtUp(sub, st.last) {
			return true
		}
	}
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
	if err := st.enc.Encode(ev); err != nil {
		return false
	}
	st.flush()
	return true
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
// audience built from the recorded scope. A record that does not decode is
// withheld, as an event the registry cannot evaluate is (§7.6).
func (s *Server) decodeChangeEvent(rec store.ChangeEvent) (registryEvent, bool) {
	var scope core.EventScope
	actor, aerr := decodeJSONObject(rec.Actor)
	data, derr := decodeJSONObject(rec.Data)
	serr := json.Unmarshal(rec.Scope, &scope)
	if aerr != nil || derr != nil || serr != nil {
		log.Printf("change events: decode event %s: withheld", rec.ID)
		return registryEvent{}, false
	}
	return registryEvent{
		Event:     rec.Type,
		ID:        rec.ID,
		TraceID:   rec.TraceID,
		Timestamp: rec.RecordedAt.UTC().Format(time.RFC3339Nano),
		Actor:     actor,
		Data:      data,
		audience:  s.core.NewEventAudience(scope),
	}, true
}

// decodeJSONObject decodes a JSON object, keeping numbers as json.Number so a
// payload integer is written back with the digits it was recorded with.
func decodeJSONObject(raw json.RawMessage) (map[string]any, error) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	return m, nil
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
// When a §7.3.2 outbound webhook worker is wired (WithWebhooks), this also
// fans the event out to every matching receiver asynchronously. The receiver
// pool is the receivers of the scope's tenant (scope.TenantID), and an event
// with no tenant reaches no receiver. Within that pool, each receiver's event
// filter is the only narrowing applied, and the §7.6 layer and path
// conditions do not apply to receivers (§7.3.2).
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
	if s.events == nil || s.events.log == nil {
		return
	}
	meta, ok := AuditMetaFromContext(ctx)
	traceID := meta.TraceID
	actor := actorFromMeta(meta, ok)
	if s.webhooks != nil {
		// Fire outbound deliveries asynchronously so a slow receiver
		// never blocks the publisher. Worker.Deliver fans the event out
		// to every matching receiver of the event's tenant
		// (scope.TenantID), delivering the
		// single-event body to a windowless receiver and routing a
		// debounced receiver into its trailing window for one batch
		// delivery (§7.3.2). The worker's lifecycle context, rather than
		// the request's, bounds the delivery, and the worker starts it
		// through the registry's background writers, so the shutdown waits
		// for it (§13.12).
		s.webhooks.DeliverAsync(scope.TenantID, eventType, traceID, actor, data)
	}
	if scope.TenantID == "" {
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

// changeEventRecord builds the log record of one published event.
func changeEventRecord(scope core.EventScope, eventType, traceID string, actor, data map[string]any) (store.ChangeEvent, error) {
	if data == nil {
		data = map[string]any{}
	}
	a, err := json.Marshal(actor)
	if err != nil {
		return store.ChangeEvent{}, err
	}
	d, err := json.Marshal(data)
	if err != nil {
		return store.ChangeEvent{}, err
	}
	sc, err := json.Marshal(scope)
	if err != nil {
		return store.ChangeEvent{}, err
	}
	return store.ChangeEvent{
		ID: store.NewChangeEventID(), TenantID: scope.TenantID, Type: eventType, TraceID: traceID,
		RecordedAt: time.Now().UTC(), Actor: a, Data: d, Scope: sc,
	}, nil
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
