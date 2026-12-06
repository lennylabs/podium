package server

import (
	"context"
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
	gen        uint64
	running    bool
	stopFeed   context.CancelFunc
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
	if !b.running {
		head, err := b.log.ChangeEventHead(ctx)
		if err != nil {
			return nil, 0, nil, err
		}
		b.startFeedLocked(head)
	}
	b.nextID++
	id := b.nextID
	size := b.buffer
	if size <= 0 {
		size = defaultEventBuffer
	}
	sub := &eventSubscription{
		tenant: tenant,
		filter: filter,
		ch:     make(chan feedEvent, size),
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
	go b.runFeed(ctx, b.gen)
}

// wake asks the running feed to read the log now. Without a running feed it
// does nothing: no stream is open to deliver to.
func (b *eventBus) wake() {
	select {
	case b.wakeCh <- struct{}{}:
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
// the page was full, so the feed reads again at once.
func (b *eventBus) readOnce(ctx context.Context, gen uint64) bool {
	b.mu.Lock()
	pos := b.pos
	b.mu.Unlock()
	page, err := b.log.ListChangeEvents(ctx, "", pos, changeEventPage)
	if err != nil {
		if ctx.Err() == nil {
			b.logReadFailure(err)
		}
		return false
	}
	b.mu.Lock()
	b.feedLogged = false
	b.mu.Unlock()
	for _, rec := range page {
		b.dispatch(gen, rec)
	}
	return len(page) == changeEventPage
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
type changeEventDecoder func(store.ChangeEvent) (registryEvent, bool)

// dispatch hands one record to every matching stream of its tenant and moves
// pos past it. All streams of the replica share one decoded event, and so one
// visibility evaluation (§7.6).
func (b *eventBus) dispatch(gen uint64, rec store.ChangeEvent) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if gen != b.gen || rec.Seq <= b.pos {
		return
	}
	b.pos = rec.Seq
	var ev registryEvent
	decoded := false
	for _, sub := range b.subs {
		if sub.tenant != rec.TenantID || (len(sub.filter) > 0 && !sub.filter[rec.Type]) {
			continue
		}
		if sub.lagging {
			continue
		}
		if !decoded {
			var ok bool
			if ev, ok = b.decode(rec); !ok {
				return
			}
			decoded = true
		}
		select {
		case sub.ch <- feedEvent{seq: rec.Seq, ev: ev}:
		default:
			sub.lagging = true
			select {
			case sub.lag <- struct{}{}:
			default:
			}
		}
	}
}

// caughtUp reports whether a stream whose last passed event is last has read
// everything the feed dispatched, and if so lets the feed send to it again.
// A stream that is not caught up reads the log again.
func (b *eventBus) caughtUp(sub *eventSubscription, last int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if last < b.pos {
		return false
	}
	sub.lagging = false
	return true
}
