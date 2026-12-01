package e2e

import (
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness/auditharness"
)

// metricsTestToken is a PODIUM_METRICS_TOKEN that meets the 32-character rule.
const metricsTestToken = "metrics-scrape-token-0123456789abcdef"

var deniedCounterRE = regexp.MustCompile(`(?m)^podium_visibility_denied_total ([0-9.e+]+)$`)

// metricsAuth is the request header that carries metricsTestToken.
var metricsAuth = map[string]string{"Authorization": "Bearer " + metricsTestToken}

// deniedCounter scrapes url (a /metrics URL) with metricsTestToken and returns
// podium_visibility_denied_total.
func deniedCounter(t *testing.T, url string) float64 {
	t.Helper()
	st, body := gwHeaderGet(t, url, metricsAuth)
	if st != http.StatusOK {
		t.Fatalf("GET %s = %d %s", url, st, body)
	}
	m := deniedCounterRE.FindSubmatch(body)
	if m == nil {
		t.Fatalf("podium_visibility_denied_total absent:\n%s", body)
	}
	v, err := strconv.ParseFloat(string(m[1]), 64)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// Spec: §13.8 (Metric content) — the visibility-denial counter moves by the
// same amount for an anonymous load of an ID held only in a layer the caller
// cannot see as for an ID that does not exist, so a reader of /metrics cannot
// tell the two apart from a request of their own.
func TestMetrics_DeniedCounterCarriesNoExistenceSignal(t *testing.T) {
	t.Parallel()
	srv, _ := gwTrustedHeadersRegistry(t, "PODIUM_METRICS_TOKEN="+metricsTestToken)
	probe := func(id string) (int, float64) {
		before := deniedCounter(t, srv.BaseURL+"/metrics")
		st, _ := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id="+id, nil)
		return st, deniedCounter(t, srv.BaseURL+"/metrics") - before
	}
	stHidden, dHidden := probe("secret")
	stMissing, dMissing := probe("does-not-exist")
	if stHidden != http.StatusNotFound || stMissing != http.StatusNotFound {
		t.Fatalf("statuses = %d and %d, want 404 for both", stHidden, stMissing)
	}
	if dHidden != dMissing {
		t.Errorf("podium_visibility_denied_total moved by %v for the hidden ID and by %v for the missing one", dHidden, dMissing)
	}
	if dMissing != 1 {
		t.Errorf("podium_visibility_denied_total moved by %v for a not-found load, want 1", dMissing)
	}
}

// Spec: §13.8 (Protecting /metrics) — with PODIUM_METRICS_TOKEN set, /metrics
// answers only a request that carries the token as a bearer credential and
// refuses every other request with 403 auth.forbidden, never echoing the token.
func TestMetrics_TokenGate(t *testing.T) {
	t.Parallel()
	srv, _ := gwTrustedHeadersRegistry(t, "PODIUM_METRICS_TOKEN="+metricsTestToken)
	for name, hdr := range map[string]map[string]string{
		"no credential": nil,
		"wrong token":   {"Authorization": "Bearer not-the-token"},
		"basic scheme":  {"Authorization": "Basic " + metricsTestToken},
	} {
		st, body := gwHeaderGet(t, srv.BaseURL+"/metrics", hdr)
		if st != http.StatusForbidden || !strings.Contains(string(body), `"auth.forbidden"`) {
			t.Errorf("%s: GET /metrics = %d %s, want 403 auth.forbidden", name, st, body)
		}
		if strings.Contains(string(body), metricsTestToken) {
			t.Errorf("%s: the refusal echoes the token: %s", name, body)
		}
	}
	st, body := gwHeaderGet(t, srv.BaseURL+"/metrics", map[string]string{"Authorization": "Bearer " + metricsTestToken})
	if st != http.StatusOK || !strings.Contains(string(body), "podium_visibility_denied_total") {
		t.Errorf("GET /metrics with the token = %d, want 200 with the metric set\n%s", st, body)
	}
}

// metricsListenerRE reads the address the separate metrics listener reports.
var metricsListenerRE = regexp.MustCompile(`metrics: Prometheus endpoint mounted at http://([^/\s]+)/metrics`)

// Spec: §13.8 (Protecting /metrics) — PODIUM_METRICS_ADDR serves /metrics on a
// separate listener that serves no other route, applies the token there, and
// takes the endpoint off the main listener.
func TestMetrics_SeparateListener(t *testing.T) {
	t.Parallel()
	srv, _ := gwTrustedHeadersRegistry(t,
		"PODIUM_METRICS_ADDR=127.0.0.1:0", "PODIUM_METRICS_TOKEN="+metricsTestToken)
	var addr string
	deadline := time.Now().Add(10 * time.Second)
	for addr == "" && time.Now().Before(deadline) {
		if m := metricsListenerRE.FindStringSubmatch(srv.log()); m != nil {
			addr = m[1]
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if addr == "" {
		t.Fatalf("the metrics listener reported no address:\n%s", srv.log())
	}
	tok := map[string]string{"Authorization": "Bearer " + metricsTestToken}
	if st, body := gwHeaderGet(t, srv.BaseURL+"/metrics", tok); st != http.StatusNotFound {
		t.Errorf("main listener GET /metrics = %d, want 404\n%s", st, body)
	}
	if st, _ := gwHeaderGet(t, "http://"+addr+"/metrics", nil); st != http.StatusForbidden {
		t.Errorf("metrics listener without the token = %d, want 403", st)
	}
	if st, body := gwHeaderGet(t, "http://"+addr+"/metrics", tok); st != http.StatusOK || !strings.Contains(string(body), "podium_visibility_denied_total") {
		t.Errorf("metrics listener with the token = %d, want 200 with the metric set", st)
	}
	if st, _ := gwHeaderGet(t, "http://"+addr+"/v1/load_artifact?id=welcome", nil); st != http.StatusNotFound {
		t.Errorf("metrics listener served a meta-tool route: %d", st)
	}
}

// Spec: §13.8 (Protecting /metrics) — with neither setting, a registry on a
// non-loopback bind serves no /metrics on its main listener and logs that the
// endpoint is withheld, naming both variables.
func TestMetrics_WithheldOnNonLoopbackBind(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"seed/ARTIFACT.md": agentArtifact("seed")})
	srv := launchServer(t, []string{"HOME=" + t.TempDir(), "PODIUM_ALLOW_PUBLIC_BIND=true"},
		"serve", "--standalone", "--layer-path", reg, "--bind", "0.0.0.0:0")
	if st, body := gwHeaderGet(t, srv.BaseURL+"/metrics", nil); st != http.StatusNotFound {
		t.Errorf("GET /metrics = %d, want 404\n%s", st, body)
	}
	log := srv.log()
	for _, want := range []string{"/metrics withheld", "PODIUM_METRICS_TOKEN", "PODIUM_METRICS_ADDR"} {
		if !strings.Contains(log, want) {
			t.Errorf("start log missing %q:\n%s", want, log)
		}
	}
}

// Spec: §13.8 (Metric content) — a load of an ID hidden from the caller and a
// load of an ID that does not exist write the same audit records, so the audit
// delivery series move alike. With an HTTP audit destination that refuses
// every batch, the queue depth grows by the same amount for ten hidden-ID loads
// as for ten missing-ID loads.
func TestMetrics_AuditQueueDepthCarriesNoExistenceSignal(t *testing.T) {
	t.Parallel()
	rcv := auditharness.NewReceiver(t)
	rcv.SetResponse(http.StatusServiceUnavailable, "600")
	srv, _ := gwTrustedHeadersRegistry(t, "PODIUM_METRICS_TOKEN="+metricsTestToken,
		"PODIUM_AUDIT_LOG_PATH="+filepath.Join(t.TempDir(), "audit.log")+","+rcv.URL())
	const series = `podium_audit_queue_depth{destination="http"}`
	depth := func() float64 {
		t.Helper()
		st, body := gwHeaderGet(t, srv.BaseURL+"/metrics", metricsAuth)
		if st != http.StatusOK {
			t.Fatalf("GET /metrics = %d", st)
		}
		v := metricValue(string(body), series)
		if v < 0 {
			v = 0
		}
		return v
	}
	settle := func() float64 {
		t.Helper()
		last := depth()
		for i := 0; i < 20; i++ {
			time.Sleep(100 * time.Millisecond)
			v := depth()
			if v == last {
				return v
			}
			last = v
		}
		return last
	}
	probe := func(id string) float64 {
		before := settle()
		for i := 0; i < 10; i++ {
			if st, _ := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id="+id, nil); st != http.StatusNotFound {
				t.Fatalf("load %s = %d, want 404", id, st)
			}
		}
		return settle() - before
	}
	hidden := probe("secret")
	missing := probe("does-not-exist")
	if hidden != missing || hidden == 0 {
		t.Errorf("%s moved by %v for 10 hidden-ID loads and by %v for 10 missing-ID loads", series, hidden, missing)
	}
}

// Spec: §13.8 (Protecting /metrics) — a configuration that declares a proxy
// in front of the registry withholds /metrics without a token even on a
// loopback bind, because the proxy forwards the path to every client it
// admits: trusted-headers, external, and a set proxy secret.
func TestMetrics_WithheldBehindDeclaredProxy(t *testing.T) {
	t.Parallel()
	for name, env := range map[string][]string{
		"trusted-headers": nil,
		"proxy secret":    {"PODIUM_TRUSTED_PROXY_SECRET=" + metricsTestToken},
	} {
		srv, _ := gwTrustedHeadersRegistry(t, env...)
		if st, body := gwHeaderGet(t, srv.BaseURL+"/metrics", nil); st != http.StatusNotFound {
			t.Errorf("%s: GET /metrics = %d, want 404\n%s", name, st, body)
		}
		if !strings.Contains(srv.log(), "/metrics withheld") {
			t.Errorf("%s: the start log does not say /metrics is withheld:\n%s", name, srv.log())
		}
	}
	reg := writeRegistry(t, map[string]string{"seed/ARTIFACT.md": agentArtifact("seed")})
	ext := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_IDENTITY_PROVIDER=external"},
		"serve", "--standalone", "--layer-path", reg)
	if st, _ := gwHeaderGet(t, ext.BaseURL+"/metrics", nil); st != http.StatusNotFound {
		t.Errorf("external: GET /metrics = %d, want 404", st)
	}
}

// Spec: §13.8 (Protecting /metrics) — a token shorter than 32 characters, a
// token holding whitespace, a PODIUM_METRICS_ADDR that is not a host:port
// address, and a non-loopback PODIUM_METRICS_ADDR without a token refuse the
// start with config.invalid.
func TestMetrics_InvalidSettingsRefuseStart(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"short token":      "PODIUM_METRICS_TOKEN=short",
		"token with space": "PODIUM_METRICS_TOKEN=metrics scrape token 0123456789abcdef",
		"address no port":  "PODIUM_METRICS_ADDR=127.0.0.1",
		"open address":     "PODIUM_METRICS_ADDR=0.0.0.0:0",
	}
	for name, kv := range cases {
		out, code := ipvServe(t, []string{"HOME=" + t.TempDir(), kv}, "--bind", "127.0.0.1:0")
		if code == 0 || !strings.Contains(out, "config.invalid") {
			t.Errorf("%s: exit %d, want a config.invalid refusal\n%s", name, code, out)
		}
	}
}
