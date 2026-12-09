package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"
)

// registryAnswering serves every request with status and body.
func registryAnswering(t *testing.T, status int, body string) string {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(ts.Close)
	return ts.URL
}

// resourceCall runs method through the JSON-RPC dispatch and returns the
// response.
func resourceCall(t *testing.T, s *mcpServer, method, params string) rpcResponse {
	t.Helper()
	return s.handle(rpcRequest{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: method, Params: json.RawMessage(params)})
}

// wantResourceError fails unless resp is a JSON-RPC error with no result,
// the code, the message, and data carrying dataCode.
func wantResourceError(t *testing.T, name string, resp rpcResponse, code int, message, dataCode string) map[string]any {
	t.Helper()
	if resp.Result != nil {
		t.Errorf("%s: result = %v, want none", name, resp.Result)
	}
	if resp.Error == nil {
		t.Fatalf("%s: no error", name)
	}
	if resp.Error.Code != code {
		t.Errorf("%s: code = %d, want %d", name, resp.Error.Code, code)
	}
	if message != "" && resp.Error.Message != message {
		t.Errorf("%s: message = %q, want %q", name, resp.Error.Message, message)
	}
	data, _ := resp.Error.Data.(map[string]any)
	if dataCode == "" {
		if resp.Error.Data != nil {
			t.Errorf("%s: data = %v, want none", name, resp.Error.Data)
		}
		return nil
	}
	if data["code"] != dataCode {
		t.Errorf("%s: data = %v, want the %s envelope", name, resp.Error.Data, dataCode)
	}
	if _, ok := data["error"]; ok {
		t.Errorf("%s: data carries the bridge's error summary: %v", name, data)
	}
	return data
}

// Spec: §6.1.1 (Resource requests), §7.2.3 — each class of registry error on
// resources/list and resources/read is a JSON-RPC error: a client version
// refusal with its rendered message, a failure inside the registry with its
// trace ID, an expired token, a registry that cannot be reached, and an
// artifact that does not exist, each with the code the rule maps it to and
// the envelope as data.
func TestResourceErrors_RegistryErrorClasses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, status, body string
		code               int
		message, dataCode  string
	}{
		{"client version refusal", "400", `{"code":"registry.client_version_unsupported","message":"Update podium-mcp.\u001b[0m","details":{"client":"mcp","version":"0.7.0","minimum":"0.8.0"},"retryable":false,"suggested_action":"Update the client to version 0.8.0 or later."}`,
			rpcInternalError, "Update podium-mcp.[0m", "registry.client_version_unsupported"},
		{"registry unavailable", "500", `{"code":"registry.unavailable","message":"The registry could not complete the request because of an internal failure.","retryable":true,"trace_id":"4bf92f3577b34da6a3ce929d0e0e4736"}`,
			rpcInternalError, "The registry could not complete the request because of an internal failure.", "registry.unavailable"},
		{"expired token", "401", `{"code":"auth.token_expired","message":"The authenticated token has expired.","retryable":false}`,
			rpcInternalError, "The authenticated token has expired.", "auth.token_expired"},
		{"not found", "404", `{"code":"registry.not_found","message":"artifact not found: x"}`,
			rpcResourceNotFound, "artifact not found: x", "registry.not_found"},
		{"empty message", "400", `{"code":"quota.materialize_rate_exceeded"}`,
			rpcInternalError, "quota.materialize_rate_exceeded", "quota.materialize_rate_exceeded"},
	}
	for _, tc := range cases {
		status := map[string]int{"400": 400, "401": 401, "404": 404, "500": 500}[tc.status]
		s := newTestServer(t, &config{registry: registryAnswering(t, status, tc.body), harness: "none", cacheMode: "always-revalidate", verifyPolicy: "never"})
		for _, call := range []struct{ method, params string }{
			{"resources/list", `{}`},
			{"resources/read", `{"uri":"podium://artifact/x"}`},
		} {
			data := wantResourceError(t, tc.name+" "+call.method, resourceCall(t, s, call.method, call.params), tc.code, tc.message, tc.dataCode)
			if tc.name == "registry unavailable" && data["trace_id"] != "4bf92f3577b34da6a3ce929d0e0e4736" {
				t.Errorf("%s: data lacks the trace ID: %v", call.method, data)
			}
			if tc.name == "client version refusal" {
				if d, _ := data["details"].(map[string]any); d["minimum"] != "0.8.0" {
					t.Errorf("%s: data lacks the details: %v", call.method, data)
				}
			}
		}
	}

	unreachable := newTestServer(t, &config{registry: "http://127.0.0.1:1", harness: "none", cacheMode: "always-revalidate", verifyPolicy: "never"})
	for _, call := range []struct{ method, params string }{{"resources/list", `{}`}, {"resources/read", `{"uri":"podium://artifact/x"}`}} {
		wantResourceError(t, "unreachable "+call.method, resourceCall(t, unreachable, call.method, call.params), rpcInternalError, "", "network.registry_unreachable")
	}
}

// Spec: §6.1.1 (Resource requests) — the MCP server's own refusals on a
// resource request are JSON-RPC errors too: parameters that do not decode
// and a URI outside podium://artifact/<id> are invalid params carrying
// registry.invalid_argument, a registry answer with no artifact is
// registry.not_found, and a registry response that does not decode carries
// no §6.10 code, so it is an internal error with no data.
func TestResourceErrors_BridgeRefusals(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, &config{registry: registryAnswering(t, 200, `{"delivery_record":3}`), harness: "none", cacheMode: "always-revalidate", verifyPolicy: "never"})
	wantResourceError(t, "undecodable params", resourceCall(t, s, "resources/read", `{`), rpcInvalidParams, "", "registry.invalid_argument")
	wantResourceError(t, "bad URI", resourceCall(t, s, "resources/read", `{"uri":"file:///etc/passwd"}`), rpcInvalidParams, "uri must be podium://artifact/<id> or podium://artifact/<id>@layer:<layer-ref>", "registry.invalid_argument")
	wantResourceError(t, "no artifact", resourceCall(t, s, "resources/read", `{"uri":"podium://artifact/absent"}`), rpcResourceNotFound, "absent", "registry.not_found")

	garbled := newTestServer(t, &config{registry: registryAnswering(t, 200, `not json`), harness: "none", cacheMode: "always-revalidate", verifyPolicy: "never"})
	resp := resourceCall(t, garbled, "resources/list", `{}`)
	wantResourceError(t, "undecodable registry answer", resp, rpcInternalError, "", "")
	if !strings.HasPrefix(resp.Error.Message, "decode sync/manifest") {
		t.Errorf("message = %q", resp.Error.Message)
	}
}

// Spec: §6.1.1 (Resource requests), §4.7.11 (User home) — a refused
// resources/read carries the notices of the process in
// error.data.attestation_warning, whether or not the failure has a §6.10
// code.
func TestResourceErrors_NoticesInData(t *testing.T) {
	t.Parallel()
	e := newConsumerEnv(t)
	e.home, e.homeErr = "", errors.New("no entry for uid")
	s := newTestServer(t, &config{registry: "http://127.0.0.1:1", harness: "none", cacheMode: "always-revalidate", verifyPolicy: "never", attestation: e.mustLoad(t)})
	for _, params := range []string{`{"uri":"podium://artifact/x"}`, `{"uri":"other://x"}`, `{`} {
		resp := resourceCall(t, s, "resources/read", params)
		if resp.Error == nil {
			t.Fatalf("%s: no error", params)
		}
		data, _ := resp.Error.Data.(map[string]any)
		if w, _ := data["attestation_warning"].(string); !strings.Contains(w, "constraint user_home") {
			t.Errorf("%s: data = %v, want the user_home notice", params, resp.Error.Data)
		}
	}
	// A failure with no §6.10 code gains a data object with the notices.
	out, rerr := resourceResponse(map[string]any{"error": "decode failed", "attestation_warning": "notice"})
	if out != nil || rerr.Code != rpcInternalError || rerr.Message != "decode failed" {
		t.Fatalf("resourceResponse = %v %+v", out, rerr)
	}
	if d, _ := rerr.Data.(map[string]any); len(d) != 1 || d["attestation_warning"] != "notice" {
		t.Errorf("data = %v, want the notices alone", rerr.Data)
	}
}

// Spec: §6.1.1 (Resource requests), §4.7.11 — a resources/read the
// attestation check refuses under require is a JSON-RPC error carrying the
// attestation code, and a read delivered under warn keeps its result and its
// attestation_warning there.
func TestResourceErrors_AttestationRefusalAndWarning(t *testing.T) {
	t.Parallel()
	r := newAttestRegistry(t)
	strict := newConsumerEnv(t)
	requirePolicy(t, strict, r, "require", "bob@acme.com")
	s := attestServer(t, r, strict.mustLoad(t), t.TempDir(), "always-revalidate")
	resp := resourceCall(t, s, "resources/read", `{"uri":"podium://artifact/finance/pay"}`)
	data := wantResourceError(t, "require", resp, rpcInternalError, "", "materialize.attestation_untrusted")
	if d, _ := data["details"].(map[string]any); d["artifact_id"] != "finance/pay" {
		t.Errorf("data = %v, want the requested ID in details", data)
	}

	loose := newConsumerEnv(t)
	requirePolicy(t, loose, r, "warn", "bob@acme.com")
	w := attestServer(t, r, loose.mustLoad(t), t.TempDir(), "always-revalidate")
	ok := resourceCall(t, w, "resources/read", `{"uri":"podium://artifact/finance/pay"}`)
	if ok.Error != nil {
		t.Fatalf("warn: error = %+v, want the result", ok.Error)
	}
	m, _ := ok.Result.(map[string]any)
	if _, has := m["contents"]; !has {
		t.Errorf("warn: result = %v, want contents", m)
	}
	if aw, _ := m["attestation_warning"].(string); !strings.Contains(aw, "materialize.attestation_untrusted") {
		t.Errorf("warn: attestation_warning = %q", aw)
	}
}

// Spec: §6.1.1 (Resource requests), §6.9 (Auth token expired,
// oauth-device-code) — a resource request whose credential the identity
// provider refuses to issue is no unreachable registry: the device-code
// failure carries auth.token_expired with the reauthentication hint, and
// the registry receives no request.
func TestResourceErrors_IdentityProviderRefusal(t *testing.T) {
	t.Parallel()
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"access_denied"}`)
	}))
	t.Cleanup(idp.Close)
	hits := 0
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(reg.Close)
	s := newTestServer(t, &config{registry: reg.URL, harness: "none", cacheMode: "always-revalidate", verifyPolicy: "never",
		identityProvider: "oauth-device-code", oauthAuthEndpoint: idp.URL})
	for _, call := range []struct{ method, params string }{{"resources/list", `{}`}, {"resources/read", `{"uri":"podium://artifact/x"}`}} {
		resp := resourceCall(t, s, call.method, call.params)
		data := wantResourceError(t, "identity provider "+call.method, resp, rpcInternalError, "", "auth.token_expired")
		if !strings.Contains(resp.Error.Message, "access_denied") || data["retryable"] != false {
			t.Errorf("%s: error = %+v", call.method, resp.Error)
		}
		if hint, _ := data["suggested_action"].(string); !strings.Contains(hint, "sign-in") {
			t.Errorf("%s: suggested_action = %q", call.method, hint)
		}
	}
	if hits != 0 {
		t.Errorf("the registry received %d requests", hits)
	}
	// The credential error keeps its cause inspectable.
	cause := errors.New("device-code: access_denied")
	if !errors.Is(&credentialError{err: cause}, cause) {
		t.Error("credentialError does not unwrap to its cause")
	}
}

// Spec: §6.1.1 (Resource requests), §7.2.3 — every error message is
// rendered as a client renders a refusal message: an envelope message with
// ESC and BEL loses them, and a failure with no §6.10 code, such as a 500
// with a long HTML body, is rendered and cut to 1024 code points.
func TestResourceErrors_MessagesAreRendered(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, &config{registry: registryAnswering(t, 500, `{"code":"registry.unavailable","message":"bad\u001b[2J\u0007msg"}`), harness: "none", cacheMode: "always-revalidate", verifyPolicy: "never"})
	resp := resourceCall(t, s, "resources/list", `{}`)
	wantResourceError(t, "control characters", resp, rpcInternalError, "bad[2Jmsg", "registry.unavailable")

	// Text that renders to nothing keeps a fixed message.
	if _, e := resourceResponse(map[string]any{"error": "\x1b\x07"}); e.Message != "the resource request failed" {
		t.Errorf("empty rendered text: message = %q", e.Message)
	}

	html := "<html>" + strings.Repeat("<p>oops\x1b</p>", 400) + "</html>"
	h := newTestServer(t, &config{registry: registryAnswering(t, 500, html), harness: "none", cacheMode: "always-revalidate", verifyPolicy: "never"})
	for _, call := range []struct{ method, params string }{{"resources/list", `{}`}, {"resources/read", `{"uri":"podium://artifact/x"}`}} {
		r := resourceCall(t, h, call.method, call.params)
		wantResourceError(t, "html 500 "+call.method, r, rpcInternalError, "", "")
		if n := utf8.RuneCountInString(r.Error.Message); n != 1024 || strings.ContainsRune(r.Error.Message, 0x1b) || !strings.HasPrefix(r.Error.Message, "HTTP 500: <html>") {
			t.Errorf("%s: message has %d code points: %q", call.method, n, r.Error.Message[:40])
		}
	}
}

// Spec: §6.10 (auth.token_expired), §6.9 (oauth-device-code), §7.4 — a
// meta-tool call whose device-code credential the identity provider refuses
// to issue reports auth.token_expired with the reauthentication hint, as a
// resource request does, under every cache mode that contacts the registry.
// The registry receives no request, so the call reports neither
// network.registry_unreachable nor an offline status.
// Matrix: §6.10 (auth.token_expired)
func TestToolCall_IdentityProviderRefusal(t *testing.T) {
	t.Parallel()
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"access_denied"}`)
	}))
	t.Cleanup(idp.Close)
	var hits atomic.Int32
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(reg.Close)
	for _, mode := range []string{"always-revalidate", "offline-first"} {
		s := newTestServer(t, &config{registry: reg.URL, harness: "none", cacheMode: mode, verifyPolicy: "never",
			identityProvider: "oauth-device-code", oauthAuthEndpoint: idp.URL})
		for _, tool := range []struct {
			name string
			args map[string]any
		}{
			{"load_artifact", map[string]any{"id": "team/x"}},
			{"load_domain", map[string]any{"path": "team"}},
			{"search_domains", map[string]any{"query": "x"}},
			{"search_artifacts", map[string]any{"query": "x"}},
		} {
			out, ok := s.dispatchTool(toolCallParams{Name: tool.name, Arguments: tool.args}).(map[string]any)
			if !ok || out["code"] != "auth.token_expired" || out["retryable"] != false {
				t.Errorf("%s %s = %v, want auth.token_expired", mode, tool.name, out)
				continue
			}
			if hint, _ := out["suggested_action"].(string); !strings.Contains(hint, "sign-in") {
				t.Errorf("%s %s: suggested_action = %q", mode, tool.name, hint)
			}
			if _, offline := out["status"]; offline {
				t.Errorf("%s %s carries an offline status: %v", mode, tool.name, out)
			}
		}
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("the registry received %d requests", n)
	}
}
