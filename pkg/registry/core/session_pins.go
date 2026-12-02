package core

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"sync"
	"time"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/pkg/layer"
)

// DefaultSessionPinLimit is the default of PODIUM_SESSION_PIN_LIMIT: the most
// §4.7.6 session pins one registry process keeps for one tenant.
//
// Spec: §4.7.6, §13.12
const DefaultSessionPinLimit = 100_000

// DefaultSessionPinIdleTimeout is the default of
// PODIUM_SESSION_PIN_IDLE_TIMEOUT: how long a pin no lookup used is reused.
//
// Spec: §4.7.6, §13.12
const DefaultSessionPinIdleTimeout = 24 * time.Hour

// maxSweepPerCall is the most idle pins one lookup or record drops.
//
// Spec: §4.7.6
const maxSweepPerCall = 1024

// MaxSessionIDBytes is the longest session_id a request may carry.
//
// Spec: §4.7.6
const MaxSessionIDBytes = 256

// CheckSessionID refuses a session_id longer than MaxSessionIDBytes with
// ErrInvalidArgument. The host chooses the value, and a request is refused
// before it resolves or records anything.
//
// Spec: §4.7.6
func CheckSessionID(session string) error {
	if len(session) > MaxSessionIDBytes {
		return fmt.Errorf("%w: session_id is %d bytes long; the limit is %d", ErrInvalidArgument, len(session), MaxSessionIDBytes)
	}
	return nil
}

// sessionKey identifies one latest-resolution memo entry. §4.7.6: "the
// first latest lookup within a session is recorded and reused for all
// subsequent same-id lookups in that session", and a session belongs to one
// tenant and one caller. The host chooses the session_id, so a key without the
// tenant and the caller would serve another identity that presents the same
// value the version this caller resolved, and that answer would tell it the
// version exists.
//
// caller is a SHA-256 digest of the caller and the session_id rather than the
// values themselves, so the memory a pin takes does not depend on their
// length and the per-tenant limit bounds the memory as well as the count. The
// tenant comes from routing and the artifact ID from a stored row, so neither
// is a value the caller sets freely.
//
// Spec: §4.7.6
type sessionKey struct {
	tenant string
	caller [sha256.Size]byte
	id     string
}

// sessionKeyFor returns the memo key of artifactID under session for the
// caller in the request's tenant. Every unauthenticated caller, a public-mode
// caller included, is the one anonymous caller.
//
// Spec: §4.7.6
func (r *Registry) sessionKeyFor(ctx context.Context, caller layer.Identity, session, artifactID string) sessionKey {
	subject := ""
	if caller.IsAuthenticated {
		subject = caller.Sub
	}
	return sessionKey{tenant: r.TenantFor(ctx), caller: callerDigest(caller.IsAuthenticated, subject, session), id: artifactID}
}

// callerDigest frames the authentication flag, the subject with its length,
// and the session_id, and hashes them. The flag separates an authenticated
// caller from the single anonymous caller, so no subject names the anonymous
// one, and the length keeps a subject and a session_id from trading bytes.
func callerDigest(authenticated bool, subject, session string) [sha256.Size]byte {
	h := sha256.New()
	flag := byte(0)
	if authenticated {
		flag = 1
	}
	h.Write([]byte{flag})
	_ = binary.Write(h, binary.BigEndian, uint64(len(subject)))
	h.Write([]byte(subject))
	h.Write([]byte(session))
	var out [sha256.Size]byte
	copy(out[:], h.Sum(nil))
	return out
}

// SessionPinBounds bounds the §4.7.6 session pins. The host chooses the
// session_id, so without a bound any caller could grow the memo without
// limit by sending a new session_id on every `latest` load. A zero field
// selects its default.
type SessionPinBounds struct {
	// Limit is the most pins kept per tenant. A record beyond it evicts the
	// tenant's least recently used pin.
	Limit int
	// IdleTimeout is how long a pin is reused after the lookup that last
	// recorded or reused it.
	IdleTimeout time.Duration
	// Clock reads the time of each lookup and record. Nil is the real clock.
	Clock clock.Clock
}

// sessionPins is the bounded §4.7.6 session memo of one registry process.
//
// mu guards every field below and every list and entry under them. Each
// entry is on two lists ordered by last use, most recent first: its tenant's
// list, which the limit trims, and the list of every tenant, which the idle
// sweep trims. A tenant's index holds exactly its list's elements, so the
// list length is the tenant's pin count.
type sessionPins struct {
	mu      sync.Mutex
	bounds  SessionPinBounds
	tenants map[string]*tenantPins
	all     *list.List
}

// tenantPins is one tenant's pins.
type tenantPins struct {
	order *list.List
	index map[sessionKey]*list.Element
}

// sessionCopy is the value of a pin: the serving layer and the version a
// session's first `latest` lookup of an ID resolved to.
//
// Spec: §4.7.6
type sessionCopy struct {
	layer   string
	version string
}

// pinEntry is one pin: the copy and version a session resolved `latest` to,
// when a lookup last recorded or reused it, and its element on the list of
// every tenant.
type pinEntry struct {
	key    sessionKey
	pinned sessionCopy
	used   time.Time
	global *list.Element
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
	return &sessionPins{bounds: b, tenants: map[string]*tenantPins{}, all: list.New()}
}

// lookup returns the pinned copy for k and marks the pin used. It first
// drops up to maxSweepPerCall idle pins of any tenant, so a quiet tenant's
// pins leave the memo over the lookups that follow, and an idle pin of k is
// reported absent and the lookup resolves `latest` afresh.
//
// Spec: §4.7.6
func (p *sessionPins) lookup(k sessionKey) (sessionCopy, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.bounds.Clock.Now()
	p.sweepLocked(now)
	t := p.tenants[k.tenant]
	if t == nil {
		return sessionCopy{}, false
	}
	el, ok := t.index[k]
	if !ok {
		return sessionCopy{}, false
	}
	e := el.Value.(*pinEntry)
	if p.idle(e, now) {
		// The sweep stops at its per-call bound, so an idle pin it has not
		// reached yet is dropped here rather than reused.
		p.removeLocked(t, el)
		return sessionCopy{}, false
	}
	p.touchLocked(t, el, now)
	return e.pinned, true
}

// idle reports whether e went unused for longer than the idle timeout at now.
func (p *sessionPins) idle(e *pinEntry, now time.Time) bool {
	return now.Sub(e.used) > p.bounds.IdleTimeout
}

// record pins k to c, drops idle pins up to the sweep bound, and evicts the
// least recently used pins of k's tenant beyond the limit.
//
// Spec: §4.7.6
func (p *sessionPins) record(k sessionKey, c sessionCopy) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.bounds.Clock.Now()
	p.sweepLocked(now)
	t := p.tenants[k.tenant]
	if t == nil {
		t = &tenantPins{order: list.New(), index: map[sessionKey]*list.Element{}}
		p.tenants[k.tenant] = t
	}
	if el, ok := t.index[k]; ok {
		el.Value.(*pinEntry).pinned = c
		p.touchLocked(t, el, now)
	} else {
		e := &pinEntry{key: k, pinned: c, used: now}
		e.global = p.all.PushFront(e)
		t.index[k] = t.order.PushFront(e)
	}
	for t.order.Len() > p.bounds.Limit {
		p.removeLocked(t, t.order.Back())
	}
}

// touchLocked marks the pin at el of tenant t used at now. The caller holds
// p.mu.
func (p *sessionPins) touchLocked(t *tenantPins, el *list.Element, now time.Time) {
	e := el.Value.(*pinEntry)
	e.used = now
	t.order.MoveToFront(el)
	p.all.MoveToFront(e.global)
}

// sweepLocked drops up to maxSweepPerCall pins idle for longer than the idle
// timeout at now, least recently used first, so the time one request holds
// p.mu stays bounded however many pins went idle together. The list of every
// tenant is ordered by last use, so the sweep stops at the first pin still
// within the timeout and costs one step per pin it drops. The caller holds
// p.mu.
//
// Spec: §4.7.6
func (p *sessionPins) sweepLocked(now time.Time) {
	for range maxSweepPerCall {
		back := p.all.Back()
		if back == nil {
			return
		}
		e := back.Value.(*pinEntry)
		if !p.idle(e, now) {
			return
		}
		t := p.tenants[e.key.tenant]
		p.removeLocked(t, t.index[e.key])
	}
}

// removeLocked drops the pin at el from tenant t and from the list of every
// tenant, and drops the tenant when it holds no pin. The caller holds p.mu.
func (p *sessionPins) removeLocked(t *tenantPins, el *list.Element) {
	e := el.Value.(*pinEntry)
	t.order.Remove(el)
	p.all.Remove(e.global)
	delete(t.index, e.key)
	if t.order.Len() == 0 {
		delete(p.tenants, e.key.tenant)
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
