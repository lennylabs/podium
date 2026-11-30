package server_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/registry/server"
)

// Spec: §13.8 (Protecting /metrics) — the gate admits only the configured
// bearer token, refuses every other request with 403 auth.forbidden without
// echoing the token, and is a pass-through when no token is configured.
func TestMetricsTokenGate(t *testing.T) {
	t.Parallel()
	const token = "metrics-scrape-token-0123456789abcdef"
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	gated := server.MetricsTokenGate(token, ok)
	cases := map[string]struct {
		auth string
		want int
	}{
		"token":        {"Bearer " + token, http.StatusOK},
		"none":         {"", http.StatusForbidden},
		"wrong":        {"Bearer other", http.StatusForbidden},
		"prefix":       {"Bearer " + token[:10], http.StatusForbidden},
		"other scheme": {"Basic " + token, http.StatusForbidden},
	}
	for name, c := range cases {
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		if c.auth != "" {
			req.Header.Set("Authorization", c.auth)
		}
		rec := httptest.NewRecorder()
		gated.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("%s: status %d, want %d", name, rec.Code, c.want)
		}
		if c.want == http.StatusForbidden {
			body := rec.Body.String()
			if !strings.Contains(body, `"auth.forbidden"`) || strings.Contains(body, token) {
				t.Errorf("%s: body %s, want auth.forbidden without the token", name, body)
			}
		}
	}
	rec := httptest.NewRecorder()
	server.MetricsTokenGate("", ok).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("no token configured: status %d, want 200", rec.Code)
	}
}

// Spec: §13.8 (Protecting /metrics), §13.10 — the loopback test the metrics
// rule applies matches the bind refusals.
func TestIsLoopbackBind(t *testing.T) {
	t.Parallel()
	for bind, want := range map[string]bool{
		"127.0.0.1:8080": true,
		"[::1]:8080":     true,
		"localhost:8080": true,
		"0.0.0.0:8080":   false,
		"[::]:8080":      false,
		":8080":          false,
		"10.0.0.5:8080":  false,
	} {
		if got := server.IsLoopbackBind(bind); got != want {
			t.Errorf("IsLoopbackBind(%q) = %v, want %v", bind, got, want)
		}
	}
}
