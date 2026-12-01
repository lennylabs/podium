package core

import (
	"context"
	"fmt"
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
	return sessionKey{tenant: tenant, session: session, id: "x"}
}

// Spec: §4.7.6 — the memo keeps at most the limit of pins per tenant. Each
// record beyond it evicts the tenant's least recently used pin, a lookup
// counts as a use, and another tenant's pins neither count toward the limit
// nor are evicted by it.
func TestSessionPins_LimitPerTenantEvictsLeastRecentlyUsed(t *testing.T) {
	t.Parallel()
	c := clock.NewFrozen(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	p := newSessionPins(SessionPinBounds{Limit: 3, IdleTimeout: time.Hour, Clock: c})
	p.record(pinKey("globex", "g"), "9.0.0")
	for i := range 3 {
		c.Advance(time.Second)
		p.record(pinKey("acme", fmt.Sprint("s", i)), "1.0.0")
	}
	c.Advance(time.Second)
	if _, ok := p.lookup(pinKey("acme", "s0")); !ok {
		t.Fatal("s0 was evicted before the limit was exceeded")
	}
	for i := 3; i < 1000; i++ {
		c.Advance(time.Second)
		p.record(pinKey("acme", fmt.Sprint("s", i)), "1.0.0")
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
	if v, ok := p.lookup(pinKey("globex", "g")); !ok || v != "9.0.0" {
		t.Errorf("globex pin = (%q, %v), want 9.0.0 kept", v, ok)
	}

	// A lookup refreshes recency: s997 is used, so the next record evicts s998.
	p.lookup(pinKey("acme", "s997"))
	c.Advance(time.Second)
	p.record(pinKey("acme", "s1000"), "1.0.0")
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
	p.record(pinKey("acme", "a"), "1.0.0")
	p.record(pinKey("acme", "b"), "1.0.0")
	c.Advance(time.Hour)
	if _, ok := p.lookup(pinKey("acme", "a")); !ok {
		t.Fatal("a pin used exactly at the idle timeout was dropped")
	}
	c.Advance(time.Hour + time.Nanosecond)
	if _, ok := p.lookup(pinKey("acme", "a")); ok {
		t.Error("a pin idle past the timeout was reused")
	}
	p.record(pinKey("acme", "c"), "1.0.0")
	if n := p.count("acme"); n != 1 {
		t.Errorf("acme holds %d pins after a record, want 1 (idle b dropped)", n)
	}

	// A tenant whose last pin is dropped leaves the memo.
	p.record(pinKey("globex", "g"), "1.0.0")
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
				p.record(k, "1.0.0")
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
