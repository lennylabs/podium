package server_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/pkg/identity"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/webhook"
)

// tooLargeAction is the suggested action of registry.request_too_large, the
// §6.10 example's text.
const tooLargeAction = "Send a smaller request, such as a batch that names fewer IDs, or ask the registry operator to raise PODIUM_REQUEST_MAX_BODY_BYTES."

// bodyLimitServer boots a filesystem registry holding team/x behind the
// given options and returns its URL.
func bodyLimitServer(t *testing.T, opts ...server.Option) string {
	t.Helper()
	dir := t.TempDir()
	testharness.WriteTree(t, dir, testharness.WriteTreeOption{
		Path: "team/x/ARTIFACT.md", Content: "---\ntype: agent\nversion: 1.0.0\ndescription: d\n---\n\nbody\n",
	})
	srv, err := server.NewFromFilesystem(dir, opts...)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts.URL
}

// chunked hides the length of r from net/http, so the client sends the body
// without a Content-Length and the registry finds its size only as it reads.
type chunked struct{ io.Reader }

// sendBody sends body to url with method and returns the status and the
// response body. A chunked body goes out without a Content-Length.
func sendBody(t *testing.T, method, url string, body io.Reader) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

// paddedBatch returns a batchLoad body for team/x that is exactly n bytes
// long, padded with white space inside the JSON object, so every byte of it
// would decode if the registry read it.
func paddedBatch(n int) string {
	head, tail := `{"ids":["team/x"]`, `}`
	return head + strings.Repeat(" ", n-len(head)-len(tail)) + tail
}

// assertTooLarge fails unless status and body are the §6.10
// registry.request_too_large refusal for limit.
func assertTooLarge(t *testing.T, what string, status int, body []byte, limit int64) {
	t.Helper()
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("%s: status %d (%s), want 413", what, status, body)
	}
	var env struct {
		Code            string         `json:"code"`
		Message         string         `json:"message"`
		Details         map[string]any `json:"details"`
		Retryable       *bool          `json:"retryable"`
		SuggestedAction string         `json:"suggested_action"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("%s: decode %s: %v", what, body, err)
	}
	wantMsg := "The request body is larger than the registry's limit of " + jsonInt(limit) + " bytes."
	if env.Code != "registry.request_too_large" || env.Message != wantMsg ||
		len(env.Details) != 1 || env.Details["limit_bytes"] != float64(limit) ||
		env.Retryable == nil || *env.Retryable || env.SuggestedAction != tooLargeAction {
		t.Errorf("%s: envelope %s, want registry.request_too_large with limit_bytes %d", what, body, limit)
	}
}

// batchStatus returns the status of the single entry of a batchLoad
// response.
func batchStatus(t *testing.T, body []byte) string {
	t.Helper()
	var out []struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(body, &out); err != nil || len(out) != 1 {
		t.Fatalf("batch response %s: %v", body, err)
	}
	return out[0].Status
}

// declareLength sends a POST whose Content-Length header declares length
// bytes over a raw connection, writes only the head of the body, and returns
// the response. The registry can answer only if it refuses the request on the
// declared size, without waiting for the body.
func declareLength(t *testing.T, base, path string, length int64) (int, []byte) {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(base, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	head := "POST " + path + " HTTP/1.1\r\nHost: registry\r\nContent-Type: application/json\r\nContent-Length: " +
		jsonInt(length) + "\r\n\r\n" + `{"ids":["team/x"]`
	if _, err := conn.Write([]byte(head)); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

func jsonInt(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// Spec: §7.2.1 (Request body limit), §6.10 — a batchLoad body larger than
// PODIUM_REQUEST_MAX_BODY_BYTES is refused with 413
// registry.request_too_large whether its Content-Length declares the size or
// it arrives without one, and a body of exactly the limit loads.
// Matrix: §6.10 (registry.request_too_large)
func TestRequestBodyLimit_BatchLoad(t *testing.T) {
	t.Parallel()
	const limit = 1024
	url := bodyLimitServer(t, server.WithMaxRequestBodyBytes(limit)) + "/v1/artifacts:batchLoad"
	status, body := sendBody(t, http.MethodPost, url, strings.NewReader(paddedBatch(limit+1)))
	assertTooLarge(t, "declared length one byte over", status, body, limit)
	status, body = sendBody(t, http.MethodPost, url, chunked{strings.NewReader(paddedBatch(4 * limit))})
	assertTooLarge(t, "chunked body", status, body, limit)
	status, body = sendBody(t, http.MethodPost, url, chunked{strings.NewReader(paddedBatch(limit + 1))})
	assertTooLarge(t, "chunked body one byte over", status, body, limit)
	for name, r := range map[string]io.Reader{
		"declared": strings.NewReader(paddedBatch(limit)),
		"chunked":  chunked{strings.NewReader(paddedBatch(limit))},
	} {
		status, body = sendBody(t, http.MethodPost, url, r)
		if status != http.StatusOK || batchStatus(t, body) != "ok" {
			t.Errorf("%s body at the limit: %d %s, want the batch served", name, status, body)
		}
	}
}

// Spec: §7.2.1 (Request body limit), §13.12 — a registry built without the
// setting bounds bodies at the 4 MiB default, so a larger batchLoad body is
// refused rather than read whole.
func TestRequestBodyLimit_DefaultIsFourMiB(t *testing.T) {
	t.Parallel()
	base := bodyLimitServer(t)
	url := base + "/v1/artifacts:batchLoad"
	status, body := declareLength(t, base, "/v1/artifacts:batchLoad", 4<<20+1)
	assertTooLarge(t, "declared length over the default", status, body, 4<<20)
	status, body = sendBody(t, http.MethodPost, url, chunked{strings.NewReader(paddedBatch(4<<20 + 1))})
	assertTooLarge(t, "chunked body over the default", status, body, 4<<20)
	status, body = sendBody(t, http.MethodPost, url, strings.NewReader(paddedBatch(4<<20)))
	if status != http.StatusOK {
		t.Errorf("body of exactly 4 MiB: %d %.200s, want 200", status, body)
	}
}

// Spec: §7.2.1 (Request body limit), §8.7 — POST /v1/usage reads its body
// under the setting, so a body over the limit is refused with 413 rather than
// cut short and reported as malformed JSON.
func TestRequestBodyLimit_Usage(t *testing.T) {
	t.Parallel()
	url := bodyLimitServer(t) + "/v1/usage"
	big := `{"artifacts":["team/x"]` + strings.Repeat(" ", 2<<20) + `}`
	// The bytes after the JSON value count against the limit, so a body
	// whose value is small but whose length is one byte over is refused.
	status, body := sendBody(t, http.MethodPost, url, chunked{strings.NewReader(big + strings.Repeat(" ", 4<<20+1-len(big)))})
	assertTooLarge(t, "usage body over 4 MiB", status, body, 4<<20)
	status, body = sendBody(t, http.MethodPost, url, strings.NewReader(big))
	if status != http.StatusOK {
		t.Errorf("2 MiB usage body: %d %s, want 200", status, body)
	}
}

// Spec: §7.2.1 (Request body limit) — a refusal the registry makes before it
// reads the body wins over the size: a caller whose credential fails
// verification receives the auth refusal for an oversized batch.
func TestRequestBodyLimit_AuthRefusalWins(t *testing.T) {
	t.Parallel()
	base := bodyLimitServer(t, server.WithMaxRequestBodyBytes(64), server.WithIdentityVerifier(func(*http.Request) (layer.Identity, error) {
		return layer.Identity{}, &identity.UntrustedRuntimeError{Issuer: "x", Reason: "unregistered"}
	}))
	status, body := sendBody(t, http.MethodPost, base+"/v1/artifacts:batchLoad", strings.NewReader(paddedBatch(1024)))
	if status != http.StatusUnauthorized || !strings.Contains(string(body), "auth.untrusted_runtime") {
		t.Errorf("oversized batch with a failed credential: %d %s, want 401 auth.untrusted_runtime", status, body)
	}
}

// Spec: §7.2.1 (Request body limit) — the admin grant, webhook receiver
// create and update, and tenant endpoints read their bodies under the setting and refuse a
// larger body with 413 without acting on it, while the same request within
// the limit is served.
func TestRequestBodyLimit_AdminEndpoints(t *testing.T) {
	t.Parallel()
	const limit = 256
	pad := func(js string) string { return js[:len(js)-1] + strings.Repeat(" ", 2*limit) + "}" }

	wstore := store.NewMemory()
	worker := &webhook.Worker{Store: wstore, HTTPClient: http.DefaultClient}
	_, ts := bootWebhookRegistry(t, server.WithWebhooks(worker), server.WithMaxRequestBodyBytes(limit))
	t.Cleanup(ts.Close)
	grant := `{"user_id":"bob@acme.com"}`
	status, body := sendBody(t, http.MethodPost, ts.URL+"/v1/admin/grants", strings.NewReader(pad(grant)))
	assertTooLarge(t, "admin grant", status, body, limit)
	receiver := `{"url":"https://hooks.acme.com/a","secret":"s"}`
	status, body = sendBody(t, http.MethodPost, ts.URL+"/v1/webhooks", chunked{strings.NewReader(pad(receiver))})
	assertTooLarge(t, "webhook receiver create", status, body, limit)
	if rs, err := wstore.ListWebhookReceivers(context.Background(), "default"); err != nil || len(rs) != 0 {
		t.Errorf("receivers after the refused create = %v, %v; want none", rs, err)
	}
	if err := wstore.CreateWebhookReceiver(context.Background(), store.WebhookReceiver{ID: "wh-a", TenantID: "default",
		URL: "https://hooks.acme.com/a", Secret: "s"}); err != nil {
		t.Fatal(err)
	}
	status, body = sendBody(t, http.MethodPut, ts.URL+"/v1/webhooks/wh-a", strings.NewReader(pad(`{"url":"https://hooks.acme.com/b"}`)))
	assertTooLarge(t, "webhook receiver update", status, body, limit)
	if rec, err := wstore.GetWebhookReceiver(context.Background(), "default", "wh-a"); err != nil || rec.URL != "https://hooks.acme.com/a" {
		t.Errorf("receiver after the refused update = %+v, %v; want its URL unchanged", rec, err)
	}
	status, body = sendBody(t, http.MethodPost, ts.URL+"/v1/admin/grants", strings.NewReader(grant))
	if status != http.StatusCreated {
		t.Errorf("admin grant within the limit: %d %s, want 201", status, body)
	}

	tts, st := bootTenantServer(t, operatorCaller, true, server.WithMaxRequestBodyBytes(limit))
	if err := st.GrantOperator(context.Background(), operatorCaller.Sub); err != nil {
		t.Fatal(err)
	}
	status, body = sendBody(t, http.MethodPost, tts.URL+"/v1/admin/tenants", strings.NewReader(pad(`{"name":"globex.com"}`)))
	assertTooLarge(t, "tenant create", status, body, limit)
	if _, err := st.GetTenant(context.Background(), "globex.com"); err == nil {
		t.Error("the refused create stored a tenant")
	}
	status, body = sendBody(t, http.MethodPatch, tts.URL+"/v1/admin/tenants/default", strings.NewReader(pad(`{"active":false}`)))
	assertTooLarge(t, "tenant update", status, body, limit)
	if tn, err := st.GetTenant(context.Background(), "default"); err != nil || !tn.Active {
		t.Errorf("tenant after the refused update = %+v, %v; want it active", tn, err)
	}
}

// errReader fails every read, standing in for a client that drops the
// connection mid-body.
type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("connection reset by peer") }

// Spec: §7.2.1 (Request body limit) — a body that cannot be read for a reason
// other than its size is refused with 400 registry.invalid_argument.
func TestRequestBodyLimit_ReadFailure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	testharness.WriteTree(t, dir, testharness.WriteTreeOption{
		Path: "team/x/ARTIFACT.md", Content: "---\ntype: agent\nversion: 1.0.0\ndescription: d\n---\n\nbody\n",
	})
	srv, err := server.NewFromFilesystem(dir)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/artifacts:batchLoad", errReader{})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "read request body: connection reset by peer") {
		t.Errorf("unreadable body: %d %s, want 400 naming the read failure", rec.Code, rec.Body.String())
	}
}
