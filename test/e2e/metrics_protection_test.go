package e2e

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// metricsTestToken is a PODIUM_METRICS_TOKEN that meets the 32-character rule.
const metricsTestToken = "metrics-scrape-token-0123456789abcdef"

var deniedCounterRE = regexp.MustCompile(`(?m)^podium_visibility_denied_total ([0-9.e+]+)$`)

// deniedCounter scrapes url (a /metrics URL) with no credential and returns
// podium_visibility_denied_total.
func deniedCounter(t *testing.T, url string) float64 {
	t.Helper()
	st, body := gwHeaderGet(t, url, nil)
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
	srv := gwTrustedHeadersServer(t, "", "")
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

// Spec: §13.8 (Protecting /metrics) — a token shorter than 32 characters, a
// token holding whitespace, and a PODIUM_METRICS_ADDR that is not a host:port
// address refuse the start with config.invalid.
func TestMetrics_InvalidSettingsRefuseStart(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"short token":      "PODIUM_METRICS_TOKEN=short",
		"token with space": "PODIUM_METRICS_TOKEN=metrics scrape token 0123456789abcdef",
		"address no port":  "PODIUM_METRICS_ADDR=127.0.0.1",
	}
	for name, kv := range cases {
		out, code := ipvServe(t, []string{"HOME=" + t.TempDir(), kv}, "--bind", "127.0.0.1:0")
		if code == 0 || !strings.Contains(out, "config.invalid") {
			t.Errorf("%s: exit %d, want a config.invalid refusal\n%s", name, code, out)
		}
	}
}
