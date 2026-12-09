// Package webhook implements §7.3.2 outbound webhook delivery.
//
// The registry records each event that belongs to a tenant as an event
// record in its metadata store: the ingest events in the transaction of the
// change they report, and the others right after their change commits
// (NewEvent, Worker.Record). Every replica runs a Worker dispatcher
// (Worker.Run) that expands event records into per-receiver delivery
// records, forms the batches of closed debounce windows, and claims and
// attempts due deliveries. The store holds every step, so a crash delays a
// delivery and does not lose it, and any replica finishes what another
// started.
//
// Delivery semantics:
//   - One delivery record per (event, receiver) pair, with a random delivery
//     ID that every attempt sends in X-Podium-Delivery-Id.
//   - X-Podium-Signature: sha256=<hex> and X-Podium-Signature-384:
//     sha384=<hex> over the request body using the receiver's secret at the
//     time of the attempt.
//   - A transient failure makes the record due again after the next entry of
//     the backoff schedule (1s, 2s, 4s, 8s, 16s, 30s, 60s by default), on any
//     replica.
//   - A receiver auto-disables after 32 consecutive failed deliveries.
package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/outbound"
	"github.com/lennylabs/podium/pkg/store"
)

// Errors returned by delivery attempts.
var (
	// ErrUnreachable wraps a transient delivery failure (5xx, network
	// error, timeout).
	ErrUnreachable = errors.New("webhook: receiver unreachable")
)

// Defaults of the operator-tunable worker settings (§13.12 Webhooks).
const (
	DefaultMaxFailures    = 32
	DefaultAttemptTimeout = 30 * time.Second
	DefaultPollInterval   = time.Second
	defaultMaxConcurrent  = 8
	// eventPage is the number of event records one pass expands.
	eventPage = 256
)

// DefaultBackoff is the default retry schedule of a delivery.
var DefaultBackoff = []time.Duration{
	time.Second, 2 * time.Second, 4 * time.Second,
	8 * time.Second, 16 * time.Second, 30 * time.Second,
	60 * time.Second,
}

// Worker records events and delivers the stored delivery records of every
// tenant. Construct one per registry process, by pointer; the zero value of
// each tunable selects its default.
type Worker struct {
	// Store keeps the receivers, event records, and delivery records.
	Store store.WebhookStore
	// HTTPClient sends the deliveries. Nil builds a client that follows a
	// redirect only to a target the URL policy allows.
	HTTPClient *http.Client
	// MaxFailures is the failure count at which a receiver is disabled.
	MaxFailures int
	// Backoff is the wait after each transient failure of a delivery. Nil
	// selects DefaultBackoff; an empty schedule retries nothing.
	Backoff []time.Duration
	// AttemptTimeout bounds one attempt; a claim lasts twice it.
	AttemptTimeout time.Duration
	// PollInterval is how often Run checks the store for due work.
	PollInterval time.Duration
	// MaxConcurrent bounds the attempts the worker runs at once.
	MaxConcurrent int
	// URLPolicy is the SSRF policy applied at registration and before each
	// attempt (§7.3.2). Nil skips the delivery-time check.
	URLPolicy *URLPolicy
	// Now overrides the clock for tests.
	Now func() time.Time
	// Ctx bounds the delivery attempts. The registry passes a context that
	// ends at its shutdown deadline, so an attempt in flight when the
	// shutdown begins runs until then (§13.12). Nil is
	// context.Background().
	Ctx context.Context
	// Go starts each attempt under a name and reports whether it started
	// it. The registry passes the start function of its background writers,
	// so its shutdown waits for an attempt in flight. Nil starts a plain
	// goroutine.
	Go func(name string, fn func()) bool

	initOnce sync.Once
	wake     chan struct{}
	sem      chan struct{}
}

// init builds the wake signal and the concurrency limiter.
func (w *Worker) init() {
	w.initOnce.Do(func() {
		n := w.MaxConcurrent
		if n <= 0 {
			n = defaultMaxConcurrent
		}
		w.sem = make(chan struct{}, n)
		w.wake = make(chan struct{}, 1)
	})
}

func (w *Worker) now() time.Time {
	if w.Now != nil {
		return w.Now().UTC()
	}
	return time.Now().UTC()
}

// Time returns the worker's clock: Now when it is set, the wall clock
// otherwise. Callers that build event records for the worker's store stamp
// them with it, so a test that injects Now controls their recorded times.
func (w *Worker) Time() time.Time { return w.now() }

func (w *Worker) lifecycle() context.Context {
	if w.Ctx == nil {
		return context.Background()
	}
	return w.Ctx
}

func (w *Worker) maxFailures() int {
	if w.MaxFailures > 0 {
		return w.MaxFailures
	}
	return DefaultMaxFailures
}

// backoff returns the retry schedule: Backoff when it is set, an empty
// schedule included, which retries nothing, and DefaultBackoff when it is
// nil.
func (w *Worker) backoff() []time.Duration {
	if w.Backoff != nil {
		return w.Backoff
	}
	return DefaultBackoff
}

func (w *Worker) attemptTimeout() time.Duration {
	if w.AttemptTimeout > 0 {
		return w.AttemptTimeout
	}
	return DefaultAttemptTimeout
}

func (w *Worker) pollInterval() time.Duration {
	if w.PollInterval > 0 {
		return w.PollInterval
	}
	return DefaultPollInterval
}

// Policy returns the worker's SSRF policy so the registration handler
// validates a receiver URL with the policy the worker enforces (§7.3.2).
func (w *Worker) Policy() *URLPolicy { return w.URLPolicy }

// checkRedirect returns the CheckRedirect hook of the default client: with a
// policy it follows a redirect only to an allowed target, and without one it
// follows none (§7.3.2).
func (w *Worker) checkRedirect() func(*http.Request, []*http.Request) error {
	if w.URLPolicy != nil {
		return w.URLPolicy.CheckRedirect
	}
	return NoRedirect
}

// postOnce sends one attempt of d to r. A 2xx is nil, a 5xx, a network
// error, or a timeout is ErrUnreachable, and any other status or a target the
// policy rejects is a non-retryable error.
//
// Spec: §7.3.2 (Delivery, Delivery guarantee)
func (w *Worker) postOnce(ctx context.Context, r store.WebhookReceiver, d store.WebhookDelivery) error {
	if w.URLPolicy != nil {
		if err := w.URLPolicy.Validate(ctx, r.URL); err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("%w: %v", ErrUnreachable, err)
			}
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.URL, bytes.NewReader(d.Body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "podium/webhook")
	req.Header.Set("X-Podium-Delivery-Id", d.ID)
	SetSignatureHeaders(req.Header, d.Body, r.Secret)
	client := w.HTTPClient
	if client == nil {
		client = outbound.Default().Client(cryptoprofile.Webhooks, outbound.WithCheckRedirect(w.checkRedirect()))
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	case resp.StatusCode >= 500:
		return fmt.Errorf("%w: HTTP %d", ErrUnreachable, resp.StatusCode)
	default:
		buf, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("webhook: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(buf)))
	}
}

// The §7.3.2 signature headers. Each holds its algorithm prefix followed by
// the lowercase hex HMAC of the request body under the receiver's secret.
const (
	SignatureHeader    = "X-Podium-Signature"
	Signature384Header = "X-Podium-Signature-384"
)

// ErrSignatureMismatch is returned by VerifyBody and VerifyBody384 when the
// signature does not match the body under the secret.
var ErrSignatureMismatch = errors.New("webhook: signature mismatch")

// SetSignatureHeaders sets the §7.3.2 signature headers on h for body under
// secret. It is the one place that signs a request: the outbound webhook
// worker and the §9.1 notification webhook both call it, so the profile rule
// on which headers a request carries reaches both. Under the process's cnsa2
// profile the request carries X-Podium-Signature-384 alone unless webhooks
// has a bare entry; a webhooks:cnsa1 entry keeps it alone.
//
// Spec: §7.3.2 (Delivery guarantee), §13.12 (Notifications)
func SetSignatureHeaders(h http.Header, body []byte, secret string) {
	setSignatureHeaders(h, body, secret, !outbound.Default().Settings().Strict(cryptoprofile.Webhooks))
}

// setSignatureHeaders sets X-Podium-Signature-384, and X-Podium-Signature
// when with256 holds.
func setSignatureHeaders(h http.Header, body []byte, secret string, with256 bool) {
	if with256 {
		h.Set(SignatureHeader, "sha256="+SignBody(body, secret))
	}
	h.Set(Signature384Header, "sha384="+SignBody384(body, secret))
}

// SignBody computes the §7.3.2 HMAC-SHA256 of body under secret as
// lowercase hex.
func SignBody(body []byte, secret string) string {
	return hmacHex(sha256.New, body, secret)
}

// SignBody384 computes the §7.3.2 HMAC-SHA-384 of body under secret as
// lowercase hex, the value of X-Podium-Signature-384 after its sha384=
// prefix.
//
// Spec: §7.3.2 (Delivery guarantee)
func SignBody384(body []byte, secret string) string {
	return hmacHex(sha512.New384, body, secret)
}

// VerifyBody is the receiver-side counterpart of SignBody. It returns nil
// when signature, with or without the sha256= prefix, matches body under
// secret.
func VerifyBody(body []byte, signature, secret string) error {
	return verifyHex(SignBody(body, secret), strings.TrimPrefix(signature, "sha256="))
}

// VerifyBody384 is the receiver-side counterpart of SignBody384. It returns
// nil when signature, with or without the sha384= prefix, matches body under
// secret.
func VerifyBody384(body []byte, signature, secret string) error {
	return verifyHex(SignBody384(body, secret), strings.TrimPrefix(signature, "sha384="))
}

func hmacHex(h func() hash.Hash, body []byte, secret string) string {
	mac := hmac.New(h, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// verifyHex compares in constant time, so a receiver built on it does not
// leak how many leading digits of a forged signature were right.
func verifyHex(want, got string) error {
	if !hmac.Equal([]byte(want), []byte(got)) {
		return ErrSignatureMismatch
	}
	return nil
}

// newID returns a random 128-bit identifier in hex, for delivery IDs and
// event records.
func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
