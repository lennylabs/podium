package identity

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// idpLink is an http.RoundTripper between the verifier and its test IdP. It
// counts JWKS fetches, can cut the IdP off, and can hold JWKS fetches at a gate
// so a test observes the verifier while a fetch is in progress.
type idpLink struct {
	base     http.RoundTripper
	down     atomic.Bool
	jwksHits atomic.Int32
	// gate, when non-nil, holds every JWKS fetch until it is closed, and
	// entered receives one value per fetch that reached the gate. Both are set
	// before the requests under test start.
	gate    chan struct{}
	entered chan struct{}
}

func (l *idpLink) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, "/jwks") {
		l.jwksHits.Add(1)
		if l.gate != nil {
			l.entered <- struct{}{}
			<-l.gate
		}
	}
	if l.down.Load() {
		return nil, errors.New("idp unreachable")
	}
	return l.base.RoundTrip(r)
}

// staleFixture is a primed verifier on a controllable clock and IdP link,
// with a long-lived token signed by key-1.
type staleFixture struct {
	idp  *testIdP
	v    *OIDCVerifier
	link *idpLink
	now  time.Time
	raw  string
}

// newStaleFixture primes a verifier with ttl and opts, then returns it with a
// token signed by key-1 that stays unexpired for 60 days.
func newStaleFixture(t *testing.T, ttl time.Duration, opts ...OIDCOption) *staleFixture {
	t.Helper()
	f := &staleFixture{idp: newTestIdP(t), now: time.Now()}
	f.v = NewOIDCVerifier(f.idp.issuer(), testAudiences, ttl, opts...)
	f.link = &idpLink{base: http.DefaultTransport}
	f.v.httpc = &http.Client{Transport: f.link, Timeout: 10 * time.Second}
	f.v.clock = func() time.Time { return f.now }
	if err := f.v.Prime(); err != nil {
		t.Fatalf("Prime: %v", err)
	}
	claims := validClaims(f.idp.issuer(), testAudience)
	claims["exp"] = f.now.Add(60 * 24 * time.Hour).Unix()
	f.raw = f.idp.sign(t, "key-1", claims)
	return f
}

// Spec: §6.3.3 — once the cached key set's age reaches the cache TTL plus the
// stale grace and the refresh fails, verification fails closed and the request
// is anonymous. The token is signed by a key the IdP has since withdrawn, so a
// verifier that kept the stale set would admit a caller the IdP no longer
// vouches for.
func TestOIDCVerifier_StaleKeySetPastGraceFailsClosed(t *testing.T) {
	t.Parallel()
	idp := newTestIdP(t)
	v := NewOIDCVerifier(idp.issuer(), testAudiences, 300*time.Second)
	now := time.Now()
	v.clock = func() time.Time { return now }
	if err := v.Prime(); err != nil {
		t.Fatal(err)
	}
	claims := validClaims(idp.issuer(), testAudience)
	claims["exp"] = now.Add(60 * 24 * time.Hour).Unix()
	raw := idp.sign(t, "key-1", claims)

	// The IdP withdraws key-1 and the registry loses reachability to it.
	idp.rotate(t, "key-2")
	idp.srv.Close()
	now = now.Add(30 * 24 * time.Hour)

	id, err := v.Verify(raw)
	if !errors.Is(err, ErrKeySetUnavailable) {
		t.Fatalf("Verify 30 days past the TTL with the JWKS unreachable: err = %v, authenticated = %v; want ErrKeySetUnavailable", err, id.IsAuthenticated)
	}
	if id.IsAuthenticated {
		t.Errorf("identity = %+v, want no authenticated identity", id)
	}
}

// Spec: §6.3.3 — the bound sits at exactly TTL plus grace: one instant before
// it the cached set still verifies while the IdP is unreachable, and at it the
// set verifies nothing.
func TestOIDCVerifier_StaleGraceBoundary(t *testing.T) {
	t.Parallel()
	f := newStaleFixture(t, 300*time.Second)
	start := f.now
	f.link.down.Store(true)

	f.now = start.Add(300*time.Second + DefaultJWKSStaleGrace - time.Nanosecond)
	if _, err := f.v.Verify(f.raw); err != nil {
		t.Fatalf("Verify inside the default grace: %v, want the cached key set to verify", err)
	}
	f.now = start.Add(300*time.Second + DefaultJWKSStaleGrace)
	if _, err := f.v.Verify(f.raw); !errors.Is(err, ErrKeySetUnavailable) {
		t.Fatalf("Verify at TTL+grace: err = %v, want ErrKeySetUnavailable", err)
	}
}

// Spec: §6.3.3 — a grace of 0 stops using the cached set as soon as it is
// older than the TTL and a refresh has failed.
func TestOIDCVerifier_ZeroStaleGraceFailsClosedAtTTL(t *testing.T) {
	t.Parallel()
	f := newStaleFixture(t, 300*time.Second, WithJWKSStaleGrace(0))
	f.link.down.Store(true)
	f.now = f.now.Add(300 * time.Second)
	if _, err := f.v.Verify(f.raw); !errors.Is(err, ErrKeySetUnavailable) {
		t.Fatalf("Verify at the TTL with no grace: err = %v, want ErrKeySetUnavailable", err)
	}
}

// Spec: §13.12 — a negative grace leaves the default in place.
func TestWithJWKSStaleGrace_NegativeKeepsDefault(t *testing.T) {
	t.Parallel()
	v := NewOIDCVerifier("https://idp.acme.com", testAudiences, 0, WithJWKSStaleGrace(-time.Second))
	if v.staleGrace != DefaultJWKSStaleGrace {
		t.Errorf("staleGrace = %v, want %v", v.staleGrace, DefaultJWKSStaleGrace)
	}
}

// Spec: §6.3.3 — the fail-closed state lasts until a refresh succeeds: once
// the IdP is reachable again, the next request refreshes the set and
// verifies, and the grace counts from that new fetch.
func TestOIDCVerifier_RecoversWhenRefreshSucceeds(t *testing.T) {
	t.Parallel()
	f := newStaleFixture(t, 300*time.Second, WithJWKSStaleGrace(0))
	f.link.down.Store(true)
	f.now = f.now.Add(time.Hour)
	if _, err := f.v.Verify(f.raw); !errors.Is(err, ErrKeySetUnavailable) {
		t.Fatalf("Verify while unreachable: err = %v, want ErrKeySetUnavailable", err)
	}
	f.link.down.Store(false)
	id, err := f.v.Verify(f.raw)
	if err != nil || !id.IsAuthenticated {
		t.Fatalf("Verify after the IdP returned: id = %+v, err = %v; want an authenticated caller", id, err)
	}
}

// Spec: §6.3.3 — the bound also covers a kid absent from the cached set: past
// TTL plus grace such a token is anonymous rather than rejected, and inside
// the grace a kid no usable set publishes is still auth.untrusted_token.
func TestOIDCVerifier_UnknownKidAgainstStaleSet(t *testing.T) {
	t.Parallel()
	f := newStaleFixture(t, 300*time.Second)
	f.idp.addKey(t, "key-new")
	unknown := f.idp.sign(t, "key-new", validClaims(f.idp.issuer(), testAudience))
	start := f.now
	f.link.down.Store(true)

	f.now = start.Add(400 * time.Second)
	if _, err := f.v.Verify(unknown); !errors.Is(err, ErrUntrustedToken) {
		t.Errorf("unknown kid inside the grace: err = %v, want ErrUntrustedToken", err)
	}
	f.now = start.Add(time.Hour)
	if _, err := f.v.Verify(unknown); !errors.Is(err, ErrKeySetUnavailable) {
		t.Errorf("unknown kid past the grace: err = %v, want ErrKeySetUnavailable", err)
	}
}

// Spec: §6.3.3 — a kid miss against a fresh set refreshes once, and when that
// refresh fails the token is rejected as auth.untrusted_token rather than
// anonymous, because the fresh set is usable and does not publish the kid.
func TestOIDCVerifier_UnknownKidRefreshFailsAgainstFreshSet(t *testing.T) {
	t.Parallel()
	f := newStaleFixture(t, 300*time.Second)
	f.idp.addKey(t, "key-new")
	unknown := f.idp.sign(t, "key-new", validClaims(f.idp.issuer(), testAudience))
	f.link.down.Store(true)
	before := f.link.jwksHits.Load()
	_, err := f.v.Verify(unknown)
	if !errors.Is(err, ErrUntrustedToken) || !strings.Contains(err.Error(), "refresh failed") {
		t.Errorf("err = %v, want ErrUntrustedToken naming the failed refresh", err)
	}
	if got := f.link.jwksHits.Load() - before; got != 1 {
		t.Errorf("JWKS fetches for one kid miss = %d, want 1", got)
	}
}

// Spec: §6.3.3 — the key-set fetch runs without the verifier's lock, so a hung
// IdP does not block work that needs no refresh. AcceptedIssuers takes the same
// lock the fetch used to hold for the whole HTTP round trip.
func TestOIDCVerifier_RefreshDoesNotHoldLock(t *testing.T) {
	t.Parallel()
	f := newStaleFixture(t, 300*time.Second)
	f.link.gate = make(chan struct{})
	f.link.entered = make(chan struct{}, 1)
	f.now = f.now.Add(400 * time.Second)

	verified := make(chan error, 1)
	go func() {
		_, err := f.v.Verify(f.raw)
		verified <- err
	}()
	<-f.link.entered

	issuers := make(chan []string, 1)
	go func() { issuers <- f.v.AcceptedIssuers() }()
	select {
	case <-issuers:
	case <-time.After(5 * time.Second):
		close(f.link.gate)
		t.Fatal("AcceptedIssuers blocked while a JWKS fetch was in progress")
	}
	close(f.link.gate)
	if err := <-verified; err != nil {
		t.Errorf("Verify after the gated refresh: %v", err)
	}
}

// Spec: §6.3.3 — at most one key-set fetch runs at a time, and a request that
// needs a refresh while one runs waits for that fetch's result. Every request
// joins the gated fetch before it is released, so exactly one JWKS fetch is
// issued for all of them, and each sees its outcome (here, a failure past the
// grace, so every request is anonymous).
func TestOIDCVerifier_RefreshIsSingleFlight(t *testing.T) {
	t.Parallel()
	f := newStaleFixture(t, 300*time.Second, WithJWKSStaleGrace(0))
	const n = 8
	f.link.gate = make(chan struct{})
	f.link.entered = make(chan struct{}, n)
	f.link.down.Store(true)
	f.now = f.now.Add(time.Hour)
	before := f.link.jwksHits.Load()

	errs := make(chan error, n)
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.v.Verify(f.raw)
			errs <- err
		}()
	}
	<-f.link.entered
	deadline := time.Now().Add(10 * time.Second)
	for {
		f.v.mu.Lock()
		joined := 0
		if f.v.refreshing != nil {
			joined = f.v.refreshing.waiters
		}
		f.v.mu.Unlock()
		if joined == n-1 {
			break
		}
		if time.Now().After(deadline) {
			close(f.link.gate)
			t.Fatalf("only %d of %d requests joined the in-flight refresh", joined, n-1)
		}
		time.Sleep(time.Millisecond)
	}
	close(f.link.gate)
	wg.Wait()
	close(errs)

	if got := f.link.jwksHits.Load() - before; got != 1 {
		t.Errorf("JWKS fetches for %d concurrent requests = %d, want 1", n, got)
	}
	for err := range errs {
		if !errors.Is(err, ErrKeySetUnavailable) {
			t.Errorf("err = %v, want ErrKeySetUnavailable", err)
		}
	}
}
