package e2e

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

// coverageReportFields are the members of the attestation coverage report
// the trust coverage page reads.
var coverageReportFields = []string{
	"totals", "layers", "layer", "artifacts", "verified", "failed", "not_evaluated", "by_type", "failed_artifacts",
}

// Spec: §13.10, §7.2, §7.3.5 (Attestation coverage) — the served bundle reads
// the coverage report from the path and under the member names the running
// binary serves, and the search's "Verified only" switch sends the outcome
// filter under the parameter name the binary reads. A member read under any
// other name yields nothing, which the page renders as an empty catalog, and
// a parameter under another name is ignored, which leaves the switch showing
// every artifact under a count that includes the unverified ones, so the
// names are compared where only the binary answers them.
func TestWebUI_ServedBundleReadsTheAttestationCoverage(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"fin/pay/ARTIFACT.md": smallteamLowArtifact("pay an approved vendor invoice from the payables queue"),
	})
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_WEB_UI=true"},
		"serve", "--standalone", "--web-ui", "--layer-path", reg)

	st, body := getRaw(t, srv.BaseURL+"/v1/attestation_coverage")
	if st != 200 {
		t.Fatalf("GET /v1/attestation_coverage = %d, want 200\nbody: %s\nlog:\n%s", st, body, srv.log())
	}
	wire := string(body)
	for _, field := range coverageReportFields {
		if !strings.Contains(wire, `"`+field+`"`) {
			t.Errorf("the coverage report carries no %q member; the coverage page reads one\nbody: %s", field, wire)
		}
	}
	var report struct {
		Totals struct {
			Artifacts    int `json:"artifacts"`
			NotEvaluated int `json:"not_evaluated"`
		} `json:"totals"`
	}
	if err := json.Unmarshal(body, &report); err != nil {
		t.Fatalf("decode the coverage report: %v (%s)", err, body)
	}
	// The layer runs under the mode none, so its artifact is counted and
	// not evaluated, and the page states it as unchecked.
	if report.Totals.Artifacts != 1 || report.Totals.NotEvaluated != 1 {
		t.Errorf("totals = %+v, want one artifact not evaluated\nbody: %s", report.Totals, body)
	}

	// The switch sends the filter, and the binary counts under it: the one
	// artifact is not verified, so the verified search matches nothing and
	// the unfiltered one matches it.
	matched := func(outcome string) int {
		t.Helper()
		q := url.Values{"query": {"invoice"}}
		if outcome != "" {
			q.Set("attestation_outcome", outcome)
		}
		st, body := getRaw(t, srv.BaseURL+"/v1/search_artifacts?"+q.Encode())
		if st != 200 {
			t.Fatalf("search with outcome %q = %d\nbody: %s", outcome, st, body)
		}
		var resp struct {
			TotalMatched int `json:"total_matched"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			t.Fatalf("decode the search: %v (%s)", err, body)
		}
		return resp.TotalMatched
	}
	if got := matched(""); got != 1 {
		t.Errorf("unfiltered search matched %d, want 1", got)
	}
	if got := matched("verified"); got != 0 {
		t.Errorf("verified search matched %d, want 0", got)
	}

	st, index := getRaw(t, srv.BaseURL+"/app/")
	if st != 200 {
		t.Fatalf("GET /app/ status = %d, want 200\nlog:\n%s", st, srv.log())
	}
	scripts := strings.Join(bundleScripts(t, srv, string(index)), "\n")
	if !strings.Contains(scripts, `"/v1/attestation_coverage"`) {
		t.Errorf("the served bundle does not read /v1/attestation_coverage")
	}
	if !strings.Contains(scripts, "attestation_outcome") {
		t.Errorf("the served bundle sends no attestation_outcome search parameter")
	}
	for _, field := range coverageReportFields {
		if !strings.Contains(scripts, `"`+field+`"`) && !strings.Contains(scripts, "."+field) && !strings.Contains(scripts, field+":") {
			t.Errorf("the served bundle references no %q coverage member; the page reads it under some other name", field)
		}
	}
}
