package identity

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/outbound"
)

// OIDCJWT is the server-side oidc-jwt provider (§6.3.3). It verifies the
// caller's IdP-signed JWT against the issuer's JWKS on every request,
// whichever accepted location the token arrived in.
// Identity is resolved from the request by the request-time verifier
// (OIDCVerifier.Verify), so Resolve is never called on the server path; it
// returns an error to make a stray client-side use loud rather than silent.
type OIDCJWT struct{}

// ID returns "oidc-jwt".
func (OIDCJWT) ID() string { return "oidc-jwt" }

// Resolve reports that oidc-jwt resolves identity from the inbound request
// rather than acquiring a token to present.
func (OIDCJWT) Resolve(context.Context) (Identity, error) {
	return Identity{}, errServerSideProvider
}

// errServerSideProvider is returned by the Resolve method of the
// registry-process providers (oidc-jwt, trusted-headers), which resolve the
// caller from the inbound request and have no token of their own to present.
var errServerSideProvider = errors.New("identity: server-side provider resolves the caller from the request, not via Resolve")

// UntrustedTokenError reports that an oidc-jwt token failed verification
// (§6.3.3), in either accepted credential location. It wraps ErrUntrustedToken so existing errors.Is
// checks keep working, and carries the token's issuer so the HTTP boundary can
// populate the §6.10 envelope's details.token_iss. Issuer is "" when the token
// was malformed before the iss claim could be read.
type UntrustedTokenError struct {
	Issuer string
	Reason string
}

func (e *UntrustedTokenError) Error() string {
	if e.Issuer != "" {
		return fmt.Sprintf("identity: untrusted_token: %s: %s", e.Issuer, e.Reason)
	}
	return "identity: untrusted_token: " + e.Reason
}

// Unwrap lets errors.Is(err, ErrUntrustedToken) match an *UntrustedTokenError.
func (e *UntrustedTokenError) Unwrap() error { return ErrUntrustedToken }

// ErrKeySetUnavailable reports that the issuer JWKS could not be fetched and no
// cached key set is available, so the caller's token cannot be verified. Per
// §6.3.3 the request is then treated as anonymous (public visibility only)
// rather than rejected, distinguishing a transient IdP outage from a token
// that actually fails verification.
var ErrKeySetUnavailable = errors.New("identity: key_set_unavailable")

// errJWKSFetch is the internal sentinel for a JWKS/discovery fetch failure with
// no usable cache; Verify maps it to ErrKeySetUnavailable.
var errJWKSFetch = errors.New("jwks fetch failed")

// DefaultJWKSStaleGrace is the §13.12 default of
// PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS: how long past the cache TTL a cached
// key set keeps verifying tokens while every refresh fails (§6.3.3).
const DefaultJWKSStaleGrace = 300 * time.Second

// DefaultJWKSCacheTTL is the §13.12 default of
// PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS, which a non-positive value selects.
const DefaultJWKSCacheTTL = 300 * time.Second

// DefaultSubjectClaim and DefaultGroupsClaim are the §6.3.3 claims a token's
// subject and group membership are read from when no claim name is
// configured.
const (
	DefaultSubjectClaim = "sub"
	DefaultGroupsClaim  = "groups"
)

// untrustedToken builds an *UntrustedTokenError for issuer with reason.
func untrustedToken(issuer, reason string) error {
	return &UntrustedTokenError{Issuer: issuer, Reason: reason}
}

// oidcAllowedAlgs is the set of JWT signing algorithms the oidc-jwt verifier
// accepts. Symmetric (HS*) and "none" are excluded: a JWKS publishes
// asymmetric public keys, and accepting HS* would let an attacker sign with
// the public key as the HMAC secret.
var oidcAllowedAlgs = []string{"RS256", "RS384", "RS512", "ES256", "ES384", "ES512", "EdDSA", AlgMLDSA87}

// OIDCVerifier verifies an OIDC JWT against the issuer's JWKS (§6.3.3
// oidc-jwt). It receives the raw token with no knowledge of the location it
// arrived in, so it verifies both accepted locations identically. It resolves the JWKS URI from the issuer's OIDC discovery
// document at ${issuer}/.well-known/openid-configuration and caches the key set
// for cacheTTL, refreshing when the cache is older than cacheTTL or when a
// token presents a kid absent from the cached set (key rotation). It accepts a
// token whose iss is the configured issuer or the access_token_issuer that same
// discovery document publishes; the signing keys come from the configured
// issuer's jwks_uri under either accepted value.
type OIDCVerifier struct {
	issuer   string
	cacheTTL time.Duration

	// staleGrace bounds how long past cacheTTL the cached key set stays usable
	// while refreshes fail (§6.3.3). Past cacheTTL+staleGrace the set verifies
	// nothing until a refresh succeeds. Written once at construction.
	staleGrace time.Duration

	// audiences is the accepted-audience set (§6.3.3). A token satisfies the
	// aud check when its claim carries at least one member, and the first
	// member is the canonical audience (§6.3.4). It is normalized and copied
	// at construction, and is read without holding v.mu like subjectClaim and
	// groupsClaim, because nothing writes it after construction.
	audiences []string

	// subjectClaim and groupsClaim name the claims the caller's subject and
	// group membership are read from (§6.3.3). An empty value selects the
	// default key ("sub" and "groups"). Both are written once, at
	// construction, and are read without holding v.mu, because nothing writes
	// them after the verifier serves its first request.
	subjectClaim string
	groupsClaim  string
	// claimOpts are the claim-recording rules, such as AcceptUnverifiedEmail.
	// Written at construction and read without v.mu, like the claim names.
	claimOpts []ClaimOption

	// httpc and clock are overridable by tests in-package.
	httpc *http.Client
	clock func() time.Time

	mu      sync.Mutex
	jwksURI string
	// accessTokenIssuer is the access_token_issuer the configured issuer's
	// discovery document publishes, trailing-slash-trimmed like issuer, and
	// empty when the document names none (§6.3.3). It is a second accepted
	// value for a token's iss claim and is never dereferenced.
	accessTokenIssuer string
	keys              map[string]any // kid -> *rsa.PublicKey | *ecdsa.PublicKey | ed25519.PublicKey | *mldsa.PublicKey
	fetchedAt         time.Time
	// loggedBelowMinimum holds the key IDs of RSA keys below the identity
	// key minimum that the verifier has logged, so each is logged once for
	// the life of the process rather than on every refresh (§6.3.3). Guarded
	// by mu.
	loggedBelowMinimum map[string]bool
	// loggedWeak holds the key IDs of P-256 and Ed25519 keys whose first
	// fetch the verifier has warned about (§6.3.3). Guarded by mu.
	loggedWeak map[string]bool
	// profile is the cryptography profile applied to the key set and to
	// each token; it is written at construction.
	profile cryptoprofile.Settings
	// logf writes the below-minimum log line. It is log.Printf outside
	// tests, which substitute it in-package; it is written at construction.
	logf func(format string, args ...any)
	// refreshing is the discovery-and-JWKS fetch in progress, nil when none
	// runs. It makes the fetch single-flight (§6.3.3): the fetch runs without
	// v.mu held, so a hung IdP never blocks a request the cached set can
	// serve, and a request that needs a refresh while one runs waits for that
	// fetch's result instead of issuing a second one.
	refreshing *jwksRefresh
	// retryAt is the end of the §6.3.3 backoff after a failed fetch, zero when
	// the last fetch succeeded; lastFetchErr is that failure. Both are guarded
	// by mu.
	retryAt      time.Time
	lastFetchErr error
	// backoff draws the delay after a failed fetch. Tests substitute it
	// in-package; it is written at construction.
	backoff func() time.Duration
}

// jwksRefresh is one in-progress key-set fetch. err is written before done is
// closed and read only after, so the close orders the two.
type jwksRefresh struct {
	done chan struct{}
	err  error
	// waiters counts the requests that joined this fetch rather than starting
	// their own. It is guarded by the verifier's mu, and the single-flight
	// test reads it to know every request has joined before the fetch ends.
	waiters int
}

// keySetState classifies the cached key set by age against the TTL and the
// stale grace (§6.3.3).
type keySetState int

const (
	// keySetFresh is a set younger than the TTL; it needs no refresh.
	keySetFresh keySetState = iota
	// keySetStale is a set past the TTL and inside the grace; it is refreshed,
	// and it stays usable when the refresh fails.
	keySetStale
	// keySetExpired is a missing set, or one whose age reached TTL+grace; it
	// verifies nothing until a refresh succeeds.
	keySetExpired
)

// OIDCOption configures an OIDCVerifier during construction.
type OIDCOption func(*OIDCVerifier)

// WithSubjectClaim names the claim the verifier reads as the caller's subject
// in place of "sub" (§6.3.3 PODIUM_OAUTH_SUBJECT_CLAIM). The named claim is
// read alone: a token that does not carry it is rejected with
// auth.untrusted_token, and there is no fallback to "sub". An empty name
// leaves the default in place.
func WithSubjectClaim(name string) OIDCOption {
	return func(v *OIDCVerifier) { v.subjectClaim = name }
}

// WithJWKSStaleGrace sets how long past the cache TTL the cached key set keeps
// verifying tokens while every refresh fails (§6.3.3,
// PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS). Zero allows no grace. A negative
// value leaves DefaultJWKSStaleGrace in place.
func WithJWKSStaleGrace(d time.Duration) OIDCOption {
	return func(v *OIDCVerifier) {
		if d >= 0 {
			v.staleGrace = d
		}
	}
}

// WithClaimOptions sets the claim-recording rules the verifier applies to a
// verified token, such as AcceptUnverifiedEmail (§4.6).
func WithClaimOptions(opts ...ClaimOption) OIDCOption {
	return func(v *OIDCVerifier) { v.claimOpts = append(v.claimOpts, opts...) }
}

// WithGroupsClaim names the claim the verifier reads for group membership in
// place of "groups" (§6.3.3 PODIUM_OAUTH_GROUPS_CLAIM). An empty name leaves
// the default in place.
func WithGroupsClaim(name string) OIDCOption {
	return func(v *OIDCVerifier) { v.groupsClaim = name }
}

// NormalizeAudiences returns the accepted-audience set formed from in
// (§6.3.3): each entry is trimmed of surrounding whitespace, blank entries are
// dropped, duplicates are collapsed keeping the first occurrence, and the
// remaining order is preserved so the first entry stays canonical (§6.3.4).
// The result is a fresh slice, so it does not alias the caller's.
//
// Dropping blank entries is a security predicate rather than tidiness. The JWT
// validator rejects a token whose aud is absent, empty, or [""], but for an aud
// such as ["", "x"] it falls through to a membership test that a blank
// configured entry would satisfy.
//
// The helper is exported because internal/serverboot resolves the same set from
// the environment and the config file and must apply this rule, and pkg/
// cannot import internal/.
func NormalizeAudiences(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, a := range in {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if _, dup := seen[a]; dup {
			continue
		}
		seen[a] = struct{}{}
		out = append(out, a)
	}
	return out
}

// NewOIDCVerifier returns a verifier for issuer that validates the aud claim
// against the accepted-audience set formed from audiences by
// NormalizeAudiences, and caches the issuer JWKS for cacheTTL. A non-positive
// cacheTTL falls back to the §13.12 default of 300 seconds. WithSubjectClaim
// and WithGroupsClaim name the claims the caller's subject and group
// membership are read from; without them the verifier reads "sub" and
// "groups". The subject claim is read exactly, so under WithSubjectClaim a
// token that carries "sub" and not the named claim is rejected. The caller is
// responsible for the §13.12 config.invalid_issuer_scheme (https) and
// config.oidc_jwt_audience_unset startup checks; the verifier itself fails
// closed at request time on a set that resolves to no entry.
func NewOIDCVerifier(issuer string, audiences []string, cacheTTL time.Duration, opts ...OIDCOption) *OIDCVerifier {
	if cacheTTL <= 0 {
		cacheTTL = DefaultJWKSCacheTTL
	}
	v := &OIDCVerifier{
		issuer:     strings.TrimRight(issuer, "/"),
		audiences:  NormalizeAudiences(audiences),
		cacheTTL:   cacheTTL,
		staleGrace: DefaultJWKSStaleGrace,
		backoff:    defaultFetchBackoff,
		httpc:      outbound.Default().Client(cryptoprofile.Identity, outbound.WithTimeout(10*time.Second)),
		clock:      time.Now,
		logf:       log.Printf,
	}
	for _, opt := range opts {
		opt(v)
	}
	return v
}

// Prime fetches the issuer's discovery document and JWKS once, so a boot-time
// failure to reach the IdP is surfaced at startup rather than on the first
// request (§6.3.3: "If the IdP's OIDC discovery document or JWKS ... is
// unreachable at startup, the registry fails to start").
func (v *OIDCVerifier) Prime() error {
	return v.refresh()
}

// Verify checks raw against the issuer's JWKS and returns the attested
// Identity. It returns ErrTokenExpired for an expired token and an
// *UntrustedTokenError for any other verification failure (bad signature, an
// iss outside the accepted issuers, wrong/missing aud, a missing subject
// claim, malformed token).
func (v *OIDCVerifier) Verify(raw string) (Identity, error) {
	if raw == "" {
		return Identity{}, untrustedToken("", "empty token")
	}
	// Parse without verification to read iss and select the issuer before
	// trusting any signature, mirroring the §6.3.2 runtime verifier. The
	// verifying parse below re-decodes and verifies this same payload segment,
	// so once it returns without error this claim map is the signature-verified
	// payload and the identity is derived from it directly.
	parsed, _, err := jwt.NewParser().ParseUnverified(raw, jwt.MapClaims{})
	if err != nil {
		return Identity{}, untrustedToken("", err.Error())
	}
	claims, ok := parsed.Claims.(jwt.MapClaims)
	if !ok {
		return Identity{}, untrustedToken("", "claims missing")
	}
	issuer, _ := claims["iss"].(string)
	if issuer == "" {
		return Identity{}, untrustedToken("", "iss claim missing")
	}
	if !v.issuerAccepted(issuer) {
		return Identity{}, untrustedToken(issuer, fmt.Sprintf("iss %q does not match the accepted issuers %q", issuer, v.AcceptedIssuers()))
	}
	if len(v.audiences) == 0 {
		// Load-bearing rather than defense in depth: jwt.WithAudience over an
		// empty slice leaves the validator's expected set empty, and the
		// validator then skips the aud check entirely, so a verifier with no
		// configured audience would accept a token carrying no aud at all. The
		// §13.12 config.oidc_jwt_audience_unset startup guard should already
		// have refused boot; this rejection is what keeps the claim verified if
		// one ever gets past it.
		return Identity{}, untrustedToken(issuer, "registry audience is not configured; the required aud claim cannot be verified")
	}

	// Resolve the signing key before verifying so a JWKS-fetch failure (a
	// transient IdP outage) is distinguished from a token that fails
	// verification: the former is anonymous, the latter is auth.untrusted_token.
	kid, _ := parsed.Header["kid"].(string)
	key, err := v.keyForKID(kid)
	if err != nil {
		if errors.Is(err, errJWKSFetch) {
			return Identity{}, fmt.Errorf("%w: %v", ErrKeySetUnavailable, err)
		}
		return Identity{}, untrustedToken(issuer, err.Error())
	}

	// The options carry no issuer check. A token's iss is checked above against
	// the configured issuer and the discovery document's access_token_issuer
	// (§6.3.3), and jwt.WithIssuer admits a single expected value, so it cannot
	// carry that rule. jwt.Parser.Parse re-decodes and then verifies the same
	// payload segment ParseUnverified read above, so the claim map the identity
	// is derived from is the signature-verified payload once Parse returns.
	// jwt.WithAudience is the disjunctive option: the token is accepted when
	// its aud claim carries at least one configured audience (§6.3.3). The
	// conjunctive jwt.WithAllAudiences, which requires every configured value,
	// is deliberately not used.
	opts := []jwt.ParserOption{
		jwt.WithAudience(v.audiences...),
		jwt.WithExpirationRequired(),
		jwt.WithValidMethods(oidcAllowedAlgs),
	}
	if v.clock != nil {
		opts = append(opts, jwt.WithTimeFunc(func() (out jwtTime) {
			return jwtTime(v.clock())
		}))
	}
	// Spec: §6.3.3 (Identity key minimum) — an EC key verifies only the
	// algorithm of its curve. The signing methods' own type checks keep RSA,
	// Ed25519, and ML-DSA-87 keys to their algorithms, and an AKP key enters
	// the set only under alg ML-DSA-87.
	keyFunc := func(token *jwt.Token) (any, error) {
		if err := checkTokenKeyBinding(token.Method.Alg(), key); err != nil {
			return nil, err
		}
		// Spec: §6.3.3, §13.12 — under cnsa2 a token whose algorithm the
		// profile refuses fails, though its key is admitted for another.
		if err := tokenProfileRefusal(v.profile, token.Method.Alg(), key); err != nil {
			return nil, err
		}
		return key, nil
	}
	if _, err := jwt.NewParser(opts...).Parse(raw, keyFunc); err != nil {
		if errors.Is(err, jwt.ErrTokenExpired) {
			return Identity{}, fmt.Errorf("%w: %v", ErrTokenExpired, err)
		}
		return Identity{}, untrustedToken(issuer, err.Error())
	}

	names := claimNames{Subject: v.subjectClaim, Groups: v.groupsClaim}
	for _, opt := range v.claimOpts {
		opt(&names)
	}
	id, err := claimIdentity(claims, names)
	if err != nil {
		return Identity{}, untrustedToken(issuer, err.Error())
	}
	return id, nil
}

// issuerAccepted reports whether iss is the configured issuer or the
// access_token_issuer the configured issuer's discovery document published
// (§6.3.3). Both accepted values and iss are trailing-slash-trimmed under the
// same rule, so the two comparisons cannot diverge. The second value is set
// when the discovery document is resolved, which Prime does at boot.
func (v *OIDCVerifier) issuerAccepted(iss string) bool {
	iss = strings.TrimRight(iss, "/")
	if iss == v.issuer {
		return true
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.accessTokenIssuer != "" && iss == v.accessTokenIssuer
}

// AcceptedIssuers returns the issuer values a token's iss claim is accepted
// under (§6.3.3): the configured issuer, followed by the access_token_issuer
// the discovery document published when that value differs from the configured
// issuer. A document that publishes no access_token_issuer, or one that equals
// the configured issuer after the trailing-slash trim, leaves a single accepted
// value. The registry logs these values at startup, and the rejection message
// for an unaccepted iss names them, so reporting one value twice would record a
// widened accepted set that does not exist.
func (v *OIDCVerifier) AcceptedIssuers() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.accessTokenIssuer == "" || v.accessTokenIssuer == v.issuer {
		return []string{v.issuer}
	}
	return []string{v.issuer, v.accessTokenIssuer}
}

// AcceptedAudiences returns a copy of the accepted-audience set (§6.3.3), the
// canonical audience first. A token is accepted when its aud claim carries at
// least one of these values.
func (v *OIDCVerifier) AcceptedAudiences() []string {
	return append([]string(nil), v.audiences...)
}

// CanonicalAudience returns the first configured audience (§6.3.4), the value
// the registry sends when it initiates a flow itself. It is "" when no audience
// is configured, which the startup guard refuses and Verify rejects.
func (v *OIDCVerifier) CanonicalAudience() string {
	if len(v.audiences) == 0 {
		return ""
	}
	return v.audiences[0]
}

// keyForKID returns the verification key for kid (§6.3.3). A cached set past
// the TTL starts a background refresh, and the request does not wait for it:
// inside the stale grace the cached set answers at once, and past the grace
// the request fails closed at once with an error wrapping errJWKSFetch. A
// request waits for a fetch, bounded by the HTTP client timeout, only when no
// key set has ever been fetched, or when the token's kid is absent from a set
// still inside the grace, so a key the issuer has just added verifies on its
// first use. A usable set that does not publish the kid yields a plain "no
// key" error.
func (v *OIDCVerifier) keyForKID(kid string) (any, error) {
	v.mu.Lock()
	everFetched := v.keys != nil
	state := v.stateLocked()
	if everFetched && state != keySetFresh {
		// Spec: §6.3.3 — refresh in the background and answer from the
		// cached set; the started fetch, if any, is joined below only on a
		// kid miss. The error reports the backoff, which this request
		// ignores because it does not wait for a fetch.
		_, _ = v.startRefreshLocked()
	}
	var key any
	if state != keySetExpired {
		key = v.selectKey(kid)
	}
	lastErr := v.lastFetchErr
	v.mu.Unlock()

	switch {
	case everFetched && state == keySetExpired:
		// Spec: §6.3.3 — past TTL+grace the cached set verifies nothing, so
		// the request fails closed as anonymous whatever kid it presents.
		if lastErr == nil {
			lastErr = errors.New("cached key set is past the stale grace")
		}
		return nil, fmt.Errorf("%w: %v", errJWKSFetch, lastErr)
	case key != nil:
		return key, nil
	}

	// No set was ever fetched, or the kid is absent from a usable set (§13.12
	// PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS: a kid miss forces a refresh before
	// rejection). Wait for one fetch.
	refreshErr := v.refresh()
	key, state = v.lookup(kid)
	if state == keySetExpired {
		if refreshErr == nil {
			refreshErr = errors.New("cached key set is past the stale grace")
		}
		return nil, fmt.Errorf("%w: %v", errJWKSFetch, refreshErr)
	}
	if key != nil {
		return key, nil
	}
	if refreshErr != nil {
		return nil, fmt.Errorf("no JWKS key for kid %q (refresh failed: %v)", kid, refreshErr)
	}
	return nil, fmt.Errorf("no JWKS key for kid %q", kid)
}

// lookup returns the key for kid from the cached set, and the set's state. The
// key is nil when the set is expired, so an expired set never yields a key.
func (v *OIDCVerifier) lookup(kid string) (any, keySetState) {
	v.mu.Lock()
	defer v.mu.Unlock()
	state := v.stateLocked()
	if state == keySetExpired {
		return nil, state
	}
	return v.selectKey(kid), state
}

// stateLocked classifies the cached set by its age (§6.3.3). Caller holds v.mu.
func (v *OIDCVerifier) stateLocked() keySetState {
	if v.keys == nil {
		return keySetExpired
	}
	age := v.clock().Sub(v.fetchedAt)
	switch {
	case age < v.cacheTTL:
		return keySetFresh
	case age < v.cacheTTL+v.staleGrace:
		return keySetStale
	default:
		return keySetExpired
	}
}

// selectKey returns the key for kid, or the sole key when the token carries no
// kid and the JWKS publishes exactly one key. Caller holds v.mu.
func (v *OIDCVerifier) selectKey(kid string) any {
	if key, ok := v.keys[kid]; ok {
		return key
	}
	if kid == "" && len(v.keys) == 1 {
		for _, key := range v.keys {
			return key
		}
	}
	return nil
}

// refresh waits for one key-set fetch (§6.3.3): the fetch in progress, or one
// it starts. It returns that fetch's error, or an error wrapping
// errFetchBackoff without waiting when the backoff after a failed fetch holds.
// The wait is bounded by the HTTP client timeout of the fetch.
func (v *OIDCVerifier) refresh() error {
	v.mu.Lock()
	f, err := v.startRefreshLocked()
	if f == nil {
		v.mu.Unlock()
		return err
	}
	f.waiters++
	v.mu.Unlock()
	<-f.done
	return f.err
}

// startRefreshLocked returns the key-set fetch in progress, or starts one in a
// new goroutine and returns it. It starts none, and returns a nil fetch and an
// error wrapping errFetchBackoff, while the backoff after a failed fetch holds.
// At most one fetch runs at a time. The goroutine ends when the fetch returns,
// which the HTTP client timeout bounds, so it outlives no request by more than
// that timeout. Caller holds v.mu.
func (v *OIDCVerifier) startRefreshLocked() (*jwksRefresh, error) {
	if f := v.refreshing; f != nil {
		return f, nil
	}
	if v.clock().Before(v.retryAt) {
		// Spec: §6.3.3 — no fetch during the backoff, so the caller decides
		// from the cached set at once rather than waiting on the IdP.
		return nil, fmt.Errorf("%w: %v", errFetchBackoff, v.lastFetchErr)
	}
	f := &jwksRefresh{done: make(chan struct{})}
	v.refreshing = f
	go v.runRefresh(f, v.jwksURI, v.accessTokenIssuer)
	return f, nil
}

// runRefresh performs one fetch without holding v.mu, records its outcome, and
// releases the requests waiting on it. A failed fetch leaves the cached set and
// its fetch time unchanged, so the stale grace counts from the last successful
// fetch.
func (v *OIDCVerifier) runRefresh(f *jwksRefresh, jwksURI, accessTokenIssuer string) {
	err := v.fetchKeySet(jwksURI, accessTokenIssuer)
	v.mu.Lock()
	f.err = err
	v.refreshing = nil
	v.endRefreshLocked(err)
	v.mu.Unlock()
	close(f.done)
}

// errFetchBackoff reports that refresh issued no fetch because the backoff
// after a failed fetch has not passed (§6.3.3).
var errFetchBackoff = errors.New("backing off after a failed key-set fetch")

// fetchBackoffMin and fetchBackoffSpread bound the §6.3.3 backoff after a
// failed fetch: a delay drawn uniformly from [2s, 4s) for each failure. The
// jitter keeps the replicas of a deployment from retrying an IdP in step.
const (
	fetchBackoffMin    = 2 * time.Second
	fetchBackoffSpread = 2 * time.Second
)

// defaultFetchBackoff draws one §6.3.3 backoff delay.
func defaultFetchBackoff() time.Duration {
	return fetchBackoffMin + rand.N(fetchBackoffSpread)
}

// endRefreshLocked records a fetch's outcome under v.mu: a failure starts the §6.3.3
// backoff, during which refresh issues no fetch, and a success ends it.
// Caller holds v.mu.
func (v *OIDCVerifier) endRefreshLocked(err error) {
	if err == nil {
		v.retryAt = time.Time{}
		v.lastFetchErr = nil
		return
	}
	v.retryAt = v.clock().Add(v.backoff())
	v.lastFetchErr = err
}

// fetchKeySet is the network half of refresh, and it installs the result under
// v.mu. jwksURI and accessTokenIssuer are the discovery values resolved so far;
// jwksURI is empty before the first successful discovery. Both discovery
// values are resolved on one call, so a later JWKS refresh on TTL expiry or on
// a kid miss leaves the second accepted issuer in place, and they are kept when
// the JWKS fetch itself fails so the next refresh skips discovery.
func (v *OIDCVerifier) fetchKeySet(jwksURI, accessTokenIssuer string) error {
	if jwksURI == "" {
		uri, ati, err := v.discoverJWKSURI()
		if err != nil {
			return err
		}
		jwksURI, accessTokenIssuer = uri, strings.TrimRight(ati, "/")
	}
	keys, belowMinimum, err := v.fetchJWKS(jwksURI)
	v.mu.Lock()
	defer v.mu.Unlock()
	v.jwksURI = jwksURI
	v.accessTokenIssuer = accessTokenIssuer
	v.logBelowMinimumLocked(belowMinimum)
	if err != nil {
		return err
	}
	v.keys = keys
	v.fetchedAt = v.clock()
	return nil
}

// discoverJWKSURI reads jwks_uri and access_token_issuer from the issuer's OIDC
// discovery document. A document that names no access_token_issuer yields an
// empty second value, which leaves the configured issuer as the sole accepted
// issuer (§6.3.3). A missing jwks_uri is an error, because the key set cannot
// be resolved without it.
func (v *OIDCVerifier) discoverJWKSURI() (jwksURI, accessTokenIssuer string, err error) {
	url := v.issuer + "/.well-known/openid-configuration"
	body, err := v.getJSON(url)
	if err != nil {
		return "", "", fmt.Errorf("fetch discovery document %s: %w", url, err)
	}
	var doc struct {
		JWKSURI           string `json:"jwks_uri"`
		AccessTokenIssuer string `json:"access_token_issuer"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", "", fmt.Errorf("parse discovery document %s: %w", url, err)
	}
	if doc.JWKSURI == "" {
		return "", "", fmt.Errorf("discovery document %s has no jwks_uri", url)
	}
	return doc.JWKSURI, doc.AccessTokenIssuer, nil
}

// jwk is one JSON Web Key from a JWKS (RFC 7517). Only the fields needed to
// reconstruct an asymmetric public key are decoded. Alg and Pub carry an AKP
// key (RFC 9964), whose alg member is required.
type jwk struct {
	Kid string `json:"kid"`
	Kty string `json:"kty"`
	Alg string `json:"alg"`
	Crv string `json:"crv"`
	N   string `json:"n"`
	E   string `json:"e"`
	X   string `json:"x"`
	Y   string `json:"y"`
	Pub string `json:"pub"`
}

// belowMinimumKey names a JWKS key skipped for breaking the identity key
// minimum or refused by the cnsa2 profile, and the reason, for the §6.3.3
// log line. warning marks a key fetched and kept whose algorithm the
// verifier warns about on its first fetch.
type belowMinimumKey struct {
	kid     string
	reason  string
	warning bool
}

// fetchJWKS fetches and parses the JWKS at uri into a kid->public-key map. It
// also returns the keys it skipped for breaking the identity key minimum,
// even when the set holds no usable key, so the caller can log them.
func (v *OIDCVerifier) fetchJWKS(uri string) (map[string]any, []belowMinimumKey, error) {
	body, err := v.getJSON(uri)
	if err != nil {
		return nil, nil, fmt.Errorf("fetch JWKS %s: %w", uri, err)
	}
	var set struct {
		Keys []jwk `json:"keys"`
	}
	if err := json.Unmarshal(body, &set); err != nil {
		return nil, nil, fmt.Errorf("parse JWKS %s: %w", uri, err)
	}
	out := make(map[string]any, len(set.Keys))
	var belowMinimum []belowMinimumKey
	profileSkipped := 0
	for _, k := range set.Keys {
		key, err := k.publicKey()
		if err != nil {
			// Skip keys this verifier cannot use rather than failing the whole
			// set; an IdP may publish key types beyond the accepted algorithms.
			// Spec: §6.3.3 (Identity key minimum) — an RSA key below the
			// minimum is skipped as well, and logged.
			if errors.Is(err, ErrKeyBelowMinimum) {
				belowMinimum = append(belowMinimum, belowMinimumKey{kid: k.Kid, reason: err.Error()})
			}
			continue
		}
		// Spec: §6.3.3 — a P-256 or Ed25519 key is warned about on its
		// first fetch under every profile, and under cnsa2 a key the profile
		// refuses on the identity surface is skipped.
		if w := weakKeyWarning(key); w != "" {
			belowMinimum = append(belowMinimum, belowMinimumKey{kid: k.Kid, reason: w, warning: true})
		}
		if why := profileSkipReason(v.profile, key); why != "" {
			belowMinimum = append(belowMinimum, belowMinimumKey{kid: k.Kid, reason: why})
			profileSkipped++
			continue
		}
		out[k.Kid] = key
	}
	if len(out) == 0 {
		// Spec: §6.3.3 — a key set with no usable key is a failed fetch,
		// and one the profile emptied names the profile.
		if profileSkipped > 0 {
			return nil, belowMinimum, fmt.Errorf("JWKS %s has no usable asymmetric keys: the cnsa2 profile refuses %d of its keys on the identity surface; publish an ML-DSA-87 key, or add identity to PODIUM_CRYPTO_EXCEPTIONS", uri, profileSkipped)
		}
		return nil, belowMinimum, fmt.Errorf("JWKS %s has no usable asymmetric keys", uri)
	}
	return out, belowMinimum, nil
}

// logBelowMinimumLocked logs each skipped below-minimum key whose key ID it
// has not logged before, so a key the issuer keeps publishing is logged once
// for the life of the process rather than on every refresh. The line names
// the key ID and the reason, which carries the key size. Caller holds v.mu.
//
// Spec: §6.3.3 (Identity key minimum)
func (v *OIDCVerifier) logBelowMinimumLocked(keys []belowMinimumKey) {
	for _, k := range keys {
		logged := &v.loggedBelowMinimum
		if k.warning {
			logged = &v.loggedWeak
		}
		if (*logged)[k.kid] {
			continue
		}
		if *logged == nil {
			*logged = map[string]bool{}
		}
		(*logged)[k.kid] = true
		if k.warning {
			v.logf("warning: oidc-jwt: JWKS key kid=%q of issuer %s %s", k.kid, v.issuer, k.reason)
			continue
		}
		v.logf("oidc-jwt: skipping JWKS key kid=%q of issuer %s: %s", k.kid, v.issuer, k.reason)
	}
}

// publicKey reconstructs the asymmetric public key from a JWK.
func (k jwk) publicKey() (any, error) {
	switch k.Kty {
	case "RSA":
		n, err := b64uBigInt(k.N)
		if err != nil {
			return nil, fmt.Errorf("rsa n: %w", err)
		}
		eBytes, err := base64.RawURLEncoding.DecodeString(k.E)
		if err != nil {
			return nil, fmt.Errorf("rsa e: %w", err)
		}
		e := new(big.Int).SetBytes(eBytes)
		if !e.IsInt64() || e.Int64() < 2 {
			return nil, errors.New("rsa e out of range")
		}
		// Spec: §6.3.3 (Identity key minimum) — RSA of at least 2048 bits.
		if bits := n.BitLen(); bits < MinRSAKeyBits {
			return nil, fmt.Errorf("%w: RSA key is %d bits, want at least %d", ErrKeyBelowMinimum, bits, MinRSAKeyBits)
		}
		return &rsa.PublicKey{N: n, E: int(e.Int64())}, nil
	case "EC":
		curve, byteLen, err := ecCurve(k.Crv)
		if err != nil {
			return nil, err
		}
		x, err := b64uBigInt(k.X)
		if err != nil {
			return nil, fmt.Errorf("ec x: %w", err)
		}
		y, err := b64uBigInt(k.Y)
		if err != nil {
			return nil, fmt.Errorf("ec y: %w", err)
		}
		if len(x.Bytes()) > byteLen || len(y.Bytes()) > byteLen {
			return nil, errors.New("ec coordinate out of range")
		}
		// ParseUncompressedPublicKey rejects a point that is off the curve or
		// at infinity. It replaces the deprecated elliptic.Curve.IsOnCurve
		// check and the raw-coordinate PublicKey literal.
		point := make([]byte, 1+2*byteLen)
		point[0] = 4 // SEC 1 uncompressed-point prefix
		x.FillBytes(point[1 : 1+byteLen])
		y.FillBytes(point[1+byteLen:])
		pub, err := ecdsa.ParseUncompressedPublicKey(curve, point)
		if err != nil {
			return nil, fmt.Errorf("ec point not on curve: %w", err)
		}
		return pub, nil
	case "OKP":
		if k.Crv != "Ed25519" {
			return nil, fmt.Errorf("unsupported OKP curve %q", k.Crv)
		}
		x, err := base64.RawURLEncoding.DecodeString(k.X)
		if err != nil {
			return nil, fmt.Errorf("okp x: %w", err)
		}
		if len(x) != ed25519.PublicKeySize {
			return nil, errors.New("okp x wrong length")
		}
		return ed25519.PublicKey(x), nil
	case "AKP":
		return k.akpPublicKey()
	default:
		return nil, fmt.Errorf("unsupported kty %q", k.Kty)
	}
}

// akpPublicKey reconstructs an ML-DSA-87 key from an AKP JWK (RFC 9964). The
// alg member is required for an AKP key and names its parameter set, so the
// key is used only when alg is ML-DSA-87 and pub decodes to an ML-DSA-87
// public key.
//
// Spec: §6.3.3 (Identity key minimum)
func (k jwk) akpPublicKey() (any, error) {
	if k.Alg != AlgMLDSA87 {
		return nil, fmt.Errorf("unsupported AKP alg %q", k.Alg)
	}
	pub, err := base64.RawURLEncoding.DecodeString(k.Pub)
	if err != nil {
		return nil, fmt.Errorf("akp pub: %w", err)
	}
	if len(pub) != mldsa.MLDSA87PublicKeySize {
		return nil, fmt.Errorf("akp pub is %d bytes, want %d", len(pub), mldsa.MLDSA87PublicKeySize)
	}
	// NewPublicKey accepts every encoding of the right length, because each
	// packed coefficient of an ML-DSA public key is in range; the error is
	// kept for a future library that checks more, and no test can reach it.
	key, err := mldsa.NewPublicKey(mldsa.MLDSA87(), pub)
	if err != nil {
		return nil, fmt.Errorf("akp pub: %w", err)
	}
	return key, nil
}

func ecCurve(crv string) (elliptic.Curve, int, error) {
	switch crv {
	case "P-256":
		return elliptic.P256(), 32, nil
	case "P-384":
		return elliptic.P384(), 48, nil
	case "P-521":
		return elliptic.P521(), 66, nil
	default:
		return nil, 0, fmt.Errorf("unsupported EC curve %q", crv)
	}
}

func b64uBigInt(s string) (*big.Int, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, err
	}
	return new(big.Int).SetBytes(b), nil
}

// getJSON fetches uri and returns the body, bounding the response size so a
// hostile or misbehaving endpoint cannot exhaust memory.
func (v *OIDCVerifier) getJSON(uri string) ([]byte, error) {
	resp, err := v.httpc.Get(uri)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}
