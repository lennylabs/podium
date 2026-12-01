package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// spec: SS 6.10 — a message prefixed with a namespaced code is
// split into the structured envelope: discrete code/message fields plus
// the human-readable summary on `error`. Bridge-originated codes also get
// their retryable flag and remediation hint filled in.
func TestErrorResult_NamespacedCodeEnvelope(t *testing.T) {
	t.Parallel()
	m := errorResult("network.registry_unreachable: dial tcp: refused")
	if m["code"] != "network.registry_unreachable" {
		t.Errorf("code = %v, want network.registry_unreachable", m["code"])
	}
	if m["message"] != "dial tcp: refused" {
		t.Errorf("message = %v, want the text after the code prefix", m["message"])
	}
	if m["error"] != "network.registry_unreachable: dial tcp: refused" {
		t.Errorf("error summary = %v, want the full code: message string", m["error"])
	}
	if m["retryable"] != true {
		t.Errorf("retryable = %v, want true for network.registry_unreachable", m["retryable"])
	}
	if s, _ := m["suggested_action"].(string); s == "" {
		t.Errorf("suggested_action empty, want a remediation hint")
	}
}

// Messages without a namespaced code prefix are internal errors outside
// the §6.10 taxonomy and stay a bare {"error": "<msg>"}.
func TestErrorResult_NonNamespacedStaysBare(t *testing.T) {
	t.Parallel()
	for _, msg := range []string{"unknown tool: load_x", "decode load_artifact: boom", "bad"} {
		m := errorResult(msg)
		if m["error"] != msg {
			t.Errorf("error = %v, want %q", m["error"], msg)
		}
		if _, has := m["code"]; has {
			t.Errorf("msg %q unexpectedly produced a code field: %v", msg, m)
		}
	}
}

// Spec: §6.6 step 5 — a materialization write error reads with one
// "materialize:" prefix: an error from pkg/materialize keeps its own, and an
// operating-system error the writer returns unwrapped gains one.
func TestMaterializeFailure_PrefixOnce(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"materialize: .podium is a symbolic link or not a directory: \".podium/x.json\"": "materialize: .podium is a symbolic link or not a directory: \".podium/x.json\"",
		"mkdir /dest/a: permission denied":                                               "materialize: mkdir /dest/a: permission denied",
	} {
		m := materializeFailure(errors.New(in))
		if m["error"] != want {
			t.Errorf("materializeFailure(%q) error = %v, want %q", in, m["error"], want)
		}
		if _, has := m["code"]; has {
			t.Errorf("materializeFailure(%q) produced a code field: %v", in, m)
		}
	}
}

// spec: SS 6.10 — errorResultFrom propagates a
// decoded registry envelope verbatim, including the details object the
// spec example carries (runtime_iss for auth.untrusted_runtime).
func TestErrorResultFrom_PropagatesRegistryEnvelope(t *testing.T) {
	t.Parallel()
	re := &registryError{
		Status:          http.StatusForbidden,
		Code:            "auth.untrusted_runtime",
		Message:         "Runtime 'managed-runtime-x' is not registered with the registry.",
		Details:         map[string]any{"runtime_iss": "managed-runtime-x"},
		Retryable:       false,
		SuggestedAction: "Add the runtime's signing key with 'podium admin runtime register --keys-file', then restart the registry.",
	}
	m := errorResultFrom(re)
	if m["code"] != "auth.untrusted_runtime" {
		t.Errorf("code = %v, want auth.untrusted_runtime", m["code"])
	}
	details, ok := m["details"].(map[string]any)
	if !ok || details["runtime_iss"] != "managed-runtime-x" {
		t.Errorf("details = %v, want runtime_iss=managed-runtime-x", m["details"])
	}
	if m["suggested_action"] != re.SuggestedAction {
		t.Errorf("suggested_action = %v, want %q", m["suggested_action"], re.SuggestedAction)
	}
}

// A non-registryError falls back to errorResult on its message.
func TestErrorResultFrom_NonRegistryError(t *testing.T) {
	t.Parallel()
	m := errorResultFrom(errPlain("config.unknown_harness: no adapter for 'bogus'"))
	if m["code"] != "config.unknown_harness" {
		t.Errorf("code = %v, want config.unknown_harness", m["code"])
	}
}

type errPlain string

func (e errPlain) Error() string { return string(e) }

// spec: SS 6.10 — parseRegistryError decodes a structured
// envelope and falls back to an HTTP status string for non-envelope
// bodies.
func TestParseRegistryError(t *testing.T) {
	t.Parallel()
	env := `{"code":"registry.not_found","message":"no such artifact","retryable":false,"suggested_action":"check the id"}`
	err := parseRegistryError(http.StatusNotFound, []byte(env))
	re, ok := err.(*registryError)
	if !ok {
		t.Fatalf("got %T, want *registryError", err)
	}
	if re.Code != "registry.not_found" || re.Message != "no such artifact" {
		t.Errorf("decoded = %+v, want code/message from envelope", re)
	}
	if re.SuggestedAction != "check the id" {
		t.Errorf("suggested_action = %q, want passthrough", re.SuggestedAction)
	}

	// Non-envelope body: keep the status in the message.
	fb := parseRegistryError(http.StatusBadGateway, []byte("upstream boom"))
	fre, _ := fb.(*registryError)
	if fre == nil || fre.Code != "" {
		t.Fatalf("fallback = %+v, want empty code", fre)
	}
	if got := fre.Error(); got != "HTTP 502: upstream boom" {
		t.Errorf("fallback Error() = %q, want HTTP 502 prefix", got)
	}
}

func TestSplitNamespacedCode(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in       string
		wantCode string
		wantRest string
	}{
		{"network.registry_unreachable: x", "network.registry_unreachable", "x"},
		{"materialize.signature_invalid: bad sig", "materialize.signature_invalid", "bad sig"},
		{"unknown tool: load_x", "", "unknown tool: load_x"},
		{"decode load_artifact: boom", "", "decode load_artifact: boom"},
		{"no colon here", "", "no colon here"},
		{"single: word", "", "single: word"},
	}
	for _, c := range cases {
		code, rest := splitNamespacedCode(c.in)
		if code != c.wantCode || rest != c.wantRest {
			t.Errorf("splitNamespacedCode(%q) = (%q,%q), want (%q,%q)", c.in, code, rest, c.wantCode, c.wantRest)
		}
	}
}

// spec: SS 6.10 — end to end: when the registry returns a 4xx
// with a structured envelope, the bridge's tool-call result carries the
// discrete code, details, retryable, and suggested_action fields rather
// than collapsing them into an opaque "HTTP <status>: <body>" string.
func TestProxyGet_DecodesRegistryEnvelopeEndToEnd(t *testing.T) {
	t.Parallel()
	const envBody = `{"code":"auth.untrusted_runtime",` +
		`"message":"Runtime 'managed-runtime-x' is not registered with the registry.",` +
		`"details":{"runtime_iss":"managed-runtime-x"},` +
		`"retryable":false,` +
		`"suggested_action":"Add the runtime's signing key with 'podium admin runtime register --keys-file', then restart the registry."}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(envBody))
	}))
	t.Cleanup(ts.Close)

	srv := &mcpServer{cfg: &config{registry: ts.URL}, http: &http.Client{}}
	out := srv.proxyGet("/v1/load_domain", map[string]any{"path": "finance"}, nil)
	m, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("proxyGet result = %T, want map", out)
	}
	if m["code"] != "auth.untrusted_runtime" {
		t.Errorf("code = %v, want auth.untrusted_runtime", m["code"])
	}
	details, ok := m["details"].(map[string]any)
	if !ok || details["runtime_iss"] != "managed-runtime-x" {
		t.Errorf("details = %v, want runtime_iss=managed-runtime-x", m["details"])
	}
	if _, ok := m["retryable"].(bool); !ok {
		t.Errorf("retryable missing/!bool: %v", m["retryable"])
	}
	if m["suggested_action"] == "" || m["suggested_action"] == nil {
		t.Errorf("suggested_action empty, want passthrough from envelope")
	}
	// The human-readable summary remains a string for host display.
	if _, ok := m["error"].(string); !ok {
		t.Errorf("error summary missing/!string: %v", m["error"])
	}
}

// Spec: §6.10 (Internal failures) — a registry failure the registry answers
// with a fixed message and a trace ID reaches the host with both unchanged,
// so the user can quote the ID the registry log records the failure under.
func TestProxyGet_ForwardsTheTraceIDOfAnInternalFailure(t *testing.T) {
	t.Parallel()
	const envBody = `{"code":"registry.unavailable",` +
		`"message":"The registry could not complete the request because of an internal failure.",` +
		`"retryable":true,` +
		`"suggested_action":"Retry the request; if the condition persists, check the registry's health endpoint and logs.",` +
		`"trace_id":"4bf92f3577b34da6a3ce929d0e0e4736"}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(envBody))
	}))
	t.Cleanup(ts.Close)

	srv := &mcpServer{cfg: &config{registry: ts.URL}, http: &http.Client{}}
	m, ok := srv.proxyGet("/v1/load_domain", map[string]any{"path": "finance"}, nil).(map[string]any)
	if !ok {
		t.Fatal("proxyGet result is not a map")
	}
	got := fmt.Sprintf("%v %v %v %v", m["code"], m["message"], m["retryable"], m["trace_id"])
	want := "registry.unavailable The registry could not complete the request because of an internal failure. true 4bf92f3577b34da6a3ce929d0e0e4736"
	if got != want {
		t.Errorf("result = %s, want %s", got, want)
	}
}

// spec: SS 6.10 — the registry prefixes its message with the code, and the
// bridge prints "code: message", so the decoded message drops the repeated
// prefix and a refusal reads the code once.
func TestParseRegistryError_DropsTheRepeatedCodePrefix(t *testing.T) {
	t.Parallel()
	body := []byte(`{"code":"materialize.content_hash_mismatch","message":"materialize.content_hash_mismatch: close-reporting/variance"}`)
	err := parseRegistryError(http.StatusInternalServerError, body)
	if got, want := err.Error(), "materialize.content_hash_mismatch: close-reporting/variance"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	m := errorResultFrom(err)
	if got, want := m["error"], "materialize.content_hash_mismatch: close-reporting/variance"; got != want {
		t.Errorf("envelope error = %v, want %q", got, want)
	}
	if got, want := m["message"], "close-reporting/variance"; got != want {
		t.Errorf("envelope message = %v, want %q", got, want)
	}
	// A message that does not repeat the code is kept whole.
	plain := parseRegistryError(http.StatusNotFound, []byte(`{"code":"registry.not_found","message":"no such artifact"}`))
	if got, want := plain.Error(), "registry.not_found: no such artifact"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}
