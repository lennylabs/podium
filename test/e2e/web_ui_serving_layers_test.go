package e2e

// End-to-end coverage of the web UI's serving-layer reads against the running
// binary. Two registry layers hold one artifact ID through a restore, as in
// TestLayerResolution_E2E. The served bundle reads the members and sends the
// parameters the binary answers and accepts, and each read the artifact
// viewer makes of a layer's copy is one the binary answers.

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Spec: §13.10, §4.2 (Layer-qualified references), §4.6 (Same-ID copies),
// §7.2 (Load request), §7.3.1, §8.7 — through the podium binary serving the
// web UI: a search result and a load_domain notable entry carry the serving
// layer in `layer`; the bare load names the overridden layer in `overrides`;
// the viewer's read of the overridden layer's copy, with the raw layer ID in
// `layer`, serves that copy without `overrides`; a layer that does not exist
// is answered with registry.not_found; the overlap report takes `layer` beside
// `artifact` and the usage report `copy_layer` beside one artifact; and the
// served bundle carries the `@layer:` qualifier and the member and parameter
// names those reads use.
func TestWebUI_ServedBundleReadsTheServingLayers(t *testing.T) {
	t.Parallel()
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_WEB_UI=true"}, "serve", "--standalone", "--web-ui")
	const id = "finance/ap/pay-invoice"
	org := newRepublishLayer(t, srv, "org-defaults")
	org.publishVersion(t, versionSpec{ID: id, Version: "1.0.0", Description: "Pay an approved vendor invoice from the org layer."})
	cliWantExit(t, runPodium(t, "", srv.cliEnv(), "layer", "unregister", "--registry", srv.BaseURL, "org-defaults"), 0, "unregister org-defaults")
	team := newRepublishLayer(t, srv, "team-finance")
	team.publishVersion(t, versionSpec{ID: id, Version: "2.0.0", Description: "Pay an approved vendor invoice from the team layer."})
	cliWantExit(t, runPodium(t, "", srv.cliEnv(), "layer", "restore", "--registry", srv.BaseURL, "org-defaults"), 0, "restore org-defaults")

	get := func(path string) lwE2EResponse {
		return lwE2EDo(t, http.MethodGet, srv.BaseURL+path, srv.adminToken, nil)
	}
	var bare struct {
		Layer     string   `json:"layer"`
		Overrides []string `json:"overrides"`
	}
	r := get("/v1/load_artifact?" + url.Values{"id": {id}}.Encode())
	if err := json.Unmarshal(r.body, &bare); err != nil || r.status != http.StatusOK ||
		bare.Layer != "team-finance" || strings.Join(bare.Overrides, ",") != "org-defaults" {
		t.Fatalf("bare load = %d %s (%v), want team-finance overriding org-defaults", r.status, r.body, err)
	}
	var copyRead struct {
		Layer     string   `json:"layer"`
		Version   string   `json:"version"`
		Overrides []string `json:"overrides"`
	}
	r = get("/v1/load_artifact?" + url.Values{"id": {id}, "layer": {"org-defaults"}}.Encode())
	if err := json.Unmarshal(r.body, &copyRead); err != nil || r.status != http.StatusOK ||
		copyRead.Layer != "org-defaults" || copyRead.Version != "1.0.0" || copyRead.Overrides != nil {
		t.Errorf("load of the org-defaults copy = %d %s (%v), want 1.0.0 from org-defaults without overrides", r.status, r.body, err)
	}
	if r := get("/v1/load_artifact?" + url.Values{"id": {id}, "layer": {"no-such-layer"}}.Encode()); r.status != http.StatusNotFound ||
		!strings.Contains(string(r.body), "registry.not_found") {
		t.Errorf("load naming a missing layer = %d %s, want registry.not_found", r.status, r.body)
	}

	var search struct {
		Results []struct {
			ID    string `json:"id"`
			Layer string `json:"layer"`
		} `json:"results"`
	}
	r = get("/v1/search_artifacts?query=vendor")
	if err := json.Unmarshal(r.body, &search); err != nil || len(search.Results) != 1 || search.Results[0].Layer != "team-finance" {
		t.Errorf("search = %d %s (%v), want one result from team-finance", r.status, r.body, err)
	}
	var domain struct {
		Notable []struct {
			ID    string `json:"id"`
			Layer string `json:"layer"`
		} `json:"notable"`
	}
	r = get("/v1/load_domain?path=finance/ap")
	if err := json.Unmarshal(r.body, &domain); err != nil || len(domain.Notable) != 1 || domain.Notable[0].Layer != "team-finance" {
		t.Errorf("load_domain = %d %s (%v), want one notable entry from team-finance", r.status, r.body, err)
	}

	if r := get("/v1/overlap?" + url.Values{"artifact": {id}, "layer": {"org-defaults"}}.Encode()); r.status != http.StatusOK {
		t.Errorf("overlap of the org-defaults copy = %d %s, want 200", r.status, r.body)
	}
	st, body := postJSON(t, srv.BaseURL+"/v1/usage", json.RawMessage(
		`{"days":30,"granularity":"day","artifacts":["`+id+`"],"copy_layer":"org-defaults","limit":1}`))
	if st != http.StatusOK {
		t.Errorf("usage of the org-defaults copy = %d %s, want 200", st, body)
	}

	st, index := getRaw(t, srv.BaseURL+"/app/")
	if st != http.StatusOK {
		t.Fatalf("GET /app/ status = %d, want 200\nlog:\n%s", st, srv.log())
	}
	scripts := strings.Join(bundleScripts(t, srv, string(index)), "\n")
	for _, name := range []string{`"layer:"`, ".overrides", "copy_layer"} {
		if !strings.Contains(scripts, name) {
			t.Errorf("the served bundle references no %q; the viewer reads or sends it under some other name", name)
		}
	}
}
