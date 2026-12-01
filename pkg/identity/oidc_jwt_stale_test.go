package identity

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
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
			if err := l.waitGate(r); err != nil {
				return nil, err
			}
		}
	}
	if l.down.Load() {
		return nil, errors.New("idp unreachable")
	}
	return l.base.RoundTrip(r)
}

// gateHoldLimit bounds how long the gate holds a fetch.
const gateHoldLimit = 10 * time.Second

// waitGate holds a fetch until the gate closes. It returns early with an
// error when the request's context ends or the hold lasts gateHoldLimit.
// Without the early return, a regression in which a request waits for the
// fetch the test holds would hang the test until the go test timeout, because
// http.Client does not return while a RoundTripper ignores the request's
// context. With it, such a regression fails within the hold limit.
func (l *idpLink) waitGate(r *http.Request) error {
	timer := time.NewTimer(gateHoldLimit)
	defer timer.Stop()
	select {
	case <-l.gate:
		return nil
	case <-r.Context().Done():
		return r.Context().Err()
	case <-timer.C:
		return errors.New("idpLink: the gate held the JWKS fetch past its limit")
	}
}

// staleFixture is a primed verifier on a controllable clock and IdP link,
// with a long-lived token signed by key-1.
type staleFixture struct {
	idp  *testIdP
	v    *OIDCVerifier
	link *idpLink
	raw  string

	// mu guards now, which the verifier reads from a background refresh
	// while the test moves it.
	mu  sync.Mutex
	now time.Time
}

// at is the fixture clock the verifier reads.
func (f *staleFixture) at() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

// set moves the fixture clock to t.
func (f *staleFixture) set(t time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = t
}

// waitIdle waits for the key-set fetch in progress, if any, to finish. A
// request that starts a background refresh registers it before it returns, so
// a test calls waitIdle after the request to observe the fetch's outcome.
func (f *staleFixture) waitIdle() {
	f.v.mu.Lock()
	r := f.v.refreshing
	f.v.mu.Unlock()
	if r != nil {
		<-r.done
	}
}

// newStaleFixture primes a verifier with ttl and opts, then returns it with a
// token signed by key-1 that stays unexpired for 60 days.
func newStaleFixture(t *testing.T, ttl time.Duration, opts ...OIDCOption) *staleFixture {
	t.Helper()
	f := &staleFixture{idp: newTestIdP(t), now: time.Now()}
	f.v = NewOIDCVerifier(f.idp.issuer(), testAudiences, ttl, opts...)
	f.link = &idpLink{base: http.DefaultTransport}
	f.v.httpc = &http.Client{Transport: f.link, Timeout: 10 * time.Second}
	f.v.clock = f.at
	if err := f.v.Prime(); err != nil {
		t.Fatalf("Prime: %v", err)
	}
	claims := validClaims(f.idp.issuer(), testAudience)
	claims["exp"] = f.at().Add(60 * 24 * time.Hour).Unix()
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
	start := f.at()
	f.link.down.Store(true)

	f.set(start.Add(300*time.Second + DefaultJWKSStaleGrace - time.Nanosecond))
	if _, err := f.v.Verify(f.raw); err != nil {
		t.Fatalf("Verify inside the default grace: %v, want the cached key set to verify", err)
	}
	f.set(start.Add(300*time.Second + DefaultJWKSStaleGrace))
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
	f.set(f.at().Add(300 * time.Second))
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
// the IdP is reachable again and the backoff after the failed fetch has
// passed, a request past the grace is still anonymous but starts the refresh,
// and the requests after that fetch succeeds verify.
func TestOIDCVerifier_RecoversWhenRefreshSucceeds(t *testing.T) {
	t.Parallel()
	f := newStaleFixture(t, 300*time.Second, WithJWKSStaleGrace(0))
	f.link.down.Store(true)
	f.set(f.at().Add(time.Hour))
	if _, err := f.v.Verify(f.raw); !errors.Is(err, ErrKeySetUnavailable) {
		t.Fatalf("Verify while unreachable: err = %v, want ErrKeySetUnavailable", err)
	}
	f.waitIdle()
	f.link.down.Store(false)
	f.set(f.at().Add(fetchBackoffMin + fetchBackoffSpread))
	if _, err := f.v.Verify(f.raw); !errors.Is(err, ErrKeySetUnavailable) {
		t.Fatalf("Verify that starts the refresh: err = %v, want ErrKeySetUnavailable", err)
	}
	f.waitIdle()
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
	start := f.at()
	f.link.down.Store(true)

	f.set(start.Add(400 * time.Second))
	if _, err := f.v.Verify(unknown); !errors.Is(err, ErrUntrustedToken) {
		t.Errorf("unknown kid inside the grace: err = %v, want ErrUntrustedToken", err)
	}
	f.set(start.Add(time.Hour))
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
	f.set(f.at().Add(400 * time.Second))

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
	f := newStaleFixture(t, 300*time.Second)
	const n = 8
	f.idp.addKey(t, "key-new")
	unknown := f.idp.sign(t, "key-new", validClaims(f.idp.issuer(), testAudience))
	f.link.gate = make(chan struct{})
	f.link.entered = make(chan struct{}, n)
	f.link.down.Store(true)
	before := f.link.jwksHits.Load()

	errs := make(chan error, n)
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.v.Verify(unknown)
			errs <- err
		}()
	}
	<-f.link.entered
	deadline := time.Now().Add(10 * time.Second)
	for {
		// TryLock rather than Lock: an implementation that held the lock
		// across the gated fetch would block a Lock here until the package
		// timeout, while TryLock lets the deadline below fail the test.
		joined := -1
		if f.v.mu.TryLock() {
			joined = 0
			if f.v.refreshing != nil {
				joined = f.v.refreshing.waiters
			}
			f.v.mu.Unlock()
		}
		if joined == n {
			break
		}
		if time.Now().After(deadline) {
			close(f.link.gate)
			t.Fatalf("only %d of %d requests joined the in-flight refresh", joined, n)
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
		if !errors.Is(err, ErrUntrustedToken) {
			t.Errorf("err = %v, want ErrUntrustedToken", err)
		}
	}
}

// Spec: §6.3.3 — after a failed fetch the registry starts no fetch for the
// 2 to 4 second backoff, and a request inside the grace verifies against the
// cached set at once. Once the backoff has passed, the next request fetches.
func TestOIDCVerifier_BackoffServesStaleKeysWithoutFetch(t *testing.T) {
	t.Parallel()
	f := newStaleFixture(t, 300*time.Second)
	f.link.down.Store(true)
	f.set(f.at().Add(400 * time.Second))

	before := f.link.jwksHits.Load()
	if _, err := f.v.Verify(f.raw); err != nil {
		t.Fatalf("first Verify inside the grace: %v", err)
	}
	f.waitIdle()
	if got := f.link.jwksHits.Load() - before; got != 1 {
		t.Fatalf("JWKS fetches for the first stale request = %d, want 1", got)
	}
	if _, err := f.v.Verify(f.raw); err != nil {
		t.Fatalf("Verify during the backoff: %v, want the cached set to verify", err)
	}
	if got := f.link.jwksHits.Load() - before; got != 1 {
		t.Errorf("JWKS fetches after a second request inside the backoff = %d, want 1", got)
	}
	f.set(f.at().Add(4 * time.Second))
	if _, err := f.v.Verify(f.raw); err != nil {
		t.Fatalf("Verify after the backoff: %v", err)
	}
	f.waitIdle()
	if got := f.link.jwksHits.Load() - before; got != 2 {
		t.Errorf("JWKS fetches once the backoff has passed = %d, want 2", got)
	}
}

// Spec: §6.3.3 — past the grace, a request during the backoff fails closed at
// once without waiting on a fetch. The JWKS endpoint is held at a gate after
// the first failure, so a request that fetched would block on it.
func TestOIDCVerifier_BackoffPastGraceFailsClosedWithoutWaiting(t *testing.T) {
	t.Parallel()
	f := newStaleFixture(t, 300*time.Second, WithJWKSStaleGrace(0))
	f.link.down.Store(true)
	f.set(f.at().Add(time.Hour))
	if _, err := f.v.Verify(f.raw); !errors.Is(err, ErrKeySetUnavailable) {
		t.Fatalf("first Verify past the grace: err = %v, want ErrKeySetUnavailable", err)
	}
	f.waitIdle()
	before := f.link.jwksHits.Load()
	f.link.gate = make(chan struct{})
	f.link.entered = make(chan struct{}, 1)
	defer close(f.link.gate)

	done := make(chan error, 1)
	go func() {
		_, err := f.v.Verify(f.raw)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrKeySetUnavailable) {
			t.Errorf("Verify during the backoff: err = %v, want ErrKeySetUnavailable", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Verify past the grace during the backoff waited on a fetch")
	}
	if got := f.link.jwksHits.Load() - before; got != 0 {
		t.Errorf("JWKS fetches during the backoff = %d, want 0", got)
	}
}

// Spec: §6.3.3 — a kid absent from a fresh set refreshes once; when that fetch
// fails, a second kid miss during the backoff issues no fetch and is still
// auth.untrusted_token.
func TestOIDCVerifier_BackoffUnknownKidAgainstFreshSet(t *testing.T) {
	t.Parallel()
	f := newStaleFixture(t, 300*time.Second)
	f.idp.addKey(t, "key-new")
	unknown := f.idp.sign(t, "key-new", validClaims(f.idp.issuer(), testAudience))
	f.link.down.Store(true)
	before := f.link.jwksHits.Load()
	for i := range 2 {
		if _, err := f.v.Verify(unknown); !errors.Is(err, ErrUntrustedToken) {
			t.Errorf("kid miss %d: err = %v, want ErrUntrustedToken", i, err)
		}
	}
	if got := f.link.jwksHits.Load() - before; got != 1 {
		t.Errorf("JWKS fetches for two kid misses inside the backoff = %d, want 1", got)
	}
}

// Spec: §6.3.3 — each backoff delay lies from 2 to 4 seconds.
func TestDefaultFetchBackoffRange(t *testing.T) {
	t.Parallel()
	for range 1000 {
		if d := defaultFetchBackoff(); d < 2*time.Second || d >= 4*time.Second {
			t.Fatalf("defaultFetchBackoff() = %v, want a delay in [2s, 4s)", d)
		}
	}
}

// verifyWithin runs Verify on raw and reports its error, failing the test when
// Verify does not return within d. The fixture's JWKS fetch is held at a gate,
// so a Verify that waited on the fetch would not return.
func verifyWithin(t *testing.T, f *staleFixture, raw string, d time.Duration) (bool, error) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := f.v.Verify(raw)
		done <- err
	}()
	select {
	case err := <-done:
		return true, err
	case <-time.After(d):
		return false, nil
	}
}

// Spec: §6.3.3 — the refresh runs in the background. A request that finds the
// cached set past its TTL starts the fetch and does not wait for it: inside the
// grace it verifies against the cached set at once, and past the grace it
// fails closed at once. The JWKS endpoint is held at a gate, so a request that
// waited on the fetch would not return until the gate opens.
func TestOIDCVerifier_StaleRequestsDoNotWaitOnFetch(t *testing.T) {
	t.Parallel()
	f := newStaleFixture(t, 300*time.Second)
	f.link.gate = make(chan struct{})
	f.link.entered = make(chan struct{}, 4)
	defer close(f.link.gate)
	start := f.at()

	f.set(start.Add(400 * time.Second))
	returned, err := verifyWithin(t, f, f.raw, 2*time.Second)
	if !returned {
		t.Fatal("a request inside the grace waited on the key-set fetch")
	}
	if err != nil {
		t.Errorf("Verify inside the grace while the fetch hangs: %v, want the cached set to verify", err)
	}

	f.set(start.Add(time.Hour))
	returned, err = verifyWithin(t, f, f.raw, 2*time.Second)
	if !returned {
		t.Fatal("a request past the grace waited on the key-set fetch")
	}
	if !errors.Is(err, ErrKeySetUnavailable) {
		t.Errorf("Verify past the grace while the fetch hangs: err = %v, want ErrKeySetUnavailable", err)
	}
}

// Spec: §6.3.3 — with a grace of 0, every token-bearing request is anonymous
// from the moment the cached set reaches the TTL until the refresh the first
// such request starts completes, not only that first request. The IdP is
// healthy and its JWKS response is held at a gate, so the refresh is in flight
// for every request below; once it lands, a request verifies.
func TestOIDCVerifier_ZeroGraceAnonymousUntilRefreshCompletes(t *testing.T) {
	t.Parallel()
	f := newStaleFixture(t, 300*time.Second, WithJWKSStaleGrace(0))
	f.link.gate = make(chan struct{})
	f.link.entered = make(chan struct{}, 1)
	f.set(f.at().Add(300 * time.Second))

	for i := range 5 {
		returned, err := verifyWithin(t, f, f.raw, 2*time.Second)
		if !returned {
			close(f.link.gate)
			t.Fatalf("request %d waited on the refresh", i)
		}
		if !errors.Is(err, ErrKeySetUnavailable) {
			t.Errorf("request %d while the refresh is in flight: err = %v, want ErrKeySetUnavailable", i, err)
		}
	}
	close(f.link.gate)
	f.waitIdle()
	if id, err := f.v.Verify(f.raw); err != nil || !id.IsAuthenticated {
		t.Errorf("request after the refresh completed: id = %+v, err = %v; want an authenticated caller", id, err)
	}
}

// Spec: §6.3.3 — a kid the cached set publishes starts no refresh, so while
// the set is fresh a token signed by key material the issuer replaced under
// the same kid is rejected with auth.untrusted_token and no fetch is made.
func TestOIDCVerifier_SameKidReplacementRejectedWhileFresh(t *testing.T) {
	t.Parallel()
	f := newStaleFixture(t, 300*time.Second)
	priv := f.idp.rotate(t, "key-1")
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, validClaims(f.idp.issuer(), testAudience))
	tok.Header["kid"] = "key-1"
	raw, err := tok.SignedString(priv)
	if err != nil {
		t.Fatal(err)
	}
	before := f.link.jwksHits.Load()
	if _, err := f.v.Verify(raw); !errors.Is(err, ErrUntrustedToken) {
		t.Errorf("token under a replaced kid while the set is fresh: err = %v, want ErrUntrustedToken", err)
	}
	// A refresh the request started is registered before Verify returns, so
	// checking for it here does not depend on the fetch's timing; waitIdle
	// then lets any such fetch reach the transport before the count.
	f.v.mu.Lock()
	started := f.v.refreshing != nil
	f.v.mu.Unlock()
	if started {
		t.Error("a known kid in a fresh set started a refresh")
	}
	f.waitIdle()
	if got := f.link.jwksHits.Load() - before; got != 0 {
		t.Errorf("JWKS fetches for a known kid in a fresh set = %d, want 0", got)
	}
}
