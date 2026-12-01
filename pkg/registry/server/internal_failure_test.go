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
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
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
type failingWebhookStore struct{}

func (failingWebhookStore) List(context.Context, string) ([]webhook.Receiver, error) {
	return nil, errDriver
}

func (failingWebhookStore) Get(context.Context, string, string) (webhook.Receiver, error) {
	return webhook.Receiver{}, errDriver
}

func (failingWebhookStore) Put(context.Context, webhook.Receiver) error { return errDriver }

func (failingWebhookStore) Delete(context.Context, string, string) error { return errDriver }

// Spec: §6.10 (Internal failures), §4.7.2, §7.3.2 — the admin-grant and
// webhook routes answer a failed store with the fixed message and a trace ID,
// and a webhook lookup that fails answers 404 without the store's error.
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
	} {
		label := c.method + " " + c.path
		status, raw := call(t, c.method, ts.URL+c.path, c.body, nil)
		if status != http.StatusInternalServerError {
			t.Errorf("%s: status = %d, want 500: %s", label, status, raw)
		}
		assertNoLeak(t, label, raw)
		assertInternalFailure(t, label, decodeError(t, label, raw), "registry.unavailable", fixedUnavailable, logs, "127.0.0.1:55440")
	}
	label := "GET /v1/webhooks/wh-1"
	status, raw := call(t, http.MethodGet, ts.URL+"/v1/webhooks/wh-1", "", nil)
	if status != http.StatusNotFound {
		t.Errorf("%s: status = %d, want 404: %s", label, status, raw)
	}
	assertNoLeak(t, label, raw)
}
