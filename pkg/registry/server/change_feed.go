package server

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

const (
	// defaultEventHeartbeat is the §7.6 keepalive interval.
	defaultEventHeartbeat = 30 * time.Second
	// defaultChangeEventPoll is the PODIUM_CHANGE_EVENT_POLL_INTERVAL default.
	defaultChangeEventPoll = time.Second
	// defaultEventBuffer is the number of live events one stream holds
	// before it falls behind and reads from the log instead.
	defaultEventBuffer = 256
	// changeEventPage bounds one read of the change-event log.
	changeEventPage = 256
)

// errEventsStopped refuses a subscription once the registry has stopped.
var errEventsStopped = errors.New("change events: the registry is stopping")

// feedEvent is one logged event the replica's feed dispatches, with its store
// order.
type feedEvent struct {
	seq int64
	ev  registryEvent
}

// eventBus dispatches the §7.6 change-event log to this replica's streams.
// One feed goroutine reads the log in store order, every poll interval and at
// once after this replica records an event, and hands each event to every
// stream of its tenant. The feed runs only while a stream is open, so a
// replica with no subscriber reads nothing.
//
// Spec: §7.6 (Change-event stream)
type eventBus struct {
	log store.ChangeEventLog
	// decode builds the wire event of a record; the Server sets it.
	decode changeEventDecoder
	// heartbeat, pollInterval, and buffer are set before the server serves.
	heartbeat    time.Duration
	pollInterval time.Duration
	buffer       int
	// wakeCh asks the running feed to read the log now. It holds one
	// pending wake, so a burst of records costs one read.
	wakeCh chan struct{}
	// stopped closes when the registry's drain delay begins; every open
	// stream then ends, and a new stream request is refused (§13.12).
	stopped  chan struct{}
	stopOnce sync.Once

	// mu guards the fields below. The feed holds it while it dispatches one
	// event, so a stream that registers sees either the whole dispatch of an
	// event or none of it, and pos never moves past an event that a
	// registered stream did not receive.
	mu     sync.Mutex
	nextID uint64
	subs   map[uint64]*eventSubscription
	// pos is the Seq of the last event the feed dispatched.
	pos int64
	// gen identifies the running feed; it changes each time a feed starts, so
	// a stopped feed that is still finishing a read dispatches nothing.
	gen      uint64
	running  bool
	stopFeed context.CancelFunc
	// feedDone closes when the running feed's goroutine has returned.
	feedDone   chan struct{}
	feedLogged bool
}

// eventSubscription is one stream's registration with the bus.
type eventSubscription struct {
	tenant string
	filter map[string]bool
	ch     chan feedEvent
	// lag receives a signal when the feed could not place an event in ch;
	// the stream then reads from the log until it has caught up.
	lag chan struct{}
	// lagging is set, under the bus's mu, from the first event the feed could
	// not place until the stream has read the log up to the feed's position.
	// The feed sends a lagging stream nothing, so ch never holds an event that
	// follows one the stream has not received.
	lagging bool
}

// newEventBus returns an empty bus over log with the default intervals.
func newEventBus(log store.ChangeEventLog) *eventBus {
	return &eventBus{
		log:          log,
		heartbeat:    defaultEventHeartbeat,
		pollInterval: defaultChangeEventPoll,
		buffer:       defaultEventBuffer,
		wakeCh:       make(chan struct{}, 1),
		stopped:      make(chan struct{}),
		subs:         map[uint64]*eventSubscription{},
	}
}

// subscribe registers a stream of tenant and returns it with the feed's
// position at registration, which bounds the stream's starting point from
// below: every event after it reaches the stream. The first registration
// starts the feed at the log's head; a failure to read the head is returned.
func (b *eventBus) subscribe(ctx context.Context, tenant string, filter map[string]bool) (*eventSubscription, int64, func(), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	// A request that passed the handler's check while the registry stopped
	// must not start the feed again: stop and this check share mu.
	if b.isStopped() {
		return nil, 0, nil, errEventsStopped
	}
	if !b.running {
		head, _, err := b.log.ChangeEventBounds(ctx)
		if err != nil {
			return nil, 0, nil, err
		}
		b.startFeedLocked(head)
	}
	b.nextID++
	id := b.nextID
	sub := &eventSubscription{
		tenant: tenant,
		filter: filter,
		ch:     make(chan feedEvent, b.buffer),
		lag:    make(chan struct{}, 1),
	}
	b.subs[id] = sub
	cancel := func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.subs, id)
		if len(b.subs) == 0 && b.running {
			b.running = false
			b.stopFeed()
		}
	}
	return sub, b.pos, cancel, nil
}

// startFeedLocked starts a feed at head. The caller holds mu.
func (b *eventBus) startFeedLocked(head int64) {
	ctx, cancel := context.WithCancel(context.Background())
	b.gen++
	b.pos = head
	b.running = true
	b.stopFeed = cancel
	done := make(chan struct{})
	b.feedDone = done
	go func() {
		defer close(done)
		b.runFeed(ctx, b.gen)
	}()
}

// stop ends every open stream, makes the bus refuse new ones, and cancels the
// feed. It does not wait for the feed: a read blocked on an unresponsive
// store can ignore its cancellation, and the stop runs at the signal, before
// the drain delay and the second-signal escape. The shutdown waits for the
// feed through feedExited, within its deadline, before it closes the store.
// It is safe to call more than once.
func (b *eventBus) stop() {
	b.stopOnce.Do(func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		close(b.stopped)
		if b.running {
			b.running = false
			b.stopFeed()
		}
	})
}

// feedExited returns a channel that closes when the last feed goroutine has
// returned, closed already when no feed ran.
func (b *eventBus) feedExited() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.feedDone == nil {
		done := make(chan struct{})
		close(done)
		return done
	}
	return b.feedDone
}

// isStopped reports whether stop has run.
func (b *eventBus) isStopped() bool {
	select {
	case <-b.stopped:
		return true
	default:
		return false
	}
}

// wake asks the running feed to read the log now. Without a running feed it
// does nothing: no stream is open to deliver to.
func (b *eventBus) wake() { notify(b.wakeCh) }

// notify leaves one pending signal on ch, a channel with a buffer of one. A
// signal already pending covers this one.
func notify(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// runFeed reads the log until ctx ends, which happens when the last stream
// leaves.
func (b *eventBus) runFeed(ctx context.Context, gen uint64) {
	ticker := time.NewTicker(b.pollInterval)
	defer ticker.Stop()
	for {
		full := b.readOnce(ctx, gen)
		if full {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-b.wakeCh:
		case <-ticker.C:
		}
	}
}

// readOnce reads one page after pos and dispatches it, and reports whether
// the feed should read again at once: after a full page, and after it found
// that retention deleted events it had not read.
//
// The floor is read after the page. It only rises, and it rises in the
// transaction that deletes, so a floor at or below pos means the page holds
// every retained event after pos. A floor above pos means events after pos
// were deleted before the feed read them: the page is discarded, pos moves to
// the floor, and every stream catches up from the log, where it finds the
// floor above its position and sends _resync (§7.6 Retention).
func (b *eventBus) readOnce(ctx context.Context, gen uint64) bool {
	b.mu.Lock()
	pos := b.pos
	b.mu.Unlock()
	page, err := b.log.ListChangeEvents(ctx, "", pos, changeEventPage)
	var floor int64
	if err == nil {
		_, floor, err = b.log.ChangeEventBounds(ctx)
	}
	if err != nil {
		if ctx.Err() == nil {
			b.logReadFailure(err)
		}
		return false
	}
	b.mu.Lock()
	b.feedLogged = false
	b.mu.Unlock()
	if floor > pos {
		b.skipTo(gen, floor)
		return true
	}
	for _, rec := range page {
		b.dispatch(gen, rec)
	}
	return len(page) == changeEventPage
}

// skipTo moves pos to floor and sends every stream to the log, because the
// events between pos and floor are gone.
func (b *eventBus) skipTo(gen uint64, floor int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if gen == b.gen && floor > b.pos {
		b.pos = floor
		for _, sub := range b.subs {
			sub.lagging = true
			notify(sub.lag)
		}
	}
}

// logReadFailure logs the first failure of a streak of failed reads.
func (b *eventBus) logReadFailure(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.feedLogged {
		b.feedLogged = true
		log.Printf("change events: read the log: %v; reading again every %s", err, b.pollInterval)
	}
}

// decoder builds the wire event of one record. The Server sets it; the bus
// keeps no reference to the registry otherwise.
type changeEventDecoder func(store.ChangeEvent) registryEvent

// dispatch hands one record to every matching stream of its tenant and moves
// pos past it. All streams of the replica share one decoded event, and so one
// visibility evaluation (§7.6).
func (b *eventBus) dispatch(gen uint64, rec store.ChangeEvent) {
	b.mu.Lock()
	defer b.mu.Unlock()
	// A feed that a newer one replaced, or a record at or below pos, which a
	// replaced feed dispatched first, is skipped.
	if gen == b.gen && rec.Seq > b.pos {
		b.pos = rec.Seq
		b.dispatchLocked(rec)
	}
}

// dispatchLocked hands rec to the streams that take it. The caller holds mu.
func (b *eventBus) dispatchLocked(rec store.ChangeEvent) {
	var ev *registryEvent
	for _, sub := range b.subs {
		if sub.lagging || sub.tenant != rec.TenantID || (len(sub.filter) > 0 && !sub.filter[rec.Type]) {
			continue
		}
		if ev == nil {
			decoded := b.decode(rec)
			ev = &decoded
		}
		select {
		case sub.ch <- feedEvent{seq: rec.Seq, ev: *ev}:
		default:
			sub.lagging = true
			notify(sub.lag)
		}
	}
}

// rejoin lets the feed send to a lagging stream again and returns the feed's
// position. The stream then reads the log from its own position: the feed has
// read every event up to the returned position, so the log holds them all,
// and the feed sends the stream every event after it.
func (b *eventBus) rejoin(sub *eventSubscription) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	sub.lagging = false
	return b.pos
}

// position returns the feed's position when the stream has taken every event
// the feed sent it, so its position can move there although no event of its
// tenant arrived, and last otherwise.
func (b *eventBus) position(sub *eventSubscription, last int64) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if sub.lagging || len(sub.ch) > 0 {
		return last
	}
	return max(last, b.pos)
}
