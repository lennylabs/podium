package e2e

// End-to-end coverage of the version list read the artifact viewer's version
// combobox makes, against the running binary. The served bundle reads the
// version list from the path, under the parameter and member names, that the
// binary answers.

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// versionListFields are the members of the version list the combobox reads.
var versionListFields = []string{"latest", "version_count", "versions", "next_cursor", "ingested_at", "deprecated"}

// Spec: §13.10 (Artifact viewer), §7.3.6 (Version list) — through the podium
// binary serving the web UI: the version list of a layer's copy holds its
// versions newest first, names the latest one, narrows by query, pages with
// the cursor, refuses an id that holds @, and answers a layer that does not
// exist with registry.not_found; and the served bundle reads the path and
// sends and reads the names the binary uses.
func TestWebUI_ServedBundleReadsTheVersionList(t *testing.T) {
	t.Parallel()
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_WEB_UI=true"}, "serve", "--standalone", "--web-ui")
	const id = "finance/ap/pay-invoice"
	org := newRepublishLayer(t, srv, "org-defaults")
	org.publishVersion(t, versionSpec{ID: id, Version: "1.0.0", Description: "Pay an approved vendor invoice from the queue."})
	org.publishVersion(t, versionSpec{ID: id, Version: "1.1.0", Description: "Pay an approved vendor invoice from the payables queue."})

	type list struct {
		Layer        string `json:"layer"`
		Latest       string `json:"latest"`
		VersionCount int    `json:"version_count"`
		Versions     []struct {
			Version    string `json:"version"`
			IngestedAt string `json:"ingested_at"`
		} `json:"versions"`
		NextCursor *string `json:"next_cursor"`
	}
	get := func(q url.Values) (lwE2EResponse, list) {
		t.Helper()
		r := lwE2EDo(t, http.MethodGet, srv.BaseURL+"/v1/artifact_versions?"+q.Encode(), srv.adminToken, nil)
		var out list
		if r.status == http.StatusOK {
			if err := json.Unmarshal(r.body, &out); err != nil {
				t.Fatalf("decode %s: %v", r.body, err)
			}
		}
		return r, out
	}
	versions := func(l list) string {
		var out []string
		for _, v := range l.Versions {
			out = append(out, v.Version)
		}
		return strings.Join(out, ",")
	}

	r, bare := get(url.Values{"id": {id}})
	if r.status != http.StatusOK || bare.Layer != "org-defaults" || bare.Latest != "1.1.0" || bare.VersionCount != 2 ||
		versions(bare) != "1.1.0,1.0.0" || bare.NextCursor != nil || bare.Versions[0].IngestedAt == "" {
		t.Fatalf("version list = %d %s, want 1.1.0 then 1.0.0 from org-defaults with latest 1.1.0", r.status, r.body)
	}
	wire := string(r.body)
	for _, field := range versionListFields[:5] {
		if !strings.Contains(wire, `"`+field+`"`) {
			t.Errorf("the version list carries no %q member\nbody: %s", field, wire)
		}
	}
	if r, l := get(url.Values{"id": {id}, "layer": {"org-defaults"}, "query": {"1.0."}}); r.status != http.StatusOK ||
		versions(l) != "1.0.0" || l.VersionCount != 1 || l.Latest != "1.1.0" {
		t.Errorf("filtered list of the named layer = %d %s, want 1.0.0 alone with latest 1.1.0", r.status, r.body)
	}
	r, first := get(url.Values{"id": {id}, "limit": {"1"}})
	if r.status != http.StatusOK || versions(first) != "1.1.0" || first.NextCursor == nil {
		t.Fatalf("first page of one = %d %s, want 1.1.0 and a cursor", r.status, r.body)
	}
	if r, next := get(url.Values{"id": {id}, "limit": {"1"}, "cursor": {*first.NextCursor}}); r.status != http.StatusOK ||
		versions(next) != "1.0.0" || next.NextCursor != nil {
		t.Errorf("second page = %d %s, want 1.0.0 and no cursor", r.status, r.body)
	}
	if r, _ := get(url.Values{"id": {id + "@1.0.0"}}); r.status != http.StatusBadRequest || !strings.Contains(string(r.body), "registry.invalid_argument") {
		t.Errorf("an id holding @ = %d %s, want registry.invalid_argument", r.status, r.body)
	}
	if r, _ := get(url.Values{"id": {id}, "layer": {"no-such-layer"}}); r.status != http.StatusNotFound || !strings.Contains(string(r.body), "registry.not_found") {
		t.Errorf("a layer that does not exist = %d %s, want registry.not_found", r.status, r.body)
	}

	st, index := getRaw(t, srv.BaseURL+"/app/")
	if st != http.StatusOK {
		t.Fatalf("GET /app/ status = %d, want 200\nlog:\n%s", st, srv.log())
	}
	scripts := strings.Join(bundleScripts(t, srv, string(index)), "\n")
	if !strings.Contains(scripts, `"/v1/artifact_versions"`) {
		t.Errorf("the served bundle does not read /v1/artifact_versions")
	}
	for _, field := range append(versionListFields, "cursor", "query") {
		if !strings.Contains(scripts, `"`+field+`"`) && !strings.Contains(scripts, "."+field) && !strings.Contains(scripts, field+":") {
			t.Errorf("the served bundle references no %q version list name; the combobox reads or sends it under some other name", field)
		}
	}
}
