package e2e

// Notification delivery sink and override seam.
//
// The standalone harness boots an outbound webhook worker (§7.3.2) and a
// §7.6 /v1/events change stream, but three capabilities were missing from the
// e2e layer, so delivery, filtering, auto-disable, and subscription journeys
// skipped:
//
//   - An in-test recorder reachable from the standalone subprocess that
//     captures every delivered body and verifies the HMAC signature.
//   - Harness control over the §7.3.2 auto-disable threshold (MaxFailures), so
//     the auto-disable path can be driven with a small number of induced
//     failures instead of the production default of 32.
//   - A bounded streaming client for the NDJSON /v1/events change stream, so a
//     subscription can be asserted without an unbounded read.
//
// This file packages all three. notificationSink is an httptest receiver that
// records deliveries, optionally verifies X-Podium-Signature against a
// configured secret, and can be told to fail every delivery (for the
// auto-disable path) or to fail a fixed number of times then recover (for the
// retry path). A §7.3.2 sink serves over https (withSinkTLS) because the SSRF
// policy requires the https scheme on a receiver URL; a §9.1 notification sink
// stays on plain http because the §9.1 provider applies no SSRF policy.
// registerWebhook / getWebhook drive the §7.3.2 receiver CRUD over the
// standalone HTTP surface; the CRUD is admin-gated, so they carry the minted
// admin Bearer token the boot helper sets on the serverProc.
// startWebhookAdminServer boots the standalone server with the
// injected-session-token identity provider, a bootstrap admin grant, an optional
// PODIUM_WEBHOOK_MAX_FAILURES override so a low threshold makes auto-disable
// reachable, the PODIUM_WEBHOOK_ALLOWED_TARGETS allowlist so the loopback
// httptest sink passes the SSRF address rejection, and SSL_CERT_FILE pointing at
// the TLS sink certificate so the worker's delivery verifies. eventStreamClient opens a
// bounded read of /v1/events, filters heartbeats, and yields decoded events.
//
// This lifts the receiverServer recorder from pkg/webhook/webhook_test.go and
// the extWebhookHarness capture channel from plugin_spi_test.go into one
// reusable primitive that works against the shipped binary over HTTP, plus the
// bounded event-stream read pattern from http_api_test.go. Driving the real binary
// (rather than an in-process server) keeps the primitive reusable for the
// CLI-driven outbound-delivery journeys and the SDK subscribe journeys, which
// both run against a standalone subprocess.
//
// Spec: §7.3.2 (outbound webhooks: one POST per (event, receiver) signed with
// X-Podium-Signature: sha256=<hex> over the body; receivers carry an event
// filter; a receiver auto-disables after MaxFailures consecutive failures),
// §7.6 (the registry streams change events as NDJSON over /v1/events?type=...,
// with a periodic {"event":"_heartbeat"} keepalive), §9.1 (the
// NotificationProvider delivers operational notifications; the webhook provider
// posts a signed JSON body).

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/webhook"
)

// recordedDelivery is one captured POST to a notificationSink: the parsed JSON
// body, the raw bytes (for signature re-verification), and whether the HMAC
// signature header verified against the sink's secret.
type recordedDelivery struct {
	Body     map[string]any
	Raw      []byte
	SigValid bool
	// Sig384Valid reports whether X-Podium-Signature-384 verifies against
	// the sink's secret.
	Sig384Valid bool
}

// notificationSink is an in-test receiver that records every delivery. It backs
// both the §7.3.2 outbound webhook receiver and the §9.1 webhook
// NotificationProvider: both POST a JSON body, optionally with the
// X-Podium-Signature and X-Podium-Signature-384 HMAC headers, so one recorder
// captures either.
//
// FailEvery, when true, makes the sink reject every delivery with HTTP 503 so
// the worker records a delivery failure (the auto-disable path). FailFirst, when
// positive, rejects the first N deliveries with 503 then accepts (the retry
// path). The two are independent; with both unset the sink accepts every
// delivery with 200.
type notificationSink struct {
	srv    *httptest.Server
	secret string
	tls    bool

	mu         sync.Mutex
	deliveries []recordedDelivery

	failEvery atomic.Bool
	failFirst atomic.Int64
}

// sinkOption configures a notificationSink at construction.
type sinkOption func(*notificationSink)

// withSinkSecret sets the HMAC secret the sink verifies X-Podium-Signature
// against. A delivery whose signature does not verify is still recorded (with
// SigValid=false) so a test can assert verification rather than silently drop.
func withSinkSecret(secret string) sinkOption {
	return func(s *notificationSink) { s.secret = secret }
}

// withSinkFailEvery makes the sink reject every delivery with HTTP 503,
// inducing a §7.3.2 delivery failure on each fired event. Used to drive
// auto-disable.
func withSinkFailEvery() sinkOption {
	return func(s *notificationSink) { s.failEvery.Store(true) }
}

// withSinkTLS serves the sink over https with the httptest self-signed cert.
// The §7.3.2 SSRF policy requires the https scheme on a receiver URL, so a sink
// that backs a §7.3.2 webhook receiver must be a TLS server; the boot helpers
// add the sink's cert to the subprocess trust through SSL_CERT_FILE so delivery
// verifies. The §9.1 notification provider applies no SSRF policy, so a §9.1
// sink stays on plain http (the default).
func withSinkTLS() sinkOption {
	return func(s *notificationSink) { s.tls = true }
}

// newNotificationSink starts a recording receiver and registers teardown. The
// returned sink is reachable from a standalone subprocess at sink.URL(). It
// serves plain http by default and https under withSinkTLS.
func newNotificationSink(t testing.TB, opts ...sinkOption) *notificationSink {
	t.Helper()
	s := &notificationSink{}
	for _, opt := range opts {
		opt(s)
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := make([]byte, 0, 1024)
		buf := make([]byte, 4096)
		for {
			n, err := r.Body.Read(buf)
			raw = append(raw, buf[:n]...)
			if err != nil {
				break
			}
		}
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		sigValid, sig384Valid := false, false
		if s.secret != "" {
			sigValid = webhook.VerifyBody(raw, r.Header.Get("X-Podium-Signature"), s.secret) == nil
			sig384Valid = webhook.VerifyBody384(raw, r.Header.Get("X-Podium-Signature-384"), s.secret) == nil
		}
		s.mu.Lock()
		s.deliveries = append(s.deliveries, recordedDelivery{Body: body, Raw: raw, SigValid: sigValid, Sig384Valid: sig384Valid})
		s.mu.Unlock()

		if s.failEvery.Load() {
			http.Error(w, "induced failure", http.StatusServiceUnavailable)
			return
		}
		if s.failFirst.Load() > 0 {
			s.failFirst.Add(-1)
			http.Error(w, "transient", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	if s.tls {
		s.srv = httptest.NewTLSServer(handler)
	} else {
		s.srv = httptest.NewServer(handler)
	}
	t.Cleanup(s.srv.Close)
	return s
}

// URL is the receiver endpoint the registry POSTs to. It is reachable from a
// standalone subprocess because httptest binds a loopback port.
func (s *notificationSink) URL() string { return s.srv.URL }

// caPEM returns the PEM-encoded certificate a subprocess must trust to deliver
// to a TLS sink. The httptest TLS server is self-signed, so the certificate is
// its own trust anchor. It is empty for a plain-http sink.
func (s *notificationSink) caPEM() []byte {
	if s.srv == nil || s.srv.Certificate() == nil {
		return nil
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.srv.Certificate().Raw})
}

// count returns how many deliveries the sink has recorded so far.
func (s *notificationSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.deliveries)
}

// all returns a copy of every recorded delivery in arrival order.
func (s *notificationSink) all() []recordedDelivery {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]recordedDelivery, len(s.deliveries))
	copy(out, s.deliveries)
	return out
}

// waitForDelivery polls until at least want deliveries have been recorded or
// the deadline elapses, returning whether the count was reached. Outbound
// delivery is fired from a background goroutine in PublishEvent, so a test that
// triggers an event must wait for the asynchronous POST rather than read
// immediately.
func (s *notificationSink) waitForDelivery(want int, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if s.count() >= want {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return s.count() >= want
}

// waitForEventType polls until a delivery whose body event field equals
// eventType has been recorded, or the window closes. It is what an unfiltered
// receiver needs: waitForDelivery(1) returns on whichever event the registry
// fired first, which for a probe that registers a layer is the §7.6
// layer.config_changed rather than the artifact.published the caller is
// asserting. A receiver registered with a type filter can use the count, since
// the filter admits only the type under test.
func (s *notificationSink) waitForEventType(eventType string, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if _, ok := s.firstMatching(eventType); ok {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	_, ok := s.firstMatching(eventType)
	return ok
}

// firstMatching returns the first recorded delivery whose body event field
// equals eventType, plus whether one was found.
func (s *notificationSink) firstMatching(eventType string) (recordedDelivery, bool) {
	for _, d := range s.all() {
		if d.Body["event"] == eventType {
			return d, true
		}
	}
	return recordedDelivery{}, false
}

// ---- admin-gated standalone server for the §7.3.2 receiver CRUD ------------

// sinkHost returns the bare host of a notificationSink URL, which is the value
// PODIUM_WEBHOOK_ALLOWED_TARGETS needs to permit the loopback receiver. httptest
// binds 127.0.0.1, whose address the default SSRF policy rejects, so the boot
// helpers pass the sink host as an allowlist override; the allowlist overrides
// the address rejection, not the https requirement, so the sink also serves over
// TLS.
func sinkHost(t testing.TB, rawURL string) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse sink URL %q: %v", rawURL, err)
	}
	return u.Hostname()
}

// webhookBoot collects the per-test webhook boot inputs the helpers thread into
// the subprocess: the §7.3.2 SSRF allowlist hosts and the TLS sink certificates
// the worker must trust to deliver.
type webhookBoot struct {
	maxFailures int
	allowHosts  []string
	caPEMs      [][]byte
	// home, when set, is the HOME of the server, so a restart reopens the
	// same standalone store; extraEnv is appended to the environment.
	home     string
	extraEnv []string
}

// withHome boots the server with HOME set to home, so a second boot with
// the same home reopens the first boot's standalone store.
func withHome(home string) bootOption {
	return func(b *webhookBoot) { b.home = home }
}

// withEnv appends KEY=VALUE entries to the server's environment.
func withEnv(kv ...string) bootOption {
	return func(b *webhookBoot) { b.extraEnv = append(b.extraEnv, kv...) }
}

// bootOption configures a webhookBoot.
type bootOption func(*webhookBoot)

// withMaxFailures sets PODIUM_WEBHOOK_MAX_FAILURES so a low cap makes the
// auto-disable path reachable in a bounded test.
func withMaxFailures(n int) bootOption {
	return func(b *webhookBoot) { b.maxFailures = n }
}

// withAllowedHost adds a bare host or CIDR to PODIUM_WEBHOOK_ALLOWED_TARGETS,
// for a test that allowlists a host name directly rather than a sink.
func withAllowedHost(host string) bootOption {
	return func(b *webhookBoot) { b.allowHosts = append(b.allowHosts, host) }
}

// withSink allowlists a TLS sink's loopback host and adds its certificate to the
// subprocess trust, so a §7.3.2 receiver pointed at the sink passes the SSRF
// policy (allowlist over the address rejection, https satisfied by the TLS sink)
// and the worker's delivery verifies the certificate.
func withSink(t testing.TB, s *notificationSink) bootOption {
	t.Helper()
	host := sinkHost(t, s.URL())
	ca := s.caPEM()
	return func(b *webhookBoot) {
		b.allowHosts = append(b.allowHosts, host)
		if len(ca) > 0 {
			b.caPEMs = append(b.caPEMs, ca)
		}
	}
}

// sinkTrustEnv returns the subprocess environment that lets the worker deliver
// to the given TLS sinks. A boot helper that cannot take a bootOption, such as
// msStartStandardServerEnv, appends the entries to its extra environment.
func sinkTrustEnv(t testing.TB, sinks ...*notificationSink) []string {
	t.Helper()
	var hosts []string
	var pems [][]byte
	for _, s := range sinks {
		hosts = append(hosts, sinkHost(t, s.URL()))
		if ca := s.caPEM(); len(ca) > 0 {
			pems = append(pems, ca)
		}
	}
	return trustEnv(t, hosts, pems)
}

// trustEnv returns PODIUM_WEBHOOK_ALLOWED_TARGETS naming hosts and
// SSL_CERT_FILE naming a bundle of pems, the two entries a subprocess worker
// needs to deliver to a TLS sink. Each entry is omitted when there is nothing
// to allowlist or trust.
func trustEnv(t testing.TB, hosts []string, pems [][]byte) []string {
	t.Helper()
	var env []string
	if hosts := dedupeHosts(hosts); len(hosts) > 0 {
		env = append(env, "PODIUM_WEBHOOK_ALLOWED_TARGETS="+joinComma(hosts))
	}
	if path := writeCABundle(t, pems); path != "" {
		env = append(env, "SSL_CERT_FILE="+path)
	}
	return env
}

// startWebhookAdminServer boots a standalone server whose §7.3.2 receiver CRUD
// is reachable by a minted admin Bearer token, ingesting registry. The receiver
// CRUD is admin-gated (s.requireAdmin -> core.AdminAuthorize), so the server
// boots with the injected-session-token identity provider, a bootstrap admin
// grant for alice@acme.com, and the runtime signing key seeded into the trusted
// key set it reads at startup, then mints an admin token onto the returned
// serverProc.
func startWebhookAdminServer(t *testing.T, registry string, opts ...bootOption) *serverProc {
	t.Helper()
	srv, _ := bootWebhookAdminServer(t, registry, opts...)
	return srv
}

// bootWebhookAdminServer is the shared core: it boots an admin-gated webhook
// server and returns the running server plus the runtime private key so a caller
// that needs to mint a second (non-admin) token has the key.
// startWebhookAdminServer is the common form that discards the key.
//
// The SSRF policy requires https and rejects the loopback httptest sinks by
// default, so a sink-backed test serves the sink over TLS (withSink) and the
// helper allowlists the sink host (over the address rejection, not the https
// requirement) and writes the sink certificate to a CA bundle pointed at by
// SSL_CERT_FILE so the subprocess worker's delivery verifies. A 1ms retry
// backoff records an induced failure promptly when a max-failures cap is set.
func bootWebhookAdminServer(t *testing.T, registry string, opts ...bootOption) (*serverProc, *rsa.PrivateKey) {
	t.Helper()
	var b webhookBoot
	for _, opt := range opts {
		opt(&b)
	}
	priv, pemPath := injKeyPair(t)
	home := b.home
	if home == "" {
		home = t.TempDir()
	}
	env := []string{
		"HOME=" + home,
		"PODIUM_IDENTITY_PROVIDER=injected-session-token",
		"PODIUM_OAUTH_AUDIENCE=" + injAudience,
		"PODIUM_RUNTIME_KEYS_PATH=" + injSeedRuntimeKeys(t, pemPath),
		"PODIUM_BOOTSTRAP_ADMINS=alice@acme.com",
		// An admin-defined layer (the republish helpers register one with the
		// admin token) defaults to private; make it public so the admin's
		// authenticated load_artifact poll in waitForVersion resolves. Webhook
		// delivery fires on ingest independent of read visibility.
		"PODIUM_DEFAULT_LAYER_VISIBILITY=public",
	}
	if b.maxFailures > 0 {
		env = append(env, "PODIUM_WEBHOOK_MAX_FAILURES="+strconv.Itoa(b.maxFailures))
		// A single 1ms retry: a 5xx delivery fails over once and records the
		// failure immediately, so the consecutive-failure counter advances per
		// event without waiting on the production backoff. The fast backoff is
		// only meaningful when the auto-disable cap is exercised.
		env = append(env, "PODIUM_WEBHOOK_RETRY_BACKOFF=1ms")
	}
	env = append(env, trustEnv(t, b.allowHosts, b.caPEMs)...)
	env = append(env, b.extraEnv...)
	args := []string{"serve", "--standalone"}
	if registry != "" {
		args = append(args, "--layer-path", registry)
	}
	srv := startServerArgs(t, env, args...)
	srv.adminToken = injSignJWT(t, priv, injClaims("alice@acme.com"))
	return srv, priv
}

// writeCABundle writes the test sink certificates to one PEM bundle file and
// returns its path, or "" when there are no certificates. The subprocess trusts
// it through SSL_CERT_FILE, which the Go default HTTP client honors on Linux
// (the CI platform). The httptest certificate already covers 127.0.0.1, so a
// loopback TLS sink verifies once the subprocess trusts the bundle.
func writeCABundle(t testing.TB, pems [][]byte) string {
	t.Helper()
	if len(pems) == 0 {
		return ""
	}
	var bundle bytes.Buffer
	for _, p := range pems {
		bundle.Write(p)
		if len(p) > 0 && p[len(p)-1] != '\n' {
			bundle.WriteByte('\n')
		}
	}
	path := filepath.Join(t.TempDir(), "webhook-ca-bundle.pem")
	if err := os.WriteFile(path, bundle.Bytes(), 0o600); err != nil {
		t.Fatalf("write CA bundle: %v", err)
	}
	return path
}

// requireSubprocessTLSTrust skips a test whose assertion needs the subprocess
// worker to deliver to a TLS sink. The subprocess trusts the test certificate
// through SSL_CERT_FILE, which Go's default HTTP client honors on Linux (the CI
// platform) but not on darwin, where the platform verifier ignores
// SSL_CERT_FILE and there is no env-only way to add a trust anchor. Registration
// and the SSRF/admin-gate rejections do not open a TLS connection and run on
// every platform; only the successful-delivery assertions are guarded.
func requireSubprocessTLSTrust(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "darwin" {
		t.Skip("subprocess delivery to a TLS sink needs SSL_CERT_FILE trust, which the darwin platform verifier ignores; covered on Linux CI and by the in-process pkg/webhook delivery tests")
	}
}

// dedupeHosts drops empty and duplicate allowlist hosts, preserving order.
func dedupeHosts(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, h := range in {
		if h != "" && !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	return out
}

// joinComma joins the allowlist hosts into the comma-separated form
// PODIUM_WEBHOOK_ALLOWED_TARGETS expects.
func joinComma(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += ","
		}
		out += p
	}
	return out
}

// webhookReceiver is the §7.3.2 receiver record the CRUD surface returns. The
// server projects pkg/store.WebhookReceiver onto the receiver object, whose members
// are lower snake_case under §7.2.1, so the tags below name the wire keys
// exactly. Case-insensitive matching does not bridge the snake_case
// underscore, so event_filter and failure_count decode only through the tag.
// The secret is present only on the create response (POST); a later GET masks
// it.
type webhookReceiver struct {
	ID           string   `json:"id"`
	URL          string   `json:"url"`
	Secret       string   `json:"secret"`
	EventFilter  []string `json:"event_filter"`
	Disabled     bool     `json:"disabled"`
	FailureCount int      `json:"failure_count"`
}

// webhookBearer issues an HTTP request to the running server's webhook CRUD
// surface with the server's minted admin token and an optional JSON body,
// returning the status and body. The receiver CRUD is admin-gated (§7.3.2), so
// the helpers below send Authorization: Bearer <admin token> rather than the
// header-less postJSON/getJSON, mirroring rbacBearer in auth_admin_rbac_test.go.
func webhookBearer(t testing.TB, method, url, token string, body []byte) (int, []byte) {
	t.Helper()
	var reqBody io.Reader
	if body != nil {
		reqBody = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reqBody)
	if err != nil {
		t.Fatalf("build request %s %s: %v", method, url, err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

// registerWebhook creates a §7.3.2 receiver over POST /v1/webhooks pointing at
// url, with the supplied HMAC secret and event filter (empty filter = all
// events). Supplying the secret (rather than letting the server generate one)
// lets a notificationSink verify the delivery signature against the same value.
// Receiver CRUD is admin-gated (§7.3.2), so the request carries the server's
// minted admin Bearer token (srv.adminToken, set by startWebhookAdminServer);
// the boot helper allowlists the loopback sink host so the SSRF policy permits
// the httptest target over the address rejection while the https requirement is
// satisfied by the TLS sink.
func registerWebhook(t testing.TB, srv *serverProc, url, secret string, eventFilter ...string) webhookReceiver {
	t.Helper()
	req := map[string]any{"url": url}
	if secret != "" {
		req["secret"] = secret
	}
	if len(eventFilter) > 0 {
		req["event_filter"] = eventFilter
	}
	b, _ := json.Marshal(req)
	st, body := webhookBearer(t, http.MethodPost, srv.BaseURL+"/v1/webhooks", srv.adminToken, b)
	if st != http.StatusCreated {
		t.Fatalf("POST /v1/webhooks = HTTP %d, want 201\nbody: %s", st, body)
	}
	var rec webhookReceiver
	if err := json.Unmarshal(body, &rec); err != nil {
		t.Fatalf("decode webhook create response: %v\nbody: %s", err, body)
	}
	if rec.ID == "" {
		t.Fatalf("webhook create returned empty id: %s", body)
	}
	return rec
}

// registerWebhookDebounced creates a §7.3.2 receiver with a debounce window so a
// burst of matched events coalesces into one batch delivery. It mirrors
// registerWebhook and adds the debounce field, carrying the same admin Bearer
// token.
func registerWebhookDebounced(t testing.TB, srv *serverProc, url, secret, debounce string, eventFilter ...string) webhookReceiver {
	t.Helper()
	req := map[string]any{"url": url, "debounce": debounce}
	if secret != "" {
		req["secret"] = secret
	}
	if len(eventFilter) > 0 {
		req["event_filter"] = eventFilter
	}
	b, _ := json.Marshal(req)
	st, body := webhookBearer(t, http.MethodPost, srv.BaseURL+"/v1/webhooks", srv.adminToken, b)
	if st != http.StatusCreated {
		t.Fatalf("POST /v1/webhooks (debounced) = HTTP %d, want 201\nbody: %s", st, body)
	}
	var rec webhookReceiver
	if err := json.Unmarshal(body, &rec); err != nil {
		t.Fatalf("decode webhook create response: %v\nbody: %s", err, body)
	}
	if rec.ID == "" {
		t.Fatalf("webhook create returned empty id: %s", body)
	}
	return rec
}

// getWebhook reads the current §7.3.2 receiver record over GET
// /v1/webhooks/{id}. The returned Disabled and FailureCount reflect the
// worker's persisted delivery state, so a test can assert auto-disable. The
// read endpoint is admin-gated, so the request carries srv.adminToken.
func getWebhook(t testing.TB, srv *serverProc, id string) webhookReceiver {
	t.Helper()
	st, body := webhookBearer(t, http.MethodGet, srv.BaseURL+"/v1/webhooks/"+id, srv.adminToken, nil)
	if st != http.StatusOK {
		t.Fatalf("GET /v1/webhooks/%s = HTTP %d, want 200\nbody: %s", id, st, body)
	}
	var rec webhookReceiver
	if err := json.Unmarshal(body, &rec); err != nil {
		t.Fatalf("decode webhook get response: %v\nbody: %s", err, body)
	}
	return rec
}

// waitForWebhookDisabled polls GET /v1/webhooks/{id} until the receiver reports
// disabled or the deadline elapses, returning the final record and whether it
// was disabled. The §7.3.2 auto-disable write happens in the worker's delivery
// goroutine after the triggering request returns, so the flip is observed by
// polling rather than reading once.
func waitForWebhookDisabled(t testing.TB, srv *serverProc, id string, within time.Duration) (webhookReceiver, bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	var rec webhookReceiver
	for time.Now().Before(deadline) {
		rec = getWebhook(t, srv, id)
		if rec.Disabled {
			return rec, true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return rec, rec.Disabled
}

// waitForWebhookFailureCount polls GET /v1/webhooks/{id} until the receiver's
// persisted FailureCount reaches at least want or the deadline elapses,
// returning the final record and whether the threshold was reached. The §7.3.2
// failure counter is written by the worker's delivery goroutine, so the
// increment is observed by polling rather than reading once.
func waitForWebhookFailureCount(t testing.TB, srv *serverProc, id string, want int, within time.Duration) (webhookReceiver, bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	var rec webhookReceiver
	for time.Now().Before(deadline) {
		rec = getWebhook(t, srv, id)
		if rec.FailureCount >= want || rec.Disabled {
			return rec, rec.FailureCount >= want || rec.Disabled
		}
		time.Sleep(50 * time.Millisecond)
	}
	return rec, rec.FailureCount >= want || rec.Disabled
}

// ---- bounded NDJSON change-stream client -----------------------------

// eventStreamClient is a bounded reader of the §7.6 /v1/events NDJSON change stream. It
// opens the connection, reads lines on a background goroutine into a channel,
// and yields decoded events through next, dropping {"event":"_heartbeat"}
// keepalives. close tears the connection down; the client never reads
// unbounded.
type eventStreamClient struct {
	resp   *http.Response
	cancel context.CancelFunc
	events chan registryEventLine
	closed atomic.Bool
}

// registryEventLine is the decoded form of one NDJSON line on the change
// stream. The fields mirror the §7.6 wire schema; permissive typing keeps the
// reader tolerant of added keys.
type registryEventLine struct {
	Event     string         `json:"event"`
	ID        string         `json:"id"`
	TraceID   string         `json:"trace_id"`
	Timestamp string         `json:"timestamp"`
	Actor     map[string]any `json:"actor"`
	Data      map[string]any `json:"data"`
}

// openEventStream opens GET /v1/events?type=... against srv as a caller that
// presents no identity headers. It is openEventStreamAs with nil headers.
func openEventStream(t testing.TB, srv *serverProc, eventTypes ...string) *eventStreamClient {
	t.Helper()
	return openEventStreamAs(t, srv, nil, eventTypes...)
}

// openEventStreamAs opens GET /v1/events?type=... against srv with headers set
// on the request and returns a bounded client. The headers carry the caller's
// identity (the trusted-headers X-Podium-User-* set, for example), which the
// registry resolves once when the stream opens and evaluates each §7.6 event
// against. eventTypes filters the subscription server-side (empty = all). The
// connection is established synchronously (so the subscription is registered
// before the caller fires a triggering event) and read on a background
// goroutine. The caller must call close, which t.Cleanup also enforces.
func openEventStreamAs(t testing.TB, srv *serverProc, headers http.Header, eventTypes ...string) *eventStreamClient {
	t.Helper()
	return openEventStreamQuery(t, srv, headers, "", eventTypes...)
}

// openEventStreamAfter opens an anonymous stream that resumes after the
// change event whose id is after (§7.6 Resume).
func openEventStreamAfter(t testing.TB, srv *serverProc, after string, eventTypes ...string) *eventStreamClient {
	t.Helper()
	return openEventStreamQuery(t, srv, nil, after, eventTypes...)
}

// openEventStreamQuery opens GET /v1/events with the type filter and, when
// after is set, the after parameter.
func openEventStreamQuery(t testing.TB, srv *serverProc, headers http.Header, after string, eventTypes ...string) *eventStreamClient {
	t.Helper()
	url := srv.BaseURL + "/v1/events"
	params := make([]string, 0, len(eventTypes)+1)
	for _, et := range eventTypes {
		params = append(params, "type="+et)
	}
	if after != "" {
		params = append(params, "after="+after)
	}
	if len(params) > 0 {
		url += "?" + strings.Join(params, "&")
	}
	// A dedicated client with no overall timeout: the stream stays open until
	// the test cancels it. The per-test deadline lives on the context.
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		cancel()
		t.Fatalf("build event-stream request: %v", err)
	}
	for k, vs := range headers {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		cancel()
		t.Fatalf("GET %s: %v", url, err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		cancel()
		t.Fatalf("GET /v1/events = HTTP %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/x-ndjson" {
		_ = resp.Body.Close()
		cancel()
		t.Fatalf("Content-Type=%q, want application/x-ndjson", ct)
	}
	c := &eventStreamClient{resp: resp, cancel: cancel, events: make(chan registryEventLine, 16)}
	go c.readLoop()
	t.Cleanup(c.close)
	return c
}

// readLoop reads NDJSON lines until the connection closes, decoding each into
// the events channel. Heartbeat lines are dropped so a caller never has to
// account for them.
func (c *eventStreamClient) readLoop() {
	defer close(c.events)
	r := bufio.NewReader(c.resp.Body)
	for {
		line, err := r.ReadString('\n')
		if line != "" {
			var ev registryEventLine
			if json.Unmarshal([]byte(line), &ev) == nil && ev.Event != "" && ev.Event != "_heartbeat" {
				select {
				case c.events <- ev:
				default:
				}
			}
		}
		if err != nil {
			return
		}
	}
}

// next returns the next non-heartbeat event, or fails the test if none arrives
// within the deadline. It is the bounded read: a wedged stream surfaces as a
// test failure rather than a hang.
func (c *eventStreamClient) next(t testing.TB, within time.Duration) registryEventLine {
	t.Helper()
	select {
	case ev, ok := <-c.events:
		if !ok {
			t.Fatalf("event stream closed before an event arrived")
		}
		return ev
	case <-time.After(within):
		t.Fatalf("no event within %s", within)
		return registryEventLine{}
	}
}

// waitForEvent reads events until one with the given type arrives or the
// deadline elapses, returning the matching event and whether it was seen.
// Unlike next it tolerates intervening events of other types.
func (c *eventStreamClient) waitForEvent(t testing.TB, eventType string, within time.Duration) (registryEventLine, bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return registryEventLine{}, false
		}
		select {
		case ev, ok := <-c.events:
			if !ok {
				return registryEventLine{}, false
			}
			if ev.Event == eventType {
				return ev, true
			}
		case <-time.After(remaining):
			return registryEventLine{}, false
		}
	}
}

// close cancels the request context and drains the body so the background read
// loop returns. Safe to call more than once (t.Cleanup plus an explicit call).
func (c *eventStreamClient) close() {
	if !c.closed.CompareAndSwap(false, true) {
		return
	}
	c.cancel()
	if c.resp != nil {
		_ = c.resp.Body.Close()
	}
}

// next is exercised by no test in this file but is provided for the downstream
// subscription gaps that expect exactly one event on the stream; reference it so
// the unused linter keeps the reusable primitive.
var _ = (*eventStreamClient).next
