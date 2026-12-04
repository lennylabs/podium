package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
)

// pinKey is the memo key of artifact x under session for an anonymous caller
// in tenant.
func pinKey(tenant, session string) sessionKey {
	return sessionKey{tenant: tenant, caller: callerDigest(false, "", session), id: "x"}
}

// Spec: §4.7.6 — the memo keeps at most the limit of pins per tenant. Each
// record beyond it evicts the tenant's least recently used pin, a lookup
// counts as a use, and another tenant's pins neither count toward the limit
// nor are evicted by it.
func TestSessionPins_LimitPerTenantEvictsLeastRecentlyUsed(t *testing.T) {
	t.Parallel()
	c := clock.NewFrozen(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	p := newSessionPins(SessionPinBounds{Limit: 3, IdleTimeout: time.Hour, Clock: c})
	p.record(pinKey("globex", "g"), sessionCopy{layer: "L", version: "9.0.0"})
	for i := range 3 {
		c.Advance(time.Second)
		p.record(pinKey("acme", fmt.Sprint("s", i)), sessionCopy{layer: "L", version: "1.0.0"})
	}
	c.Advance(time.Second)
	if _, ok := p.lookup(pinKey("acme", "s0")); !ok {
		t.Fatal("s0 was evicted before the limit was exceeded")
	}
	for i := 3; i < 1000; i++ {
		c.Advance(time.Second)
		p.record(pinKey("acme", fmt.Sprint("s", i)), sessionCopy{layer: "L", version: "1.0.0"})
		if n := p.count("acme"); n > 3 {
			t.Fatalf("after %d records acme holds %d pins, want at most 3", i+1, n)
		}
	}
	if n := p.count("acme"); n != 3 {
		t.Errorf("acme holds %d pins, want 3", n)
	}
	for _, s := range []string{"s0", "s1", "s2", "s996"} {
		if _, ok := p.lookup(pinKey("acme", s)); ok {
			t.Errorf("pin %s survived eviction", s)
		}
	}
	for _, s := range []string{"s997", "s998", "s999"} {
		if _, ok := p.lookup(pinKey("acme", s)); !ok {
			t.Errorf("recent pin %s was evicted", s)
		}
	}
	if v, ok := p.lookup(pinKey("globex", "g")); !ok || v.version != "9.0.0" {
		t.Errorf("globex pin = (%q, %v), want 9.0.0 kept", v, ok)
	}

	// A lookup refreshes recency: s997 is used, so the next record evicts s998.
	p.lookup(pinKey("acme", "s997"))
	c.Advance(time.Second)
	p.record(pinKey("acme", "s1000"), sessionCopy{layer: "L", version: "1.0.0"})
	if _, ok := p.lookup(pinKey("acme", "s997")); !ok {
		t.Error("the pin a lookup used was evicted before an older one")
	}
}

// Spec: §4.7.6 — a pin no lookup recorded or reused within the idle timeout is
// not reused, and the next record drops idle pins from the memo.
func TestSessionPins_IdleTimeout(t *testing.T) {
	t.Parallel()
	c := clock.NewFrozen(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	p := newSessionPins(SessionPinBounds{Limit: 100, IdleTimeout: time.Hour, Clock: c})
	p.record(pinKey("acme", "a"), sessionCopy{layer: "L", version: "1.0.0"})
	p.record(pinKey("acme", "b"), sessionCopy{layer: "L", version: "1.0.0"})
	c.Advance(time.Hour)
	if _, ok := p.lookup(pinKey("acme", "a")); !ok {
		t.Fatal("a pin used exactly at the idle timeout was dropped")
	}
	c.Advance(time.Hour + time.Nanosecond)
	if _, ok := p.lookup(pinKey("acme", "a")); ok {
		t.Error("a pin idle past the timeout was reused")
	}
	p.record(pinKey("acme", "c"), sessionCopy{layer: "L", version: "1.0.0"})
	if n := p.count("acme"); n != 1 {
		t.Errorf("acme holds %d pins after a record, want 1 (idle b dropped)", n)
	}

	// A tenant whose last pin is dropped leaves the memo.
	p.record(pinKey("globex", "g"), sessionCopy{layer: "L", version: "1.0.0"})
	c.Advance(2 * time.Hour)
	if _, ok := p.lookup(pinKey("globex", "g")); ok {
		t.Error("globex's idle pin was reused")
	}
	if _, ok := p.tenants["globex"]; ok || p.count("globex") != 0 {
		t.Error("a tenant with no pin left stays in the memo")
	}
}

// Spec: §4.7.6 — run under -race: concurrent records and lookups in two
// tenants keep each tenant within the limit.
func TestSessionPins_ConcurrentStaysWithinLimit(t *testing.T) {
	t.Parallel()
	p := newSessionPins(SessionPinBounds{Limit: 8, IdleTimeout: time.Hour})
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			tenant := []string{"acme", "globex"}[g%2]
			for i := range 200 {
				k := pinKey(tenant, fmt.Sprint(g, "-", i))
				p.record(k, sessionCopy{layer: "L", version: "1.0.0"})
				p.lookup(k)
			}
		})
	}
	wg.Wait()
	for _, tenant := range []string{"acme", "globex"} {
		if n := p.count(tenant); n != 8 {
			t.Errorf("%s holds %d pins, want 8", tenant, n)
		}
	}
}

// Spec: §4.7.6 — a pin idle past the timeout is dropped at the next lookup in
// any tenant, so a tenant that stops loading does not keep its pins. Before
// the sweep, a tenant's idle pins left the memo only at that tenant's next
// record.
func TestSessionPins_QuietTenantSweptByAnotherTenantsLookup(t *testing.T) {
	t.Parallel()
	c := clock.NewFrozen(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	p := newSessionPins(SessionPinBounds{Limit: 100_000, IdleTimeout: time.Hour, Clock: c})
	for i := range 500 {
		p.record(pinKey("acme", fmt.Sprint("s", i)), sessionCopy{layer: "L", version: "1.0.0"})
	}
	p.record(pinKey("globex", "g"), sessionCopy{layer: "L", version: "1.0.0"})
	c.Advance(30 * time.Minute)
	if _, ok := p.lookup(pinKey("globex", "g")); !ok {
		t.Fatal("globex's pin within the timeout was dropped")
	}
	c.Advance(45 * time.Minute)
	if _, ok := p.lookup(pinKey("globex", "missing")); ok {
		t.Fatal("a lookup of a key never recorded hit")
	}
	if n := p.count("acme"); n != 0 {
		t.Errorf("acme holds %d idle pins after a lookup in globex, want 0", n)
	}
	if _, ok := p.tenants["acme"]; ok {
		t.Error("acme stays in the memo with no pin")
	}
	if n := p.count("globex"); n != 1 {
		t.Errorf("globex holds %d pins, want its used pin kept", n)
	}
	if p.all.Len() != 1 {
		t.Errorf("the list of every tenant holds %d pins, want 1", p.all.Len())
	}
}

// Spec: §4.7.6 — one lookup drops at most maxSweepPerCall idle pins, so the
// time it holds the memo's lock is bounded, and the idle pins leave memory
// over the lookups that follow. An idle pin the sweep has not reached yet is
// still never reused. Before the bound, one lookup dropped every idle pin.
func TestSessionPins_SweepBoundedPerCall(t *testing.T) {
	t.Parallel()
	c := clock.NewFrozen(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	p := newSessionPins(SessionPinBounds{Limit: 100_000, IdleTimeout: time.Hour, Clock: c})
	const idle = 3*maxSweepPerCall + 10
	for i := range idle {
		p.record(pinKey("acme", fmt.Sprint("s", i)), sessionCopy{layer: "L", version: "1.0.0"})
	}
	c.Advance(2 * time.Hour)
	p.lookup(pinKey("globex", "probe"))
	if n := p.count("acme"); n != idle-maxSweepPerCall {
		t.Fatalf("after one lookup acme holds %d pins, want %d (one bounded sweep)", n, idle-maxSweepPerCall)
	}
	// The newest acme pin is idle but beyond this sweep's reach; the lookup
	// of it drops it rather than reusing it.
	if _, ok := p.lookup(pinKey("acme", fmt.Sprint("s", idle-1))); ok {
		t.Error("an idle pin the sweep had not reached was reused")
	}
	for range 3 {
		p.lookup(pinKey("globex", "probe"))
	}
	if n := p.count("acme"); n != 0 {
		t.Errorf("after four lookups acme holds %d idle pins, want 0", n)
	}
}

// Spec: §4.7.6 — a pin keys a fixed-size digest of the caller and the
// session_id. Callers and sessions that differ hash apart, including the
// anonymous caller and an authenticated caller with an empty subject, and a
// subject and a session_id that trade bytes.
func TestCallerDigest_SeparatesCallersAndSessions(t *testing.T) {
	t.Parallel()
	digests := map[[32]byte]string{}
	for name, d := range map[string][32]byte{
		"anonymous s":         callerDigest(false, "", "s"),
		"authenticated '' s":  callerDigest(true, "", "s"),
		"alice s":             callerDigest(true, "alice", "s"),
		"alice t":             callerDigest(true, "alice", "t"),
		"bob s":               callerDigest(true, "bob", "s"),
		"ab c":                callerDigest(true, "ab", "c"),
		"a bc":                callerDigest(true, "a", "bc"),
		"anonymous long sess": callerDigest(false, "", strings.Repeat("x", MaxSessionIDBytes)),
	} {
		if other, ok := digests[d]; ok {
			t.Errorf("%s and %s share a digest", name, other)
		}
		digests[d] = name
	}
}

// Spec: §4.7.6 — a session_id of up to 256 bytes is accepted, and a longer
// one is refused with registry.invalid_argument before anything is resolved
// or recorded.
func TestCheckSessionID(t *testing.T) {
	t.Parallel()
	if err := CheckSessionID(strings.Repeat("s", MaxSessionIDBytes)); err != nil {
		t.Errorf("256 bytes: %v", err)
	}
	if err := CheckSessionID(strings.Repeat("s", MaxSessionIDBytes+1)); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("257 bytes: %v, want ErrInvalidArgument", err)
	}
}

// Spec: §4.7.6 — a zero bound selects its default.
func TestSessionPins_Defaults(t *testing.T) {
	t.Parallel()
	p := newSessionPins(SessionPinBounds{})
	if p.bounds.Limit != DefaultSessionPinLimit || p.bounds.IdleTimeout != DefaultSessionPinIdleTimeout || p.bounds.Clock == nil {
		t.Errorf("bounds = %+v, want the defaults", p.bounds)
	}
}

// Spec: §4.7.6 — through LoadArtifact, a session whose pin was evicted
// resolves latest afresh and records the answer as its new pin. With a limit
// of one, session B's lookup evicts session A's pin, so A sees 2.0.0 after it
// lands and keeps it.
func TestLoadArtifact_EvictedSessionPinResolvesAfresh(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	reg := New(st, "t", []layer.Layer{{ID: "L", Visibility: layer.Visibility{Public: true}, Precedence: 1}}).
		WithSessionPinBounds(SessionPinBounds{Limit: 1})
	put := func(ver string, minute int) {
		t.Helper()
		if err := st.PutManifest(ctx, storetest.Seal(t, store.ManifestRecord{
			TenantID: "t", ArtifactID: "x", Version: ver, ContentHash: "sha256:" + ver,
			Type: "agent", Layer: "L", IngestedAt: time.Date(2026, 3, 1, 9, minute, 0, 0, time.UTC),
		}, nil, nil)); err != nil {
			t.Fatal(err)
		}
	}
	load := func(session string) string {
		t.Helper()
		res, err := reg.LoadArtifact(ctx, layer.Identity{IsPublic: true}, "x", LoadArtifactOptions{SessionID: session})
		if err != nil {
			t.Fatal(err)
		}
		return res.Version
	}
	put("1.0.0", 1)
	if got := load("A"); got != "1.0.0" {
		t.Fatalf("A = %s, want 1.0.0", got)
	}
	put("2.0.0", 2)
	if got := load("A"); got != "1.0.0" {
		t.Fatalf("A pinned = %s, want 1.0.0", got)
	}
	if got := load("B"); got != "2.0.0" {
		t.Fatalf("B = %s, want 2.0.0", got)
	}
	if got := load("A"); got != "2.0.0" {
		t.Errorf("A after its pin was evicted = %s, want 2.0.0", got)
	}
	put("3.0.0", 3)
	if got := load("A"); got != "2.0.0" {
		t.Errorf("A after re-pinning = %s, want 2.0.0", got)
	}
}
