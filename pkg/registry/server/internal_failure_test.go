package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/objectstore"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
	"github.com/lennylabs/podium/pkg/vector"
	"github.com/lennylabs/podium/pkg/webhook"
)

// The tests in this file pin §6.10 "Internal failures": a request the
// registry cannot complete because a dependency failed is answered with the
// code's fixed message and a trace ID, the response carries no text of the
// dependency's error, and the registry log records that error under the same
// trace ID. Before the fix every route below echoed the driver's error, which
// names the database host and port, schemas that carry tenant IDs, and DDL.
//
// They capture the process-wide log, so they do not run in parallel.

// fixedUnavailable is the message of every registry.unavailable failure the
// registry answers with its default message.
const fixedUnavailable = "The registry could not complete the request because of an internal failure."

// errDriver stands in for the error a Postgres driver returns when the
// database is unreachable or refuses a statement. Its text names what a
// caller must not learn.
var errDriver = errors.New(`dial tcp 127.0.0.1:55440: connect: connection refused; driver: bad connection; pq: CREATE TABLE IF NOT EXISTS "tenant_acme".manifests (id TEXT)`)

// leakMarkers are fragments of a store or driver error that no response may
// carry: the closed SQLite store's error and the parts of errDriver.
var leakMarkers = []string{"database is closed", "sql:", "sqlite", "dial tcp", "127.0.0.1:55440", "bad connection", "CREATE TABLE", "tenant_acme", "pq:"}

var traceIDForm = regexp.MustCompile(`^[0-9a-f]{32}$`)

// wireEnvelope is the §6.10 error envelope as a client decodes it, trace_id
// included.
type wireEnvelope struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
	TraceID   string `json:"trace_id"`
}

// lockedBuffer is a log destination that handlers may write concurrently.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureLog sends the standard logger to a buffer for the rest of the test.
func captureLog(t *testing.T) *lockedBuffer {
	t.Helper()
	buf := &lockedBuffer{}
	prev := log.Writer()
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return buf
}

// call sends one request and returns the status and the raw body.
func call(t *testing.T, method, url, body string, header map[string]string) (int, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

// assertNoLeak fails when raw carries a fragment of a store or driver error.
func assertNoLeak(t *testing.T, label string, raw []byte) {
	t.Helper()
	for _, m := range leakMarkers {
		if bytes.Contains(raw, []byte(m)) {
			t.Errorf("%s: response carries %q: %s", label, m, raw)
		}
	}
}

// assertInternalFailure checks one envelope of a failure inside the registry:
// the code, the fixed message, a trace ID, no store text, and a log line that
// carries the same trace ID and the store's error.
func assertInternalFailure(t *testing.T, label string, env wireEnvelope, code, msg string, logs *lockedBuffer, rawWant string) {
	t.Helper()
	got := fmt.Sprintf("%s %q retryable=%v", env.Code, env.Message, env.Retryable)
	want := fmt.Sprintf("%s %q retryable=%v", code, msg, code == "registry.unavailable")
	if got != want {
		t.Errorf("%s: envelope = %s, want %s", label, got, want)
	}
	if !traceIDForm.MatchString(env.TraceID) {
		t.Errorf("%s: trace_id = %q, want 32 lowercase hexadecimal characters", label, env.TraceID)
		return
	}
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "trace_id="+env.TraceID) && strings.Contains(line, rawWant) {
			return
		}
	}
	t.Errorf("%s: no log line carries trace_id=%s and %q:\n%s", label, env.TraceID, rawWant, logs.String())
}

// decodeError decodes a §6.10 envelope from raw.
func decodeError(t *testing.T, label string, raw []byte) wireEnvelope {
	t.Helper()
	var env wireEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("%s: decode %s: %v", label, raw, err)
	}
	return env
}

// closedSQLite returns a SQLite store holding tenant t whose database is
// closed, so every later call fails with the driver's error.
func closedSQLite(t *testing.T) *store.SQLite {
	t.Helper()
	st, err := store.OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTenant(context.Background(), store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return st
}

// Spec: §6.10 (Internal failures) — the anonymous meta-tool reads, the
// stored-row and quota reads, and each bulk-load item answer a failed
// metadata store with the fixed message and a trace ID.
func TestInternalFailure_MetaToolReadsHideTheStore(t *testing.T) {
	logs := captureLog(t)
	st := closedSQLite(t)
	ts := httptest.NewServer(server.New(core.New(st, "t", nil)).Handler())
	t.Cleanup(ts.Close)

	for _, c := range []struct {
		method, path, body string
		status             int
		msg                string
	}{
		{http.MethodGet, "/v1/search_artifacts?query=x", "", http.StatusInternalServerError, fixedUnavailable},
		{http.MethodGet, "/v1/load_domain?path=team", "", http.StatusInternalServerError, fixedUnavailable},
		{http.MethodGet, "/v1/load_artifact?id=team/a", "", http.StatusInternalServerError, fixedUnavailable},
		{http.MethodGet, "/v1/quota", "", http.StatusServiceUnavailable, "the registry could not read the tenant's usage"},
		{http.MethodGet, "/v1/catalog", "", http.StatusInternalServerError, fixedUnavailable},
		{http.MethodGet, "/v1/dependents?id=team/a", "", http.StatusInternalServerError, fixedUnavailable},
		{http.MethodGet, "/v1/domain/analyze?path=team", "", http.StatusInternalServerError, fixedUnavailable},
		{http.MethodGet, "/v1/scope/preview", "", http.StatusInternalServerError, fixedUnavailable},
		{http.MethodGet, "/v1/sync/manifest", "", http.StatusInternalServerError, fixedUnavailable},
		{http.MethodGet, "/v1/overlap", "", http.StatusInternalServerError, fixedUnavailable},
		{http.MethodGet, "/v1/usage", "", http.StatusInternalServerError, fixedUnavailable},
	} {
		label := c.method + " " + c.path
		status, raw := call(t, c.method, ts.URL+c.path, c.body, nil)
		if status != c.status {
			t.Errorf("%s: status = %d, want %d: %s", label, status, c.status, raw)
		}
		assertNoLeak(t, label, raw)
		assertInternalFailure(t, label, decodeError(t, label, raw), "registry.unavailable", c.msg, logs, "database is closed")
	}

	// Spec: §7.6.2 — a bulk load answers 200 and reports each item; an item
	// the store failed carries the fixed message and the request's trace ID.
	label := "POST /v1/artifacts:batchLoad"
	status, raw := call(t, http.MethodPost, ts.URL+"/v1/artifacts:batchLoad", `{"ids":["team/a"]}`, nil)
	if status != http.StatusOK {
		t.Fatalf("%s: status = %d: %s", label, status, raw)
	}
	assertNoLeak(t, label, raw)
	var items []struct {
		ID     string        `json:"id"`
		Status string        `json:"status"`
		Error  *wireEnvelope `json:"error"`
	}
	if err := json.Unmarshal(raw, &items); err != nil || len(items) != 1 || items[0].Error == nil {
		t.Fatalf("%s: body %s, want one error item (%v)", label, raw, err)
	}
	env := *items[0].Error
	msg := fixedUnavailable
	if env.Code == "registry.unknown" {
		msg = "The registry could not complete this item because of an internal failure."
	}
	if env.Code != "registry.unavailable" && env.Code != "registry.unknown" {
		t.Errorf("%s: item code = %q, want registry.unavailable or registry.unknown", label, env.Code)
	}
	assertInternalFailure(t, label, env, env.Code, msg, logs, "database is closed")
}

// Spec: §6.10 (Internal failures), §7.3.1 — the layer routes answer a failed
// metadata store with the fixed message and a trace ID, and a layer admin
// check the store could not answer is refused without the store's error.
func TestInternalFailure_LayerRoutesHideTheStore(t *testing.T) {
	logs := captureLog(t)
	st := closedSQLite(t)
	ts := httptest.NewServer(server.NewLayerEndpoint(st, "t", nil).Handler())
	t.Cleanup(ts.Close)
	label := "GET /v1/layers"
	status, raw := call(t, http.MethodGet, ts.URL+"/v1/layers", "", nil)
	if status != http.StatusInternalServerError {
		t.Errorf("%s: status = %d, want 500: %s", label, status, raw)
	}
	assertNoLeak(t, label, raw)
	assertInternalFailure(t, label, decodeError(t, label, raw), "registry.unavailable", fixedUnavailable, logs, "database is closed")

	// The admin callback serverboot installs returns core.ErrUnavailable
	// wrapping the store's error when the grant table cannot be read.
	mem := store.NewMemory()
	if err := mem.CreateTenant(context.Background(), store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	ep := server.NewLayerEndpoint(mem, "t", nil).WithAdminAuth(func(*http.Request) error {
		return fmt.Errorf("%w: %v", core.ErrUnavailable, errDriver)
	})
	admin := httptest.NewServer(ep.Handler())
	t.Cleanup(admin.Close)
	label = "POST /v1/layers (admin check unavailable)"
	status, raw = call(t, http.MethodPost, admin.URL+"/v1/layers",
		`{"id":"team","source_type":"local","local_path":"/srv/layers/team"}`, nil)
	if status != http.StatusForbidden {
		t.Errorf("%s: status = %d, want 403: %s", label, status, raw)
	}
	assertNoLeak(t, label, raw)
	if env := decodeError(t, label, raw); env.Code != "auth.forbidden" || env.Message != "admin authorization could not be evaluated" {
		t.Errorf("%s: envelope = %s %q, want auth.forbidden with the fixed refusal", label, env.Code, env.Message)
	}
	if !strings.Contains(logs.String(), "127.0.0.1:55440") {
		t.Errorf("%s: the store error is not logged:\n%s", label, logs.String())
	}
}

// Spec: §6.10 (Internal failures), §7.3.3 — tenant management answers a
// failed metadata store with the fixed message and a trace ID, so a refused
// CREATE TABLE does not reach the caller, and an operator check the store
// could not answer is refused without the store's error.
func TestInternalFailure_TenantRoutesHideTheStore(t *testing.T) {
	logs := captureLog(t)
	ts, fault, _ := bootFaultTenantServer(t)
	fault.Err = errDriver
	fault.FailMethod("CreateTenant")
	fault.FailMethod("ListTenants")
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPost, "/v1/admin/tenants", `{"name":"globex.com"}`},
		{http.MethodGet, "/v1/admin/tenants", ""},
	} {
		label := c.method + " " + c.path
		status, raw := call(t, c.method, ts.URL+c.path, c.body, nil)
		if status != http.StatusInternalServerError {
			t.Errorf("%s: status = %d, want 500: %s", label, status, raw)
		}
		assertNoLeak(t, label, raw)
		assertInternalFailure(t, label, decodeError(t, label, raw), "registry.unavailable", fixedUnavailable, logs, "CREATE TABLE")
	}

	ts2, fault2, _ := bootFaultTenantServer(t)
	fault2.Err = errDriver
	fault2.FailMethod("IsOperator")
	label := "GET /v1/admin/tenants (operator check unavailable)"
	status, raw := call(t, http.MethodGet, ts2.URL+"/v1/admin/tenants", "", nil)
	if status != http.StatusForbidden {
		t.Errorf("%s: status = %d, want 403: %s", label, status, raw)
	}
	assertNoLeak(t, label, raw)
	if env := decodeError(t, label, raw); env.Message != "operator authorization could not be evaluated" {
		t.Errorf("%s: message = %q, want the fixed refusal", label, env.Message)
	}
}

// grantFailStore fails the admin-grant writes with errDriver.
type grantFailStore struct{ store.Store }

func (grantFailStore) GrantAdmin(context.Context, store.AdminGrant) error { return errDriver }

func (grantFailStore) RevokeAdmin(context.Context, string, string) error { return errDriver }

// failingWebhookStore fails every receiver operation with errDriver.
type failingWebhookStore struct{ store.WebhookStore }

func (failingWebhookStore) ListWebhookReceivers(context.Context, string) ([]store.WebhookReceiver, error) {
	return nil, errDriver
}

func (failingWebhookStore) GetWebhookReceiver(context.Context, string, string) (store.WebhookReceiver, error) {
	return store.WebhookReceiver{}, errDriver
}

func (failingWebhookStore) CreateWebhookReceiver(context.Context, store.WebhookReceiver) error {
	return errDriver
}

func (failingWebhookStore) UpdateWebhookReceiver(context.Context, string, string, store.WebhookReceiverPatch) (store.WebhookReceiver, error) {
	return store.WebhookReceiver{}, errDriver
}

func (failingWebhookStore) DeleteWebhookReceiver(context.Context, string, string) error {
	return errDriver
}

// Spec: §6.10 (Internal failures), §4.7.2, §7.3.2 — the admin-grant and
// webhook routes answer a failed store with the fixed message and a trace ID,
// a receiver read included, so a store outage never reads as a missing
// receiver.
func TestInternalFailure_AdminAndWebhookRoutesHideTheStore(t *testing.T) {
	logs := captureLog(t)
	mem := store.NewMemory()
	if err := mem.CreateTenant(context.Background(), store.Tenant{ID: "default"}); err != nil {
		t.Fatal(err)
	}
	const admin = "alice@acme.com"
	if err := mem.GrantAdmin(context.Background(), store.AdminGrant{UserID: admin, OrgID: "default"}); err != nil {
		t.Fatal(err)
	}
	srv := server.New(core.New(grantFailStore{mem}, "default", nil),
		server.WithIdentityResolver(func(*http.Request) layer.Identity {
			return layer.Identity{Sub: admin, IsAuthenticated: true}
		}),
		server.WithWebhooks(&webhook.Worker{Store: failingWebhookStore{}, HTTPClient: http.DefaultClient}),
	)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPost, "/v1/admin/grants", `{"user_id":"bob@acme.com"}`},
		{http.MethodDelete, "/v1/admin/grants?user_id=bob@acme.com", ""},
		{http.MethodGet, "/v1/webhooks", ""},
		// A receiver read that fails is a store failure, never a missing
		// receiver, on the read and on the update's existence check.
		{http.MethodGet, "/v1/webhooks/wh-1", ""},
		{http.MethodPut, "/v1/webhooks/wh-1", `{"disabled":true}`},
	} {
		label := c.method + " " + c.path
		status, raw := call(t, c.method, ts.URL+c.path, c.body, nil)
		if status != http.StatusInternalServerError {
			t.Errorf("%s: status = %d, want 500: %s", label, status, raw)
		}
		assertNoLeak(t, label, raw)
		assertInternalFailure(t, label, decodeError(t, label, raw), "registry.unavailable", fixedUnavailable, logs, "127.0.0.1:55440")
	}
}

// failStore fails the store methods named in fail with errDriver and forwards
// every other call, so a test reaches the failure of one step of a route
// whose earlier steps read the store successfully.
type failStore struct {
	store.Store
	fail map[string]bool
}

func (s failStore) ListLayerConfigs(ctx context.Context, tenantID string) ([]store.LayerConfig, error) {
	if s.fail["ListLayerConfigs"] {
		return nil, errDriver
	}
	return s.Store.ListLayerConfigs(ctx, tenantID)
}

func (s failStore) DeleteLayerConfig(ctx context.Context, tenantID, id string) error {
	if s.fail["DeleteLayerConfig"] {
		return errDriver
	}
	return s.Store.DeleteLayerConfig(ctx, tenantID, id)
}

func (s failStore) PutLayerConfig(ctx context.Context, cfg store.LayerConfig) error {
	if s.fail["PutLayerConfig"] {
		return errDriver
	}
	return s.Store.PutLayerConfig(ctx, cfg)
}

func (s failStore) RegisterLayerConfig(ctx context.Context, cfg store.LayerConfig, read *store.LayerConfig, unlessLive bool) (bool, error) {
	if s.fail["PutLayerConfig"] {
		return false, errDriver
	}
	return s.Store.RegisterLayerConfig(ctx, cfg, read, unlessLive)
}

func (s failStore) ReorderLayerConfigs(ctx context.Context, tenantID string, orders []store.LayerOrderWrite) ([]string, error) {
	if s.fail["PutLayerConfig"] {
		return nil, errDriver
	}
	return s.Store.ReorderLayerConfigs(ctx, tenantID, orders)
}

func (s failStore) PutLayerConfigKeepingVisibility(ctx context.Context, cfg store.LayerConfig) error {
	if s.fail["PutLayerConfig"] {
		return errDriver
	}
	return s.Store.PutLayerConfigKeepingVisibility(ctx, cfg)
}

func (s failStore) RestoreLayerConfig(ctx context.Context, tenantID, id string) error {
	if s.fail["RestoreLayerConfig"] {
		return errDriver
	}
	return s.Store.RestoreLayerConfig(ctx, tenantID, id)
}

func (s failStore) ListManifests(ctx context.Context, tenantID string) ([]store.ManifestRecord, error) {
	if s.fail["ListManifests"] {
		return nil, errDriver
	}
	return s.Store.ListManifests(ctx, tenantID)
}

func (s failStore) UpdateTenantIf(ctx context.Context, t, expect store.Tenant) error {
	if s.fail["UpdateTenantIf"] {
		return errDriver
	}
	return s.Store.UpdateTenantIf(ctx, t, expect)
}

// assertOpaque checks one failure response of a route: the status, no store
// text, and the fixed message with a trace ID that a log line carries with
// the store's error.
func assertOpaque(t *testing.T, label string, status, wantStatus int, raw []byte, logs *lockedBuffer, logged string) {
	t.Helper()
	if status != wantStatus {
		t.Errorf("%s: status = %d, want %d: %s", label, status, wantStatus, raw)
	}
	assertNoLeak(t, label, raw)
	assertInternalFailure(t, label, decodeError(t, label, raw), "registry.unavailable", fixedUnavailable, logs, logged)
}

// layerMux mounts an endpoint's layer routes and its erase route.
func layerMux(ep *server.LayerEndpoint) *httptest.Server {
	mux := http.NewServeMux()
	mux.Handle("/v1/layers", ep.Handler())
	mux.Handle("/v1/layers/", ep.Handler())
	mux.Handle("/v1/admin/erase", ep.EraseHandler())
	return httptest.NewServer(mux)
}

// Spec: §6.10 (Internal failures), §7.3.1, §8.5 — every layer write answers a
// store failure at any of its steps with the fixed message and a trace ID:
// erase, restore, and reorder on a closed store, and erase's delete,
// unregister's delete, registration's write, and reorder's write on a store
// that fails that step alone.
func TestInternalFailure_LayerWritesHideTheStore(t *testing.T) {
	logs := captureLog(t)
	ts := layerMux(server.NewLayerEndpoint(closedSQLite(t), "t", nil))
	t.Cleanup(ts.Close)
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPost, "/v1/admin/erase", `{"user_id":"bob@acme.com","salt":"s"}`},
		{http.MethodPost, "/v1/layers/restore?id=team", ""},
		{http.MethodPost, "/v1/layers/reorder", `{"order":["team"]}`},
	} {
		status, raw := call(t, c.method, ts.URL+c.path, c.body, nil)
		assertOpaque(t, c.method+" "+c.path+" (closed store)", status, http.StatusInternalServerError, raw, logs, "database is closed")
	}

	for _, c := range []struct {
		fail, method, path, body string
	}{
		{"DeleteLayerConfig", http.MethodPost, "/v1/admin/erase", `{"user_id":"bob@acme.com","salt":"s"}`},
		{"DeleteLayerConfig", http.MethodDelete, "/v1/layers?id=team", ""},
		{"PutLayerConfig", http.MethodPost, "/v1/layers", `{"id":"fresh","source_type":"local","local_path":"/srv/fresh"}`},
		{"PutLayerConfig", http.MethodPost, "/v1/layers/reorder", `{"order":["team"]}`},
	} {
		mem := store.NewMemory()
		ctx := context.Background()
		if err := mem.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
			t.Fatal(err)
		}
		if err := mem.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "team", SourceType: "local", LocalPath: "/srv/team", Public: true, UserDefined: true, Owner: "bob@acme.com"}); err != nil {
			t.Fatal(err)
		}
		ts := layerMux(server.NewLayerEndpoint(failStore{Store: mem, fail: map[string]bool{c.fail: true}}, "t", nil))
		status, raw := call(t, c.method, ts.URL+c.path, c.body, nil)
		ts.Close()
		assertOpaque(t, c.method+" "+c.path+" ("+c.fail+" fails)", status, http.StatusInternalServerError, raw, logs, "127.0.0.1:55440")
	}
}

// writeFailWebhookStore holds its receivers in memory and fails every write
// with errDriver.
type writeFailWebhookStore struct{ *store.Memory }

func (writeFailWebhookStore) CreateWebhookReceiver(context.Context, store.WebhookReceiver) error {
	return errDriver
}

func (writeFailWebhookStore) UpdateWebhookReceiver(context.Context, string, string, store.WebhookReceiverPatch) (store.WebhookReceiver, error) {
	return store.WebhookReceiver{}, errDriver
}

func (writeFailWebhookStore) DeleteWebhookReceiver(context.Context, string, string) error {
	return errDriver
}

// Spec: §6.10 (Internal failures), §7.3.2 — a webhook receiver write the
// store fails answers the fixed message and a trace ID.
func TestInternalFailure_WebhookWritesHideTheStore(t *testing.T) {
	logs := captureLog(t)
	mem := store.NewMemory()
	if err := mem.CreateWebhookReceiver(context.Background(), store.WebhookReceiver{ID: "wh-1", TenantID: "default", URL: "https://hooks.acme.com/a", Secret: "s"}); err != nil {
		t.Fatal(err)
	}
	_, ts := bootWebhookRegistry(t, server.WithWebhooks(&webhook.Worker{Store: writeFailWebhookStore{mem}, HTTPClient: http.DefaultClient}))
	t.Cleanup(ts.Close)
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPost, "/v1/webhooks", `{"url":"https://hooks.acme.com/b"}`},
		{http.MethodPut, "/v1/webhooks/wh-1", `{"disabled":true}`},
		{http.MethodDelete, "/v1/webhooks/wh-1", ""},
	} {
		status, raw := call(t, c.method, ts.URL+c.path, c.body, nil)
		assertOpaque(t, c.method+" "+c.path, status, http.StatusInternalServerError, raw, logs, "127.0.0.1:55440")
	}
}

// Spec: §6.10 (Internal failures), §4.7 — a single-artifact re-embed the
// store fails answers the fixed message and a trace ID.
func TestInternalFailure_ReembedOneHidesTheStore(t *testing.T) {
	logs := captureLog(t)
	reg := core.New(closedSQLite(t), "t", nil).WithVectorSearch(vector.NewMemory(8), leakingEmbedder{})
	ts := httptest.NewServer(server.New(reg, server.WithUnauthenticatedReembed()).Handler())
	t.Cleanup(ts.Close)
	status, raw := call(t, http.MethodPost, ts.URL+"/v1/admin/reembed?artifact=team/a&version=1.0.0", "", nil)
	assertOpaque(t, "POST /v1/admin/reembed?artifact", status, http.StatusInternalServerError, raw, logs, "database is closed")
}

// brokenObjects is an object store whose presign, stat, and streaming read
// fail with errDriver once broken is set. Get keeps working, so the stored-row
// admission that reads the bytes still admits the row.
type brokenObjects struct {
	objectstore.Provider
	broken atomic.Bool
}

func (b *brokenObjects) Presign(ctx context.Context, key string, ttl time.Duration) (string, error) {
	if b.broken.Load() {
		return "", errDriver
	}
	return b.Provider.Presign(ctx, key, ttl)
}

func (b *brokenObjects) Stat(ctx context.Context, key string) (objectstore.ObjectInfo, error) {
	if b.broken.Load() {
		return objectstore.ObjectInfo{}, errDriver
	}
	return b.Provider.Stat(ctx, key)
}

func (b *brokenObjects) GetStream(ctx context.Context, key string) (io.ReadCloser, objectstore.ObjectInfo, error) {
	if b.broken.Load() {
		return nil, objectstore.ObjectInfo{}, errDriver
	}
	return b.Provider.GetStream(ctx, key)
}

// Spec: §6.10 (Internal failures), §7.2, §7.6.2 — an object store that fails
// after ingest is answered with the fixed message and a trace ID on the
// object route (HEAD and GET), on a load whose resource or manifest body
// cannot be presigned, and on a bulk-load item.
func TestInternalFailure_ObjectStoreHidesItsError(t *testing.T) {
	logs := captureLog(t)
	big := strings.Repeat("z", int(objectstore.InlineCutoff)+2048)
	reg := t.TempDir()
	writeTree(t, reg, map[string]string{
		"finance/big/ARTIFACT.md":     "---\ntype: agent\nversion: 1.0.0\ndescription: An artifact with a large bundled resource.\n---\n\nBody.\n",
		"finance/big/scripts/big.txt": big,
	})
	fs, err := objectstore.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// WithObjectStore sets the base URL only on a store it recognizes as the
	// filesystem store, so the wrapped one carries its own.
	fs.BaseURL = "http://objects.test"
	objects := &brokenObjects{Provider: fs}
	srv, err := server.NewFromFilesystem(reg, server.WithObjectStore(objects, "http://objects.test", 0))
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	status, raw := call(t, http.MethodGet, ts.URL+"/v1/load_artifact?id=finance/big", "", nil)
	var load struct {
		LargeResources map[string]struct {
			URL string `json:"presigned_url"`
		} `json:"large_resources"`
	}
	if err := json.Unmarshal(raw, &load); err != nil || status != http.StatusOK {
		t.Fatalf("load before the failure = %d %s (%v)\n%s", status, raw, err, logs.String())
	}
	objURL := load.LargeResources["scripts/big.txt"].URL
	objPath := objURL[strings.Index(objURL, "/objects/"):]
	objects.broken.Store(true)

	if status, _ := call(t, http.MethodHead, ts.URL+objPath, "", nil); status != http.StatusInternalServerError {
		t.Errorf("HEAD %s: status = %d, want 500", objPath, status)
	}
	for _, path := range []string{objPath, "/v1/load_artifact?id=finance/big"} {
		status, raw := call(t, http.MethodGet, ts.URL+path, "", nil)
		assertOpaque(t, "GET "+path, status, http.StatusInternalServerError, raw, logs, "127.0.0.1:55440")
	}

	label := "POST /v1/artifacts:batchLoad (presign fails)"
	status, raw = call(t, http.MethodPost, ts.URL+"/v1/artifacts:batchLoad", `{"ids":["finance/big"]}`, nil)
	if status != http.StatusOK {
		t.Fatalf("%s: status = %d: %s", label, status, raw)
	}
	assertNoLeak(t, label, raw)
	var items []struct {
		Error *wireEnvelope `json:"error"`
	}
	if err := json.Unmarshal(raw, &items); err != nil || len(items) != 1 || items[0].Error == nil {
		t.Fatalf("%s: body %s, want one error item (%v)", label, raw, err)
	}
	assertInternalFailure(t, label, *items[0].Error, "registry.unknown",
		"The registry could not complete this item because of an internal failure.", logs, "127.0.0.1:55440")

	// A manifest body above the inline cutoff travels through the object
	// store, and a store that cannot be read answers the load.
	st := store.NewMemory()
	if err := st.CreateTenant(t.Context(), store.Tenant{ID: "default"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutManifest(t.Context(), storetest.Seal(t, store.ManifestRecord{
		TenantID: "default", Layer: "l", ArtifactID: "finance/glossary", Version: "1.0.0", ContentHash: "sha256:c",
		Type: "agent", Frontmatter: mbLargeAgentDoc(), Body: []byte("glossary line\n"),
	}, nil, nil)); err != nil {
		t.Fatal(err)
	}
	bodyFS, err := objectstore.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bodyFS.BaseURL = "http://objects.test"
	bodyObjects := &brokenObjects{Provider: bodyFS}
	bodyObjects.broken.Store(true)
	bodyReg := core.New(st, "default", []layer.Layer{{ID: "l", Precedence: 1, Visibility: layer.Visibility{Public: true}}})
	bodyTS := httptest.NewServer(server.New(bodyReg, server.WithObjectStore(bodyObjects, "http://objects.test", time.Hour)).Handler())
	t.Cleanup(bodyTS.Close)
	status, raw = call(t, http.MethodGet, bodyTS.URL+"/v1/load_artifact?id=finance/glossary", "", nil)
	assertOpaque(t, "GET /v1/load_artifact (manifest body)", status, http.StatusInternalServerError, raw, logs, "127.0.0.1:55440")
}
