package clientfloor

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/audit"
)

// floorServer serves next behind the floor of p and counts the requests
// that reached next.
func floorServer(t *testing.T, p *Policy) (*httptest.Server, *int) {
	t.Helper()
	reached := 0
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached++
		w.WriteHeader(http.StatusTeapot)
	})
	srv := httptest.NewServer(p.Middleware(next))
	t.Cleanup(srv.Close)
	return srv, &reached
}

func get(t *testing.T, url, header string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if header != "" {
		req.Header.Set(audit.ClientHeader, header)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp, body
}

// Spec: §6.10, §7.2.3 — a refused request is answered with 400 and the
// registry.client_version_unsupported envelope, whose details carry the
// client, the version, and the minimum, and never reaches the next handler.
// Matrix: §6.10 (registry.client_version_unsupported)
func TestMiddleware_RefusalEnvelope(t *testing.T) {
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })
	p := mustPolicy(t, nil, map[string]string{"cli": "0.8.0"}, "Your current version ({version}) is no longer supported. Please update podium.")
	srv, reached := floorServer(t, p)
	resp, body := get(t, srv.URL+"/v1/search_artifacts?query=x", "name=cli&version=0.7.0")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	var env map[string]any
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	want := map[string]any{
		"code":             Code,
		"message":          "Your current version (0.7.0) is no longer supported. Please update podium.",
		"retryable":        false,
		"suggested_action": "Update the client to version 0.8.0 or later.",
		"details":          map[string]any{"client": "cli", "version": "0.7.0", "minimum": "0.8.0"},
	}
	for k, v := range want {
		got, _ := json.Marshal(env[k])
		exp, _ := json.Marshal(v)
		if string(got) != string(exp) {
			t.Errorf("%s = %s, want %s", k, got, exp)
		}
	}
	if *reached != 0 {
		t.Errorf("a refused request reached the handler %d times", *reached)
	}
	line := logs.String()
	if !strings.Contains(line, "refused cli version 0.7.0, below the minimum 0.8.0") || strings.Contains(line, "Please update") {
		t.Errorf("log line = %q", line)
	}
}

// Spec: §7.2.3 — an admitted request passes through unchanged, and the
// health, readiness, metrics, web UI, and /v1/ui/ routes are admitted
// whatever the header.
func TestMiddleware_AdmitsAndExemptRoutes(t *testing.T) {
	t.Parallel()
	p := mustPolicy(t, nil, map[string]string{"cli": "0.8.0", "mcp": "0.8.0", "sdk": "0.8.0"}, "")
	srv, reached := floorServer(t, p)
	for _, h := range []string{"", "name=cli&version=0.8.0", "name=web&version=0.1.0", "name=sdk", "name=mcp&version=old"} {
		if resp, _ := get(t, srv.URL+"/v1/load_domain", h); resp.StatusCode != http.StatusTeapot {
			t.Errorf("header %q: status = %d, want the handler's 418", h, resp.StatusCode)
		}
	}
	for _, path := range []string{"/healthz", "/readyz", "/metrics", "/", "/app", "/app/", "/app/assets/index.js", "/v1/ui/session", "/v1/ui/auth/sign-in"} {
		if resp, _ := get(t, srv.URL+path, "name=cli&version=0.1.0"); resp.StatusCode != http.StatusTeapot {
			t.Errorf("%s: status = %d, want the handler's 418", path, resp.StatusCode)
		}
	}
	for _, path := range []string{"/v1/layers", "/v1/events", "/v1/ui", "/application", "/v1/admin/erase", "/objects/abc"} {
		if resp, _ := get(t, srv.URL+path, "name=cli&version=0.1.0"); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want the refusal", path, resp.StatusCode)
		}
	}
	if *reached == 0 {
		t.Error("no request reached the handler")
	}
}

// Spec: §7.2.3 — with no effective minimum the middleware is not installed.
func TestMiddleware_InactiveReturnsNext(t *testing.T) {
	t.Parallel()
	next := http.NotFoundHandler()
	var p *Policy
	if got := p.Middleware(next); got == nil {
		t.Fatal("nil handler")
	}
	srv, _ := floorServer(t, mustPolicy(t, BuiltinMinimums(), nil, ""))
	if resp, _ := get(t, srv.URL+"/v1/load_domain", "name=cli&version=0.0.1"); resp.StatusCode != http.StatusTeapot {
		t.Errorf("status = %d", resp.StatusCode)
	}
}
