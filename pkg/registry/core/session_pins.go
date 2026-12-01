package core

import (
	"container/list"
	"sync"
	"time"

	"github.com/lennylabs/podium/internal/clock"
)

// DefaultSessionPinLimit is the default of PODIUM_SESSION_PIN_LIMIT: the most
// §4.7.6 session pins the registry keeps for one tenant.
//
// Spec: §4.7.6, §13.12
const DefaultSessionPinLimit = 100_000

// DefaultSessionPinIdleTimeout is the default of
// PODIUM_SESSION_PIN_IDLE_TIMEOUT: how long a pin no lookup used is kept.
//
// Spec: §4.7.6, §13.12
const DefaultSessionPinIdleTimeout = 24 * time.Hour

// SessionPinBounds bounds the §4.7.6 session pins. The host chooses the
// session_id, so without a bound any caller could grow the memo without
// limit by sending a new session_id on every `latest` load. A zero field
// selects its default.
type SessionPinBounds struct {
	// Limit is the most pins kept per tenant. A record beyond it evicts the
	// tenant's least recently used pin.
	Limit int
	// IdleTimeout is how long a pin is kept after the lookup that last
	// recorded or reused it.
	IdleTimeout time.Duration
	// Clock reads the time of each lookup and record. Nil is the real clock.
	Clock clock.Clock
}

// sessionPins is the bounded §4.7.6 session memo: per tenant, an LRU list
// of pins with a lookup and record time each.
//
// mu guards tenants and every list and entry under it. Each tenant's list is
// ordered by last use, most recent first, and its index holds exactly the
// list's elements, so the list length is the tenant's pin count.
type sessionPins struct {
	mu      sync.Mutex
	bounds  SessionPinBounds
	tenants map[string]*tenantPins
}

// tenantPins is one tenant's pins.
type tenantPins struct {
	order *list.List
	index map[sessionKey]*list.Element
}

// pinEntry is one pin: the version a session resolved `latest` to, and when a
// lookup last recorded or reused it.
type pinEntry struct {
	key     sessionKey
	version string
	used    time.Time
}

// newSessionPins returns an empty memo under b with its defaults applied.
func newSessionPins(b SessionPinBounds) *sessionPins {
	if b.Limit <= 0 {
		b.Limit = DefaultSessionPinLimit
	}
	if b.IdleTimeout <= 0 {
		b.IdleTimeout = DefaultSessionPinIdleTimeout
	}
	if b.Clock == nil {
		b.Clock = clock.Real{}
	}
	return &sessionPins{bounds: b, tenants: map[string]*tenantPins{}}
}

// lookup returns the pinned version for k and marks the pin used. A pin idle
// for longer than the idle timeout is evicted and reported absent, so the
// lookup resolves `latest` afresh.
//
// Spec: §4.7.6
func (p *sessionPins) lookup(k sessionKey) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	t := p.tenants[k.tenant]
	if t == nil {
		return "", false
	}
	el, ok := t.index[k]
	if !ok {
		return "", false
	}
	now := p.bounds.Clock.Now()
	e := el.Value.(*pinEntry)
	if now.Sub(e.used) > p.bounds.IdleTimeout {
		p.removeLocked(k.tenant, t, el)
		return "", false
	}
	e.used = now
	t.order.MoveToFront(el)
	return e.version, true
}

// record pins k to ver and then evicts, within k's tenant, every pin idle for
// longer than the idle timeout and the least recently used pins beyond the
// limit.
//
// Spec: §4.7.6
func (p *sessionPins) record(k sessionKey, ver string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.bounds.Clock.Now()
	t := p.tenants[k.tenant]
	if t == nil {
		t = &tenantPins{order: list.New(), index: map[sessionKey]*list.Element{}}
		p.tenants[k.tenant] = t
	}
	if el, ok := t.index[k]; ok {
		e := el.Value.(*pinEntry)
		e.version, e.used = ver, now
		t.order.MoveToFront(el)
	} else {
		t.index[k] = t.order.PushFront(&pinEntry{key: k, version: ver, used: now})
	}
	for back := t.order.Back(); back != nil; back = t.order.Back() {
		e := back.Value.(*pinEntry)
		if t.order.Len() <= p.bounds.Limit && now.Sub(e.used) <= p.bounds.IdleTimeout {
			break
		}
		p.removeLocked(k.tenant, t, back)
	}
}

// removeLocked drops el from tenant t and drops the tenant when it holds no
// pin. The caller holds p.mu.
func (p *sessionPins) removeLocked(tenant string, t *tenantPins, el *list.Element) {
	t.order.Remove(el)
	delete(t.index, el.Value.(*pinEntry).key)
	if t.order.Len() == 0 {
		delete(p.tenants, tenant)
	}
}

// count reports the pins kept for tenant.
func (p *sessionPins) count(tenant string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if t := p.tenants[tenant]; t != nil {
		return t.order.Len()
	}
	return 0
}
