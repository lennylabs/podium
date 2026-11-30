package serverboot

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const metricsUnitToken = "metrics-scrape-token-0123456789abcdef"

// Spec: §13.8 (Protecting /metrics) — the main listener serves /metrics on a
// loopback bind, behind the gate when a token is set, not at all when a
// separate listener takes it, and not at all on a non-loopback bind with
// neither setting.
func TestMountMetrics_MainListenerRule(t *testing.T) {
	t.Parallel()
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	cases := []struct {
		name          string
		cfg           Config
		auth          string
		want          int
		wantWithToken int
	}{
		{"loopback", Config{bind: "127.0.0.1:8080"}, "", http.StatusOK, http.StatusOK},
		{"non-loopback", Config{bind: "0.0.0.0:8080"}, "", http.StatusNotFound, http.StatusNotFound},
		{"non-loopback with token", Config{bind: "0.0.0.0:8080", metricsToken: metricsUnitToken}, "", http.StatusForbidden, http.StatusOK},
		{"loopback with token", Config{bind: "127.0.0.1:8080", metricsToken: metricsUnitToken}, "", http.StatusForbidden, http.StatusOK},
		{"separate listener", Config{bind: "127.0.0.1:8080", metricsAddr: "127.0.0.1:0"}, "", http.StatusNotFound, http.StatusNotFound},
		{"loopback behind trusted-headers", Config{bind: "127.0.0.1:8080", identityProvider: "trusted-headers"}, "", http.StatusNotFound, http.StatusNotFound},
		{"loopback behind external", Config{bind: "127.0.0.1:8080", identityProvider: "external"}, "", http.StatusNotFound, http.StatusNotFound},
		{"loopback with a proxy secret", Config{bind: "127.0.0.1:8080", identityProvider: "oidc-jwt", trustedProxySecret: "s"}, "", http.StatusNotFound, http.StatusNotFound},
		{"loopback under oidc-jwt", Config{bind: "127.0.0.1:8080", identityProvider: "oidc-jwt"}, "", http.StatusOK, http.StatusOK},
		{"trusted-headers with token", Config{bind: "127.0.0.1:8080", identityProvider: "trusted-headers", metricsToken: metricsUnitToken}, "", http.StatusForbidden, http.StatusOK},
	}
	for _, c := range cases {
		mux := http.NewServeMux()
		cfg := c.cfg
		mountMetrics(mux, ok, &cfg)
		for _, withToken := range []bool{false, true} {
			req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
			want := c.want
			if withToken {
				req.Header.Set("Authorization", "Bearer "+metricsUnitToken)
				want = c.wantWithToken
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != want {
				t.Errorf("%s (token=%v): status %d, want %d", c.name, withToken, rec.Code, want)
			}
		}
	}
}

// Spec: §13.8 (Protecting /metrics) — the separate listener serves /metrics
// alone behind the gate, a bind failure is returned, and no address starts
// nothing.
func TestStartMetricsListener(t *testing.T) {
	t.Parallel()
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })

	stop, err := startMetricsListener(&Config{}, ok)
	if err != nil {
		t.Fatalf("no address: %v", err)
	}
	stop()

	// Reserve a port, then ask for the same one so the bind fails.
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	if _, err := startMetricsListener(&Config{metricsAddr: held.Addr().String()}, ok); err == nil || !strings.Contains(err.Error(), "PODIUM_METRICS_ADDR") {
		t.Errorf("bind of a held address: err %v, want a PODIUM_METRICS_ADDR bind error", err)
	}

	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	_ = free.Close()
	stop, err = startMetricsListener(&Config{metricsAddr: addr, metricsToken: metricsUnitToken}, ok)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer stop()
	get := func(path, auth string) int {
		req, _ := http.NewRequest(http.MethodGet, "http://"+addr+path, nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if got := get("/metrics", "Bearer "+metricsUnitToken); got != http.StatusOK {
		t.Errorf("with token: %d, want 200", got)
	}
	if got := get("/metrics", ""); got != http.StatusForbidden {
		t.Errorf("without token: %d, want 403", got)
	}
	if got := get("/v1/quota", "Bearer "+metricsUnitToken); got != http.StatusNotFound {
		t.Errorf("other route: %d, want 404", got)
	}
}

// Spec: §13.8 (Protecting /metrics) — the token follows the operator-token
// rules and the address must be host:port.
func TestMetricsSettingsError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		token, addr string
		wantErr     bool
	}{
		{"", "", false},
		{metricsUnitToken, "127.0.0.1:9090", false},
		{metricsUnitToken, ":9090", false},
		{"", "[::1]:9090", false},
		{"short", "", true},
		{metricsUnitToken + " x", "", true},
		{metricsUnitToken + "\n", "", true},
		{"", "127.0.0.1", true},
		{"", "127.0.0.1:9090", false},
		{"", "0.0.0.0:9090", true},
		{"", ":9090", true},
		{metricsUnitToken, "0.0.0.0:9090", false},
	}
	for _, c := range cases {
		err := metricsSettingsError(c.token, c.addr)
		if (err != nil) != c.wantErr {
			t.Errorf("metricsSettingsError(%q, %q) = %v, wantErr %v", c.token, c.addr, err, c.wantErr)
		}
		if err != nil && (!strings.HasPrefix(err.Error(), "config.invalid") || (c.token != "" && strings.Contains(err.Error(), c.token))) {
			t.Errorf("metricsSettingsError(%q, %q) = %v, want config.invalid without the token", c.token, c.addr, err)
		}
	}
}
