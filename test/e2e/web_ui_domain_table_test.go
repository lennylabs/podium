package e2e

import (
	"encoding/json"
	"strings"
	"testing"
)

// domainListingFields are the members of the domain listing the domain table
// reads.
var domainListingFields = []string{
	"include_subdomains", "direct_count", "subtree_count", "matched", "artifacts", "next_cursor",
	"domain", "folded_from", "featured", "attestation_outcome",
}

// Spec: §13.10 (Domain browser), §7.3.6 (Domain listing) — the running binary
// serves the domain listing to the web UI's anonymous reader: the direct set,
// the subtree set without the artifact under an unlisted folder, the counts
// the segmented control states, a domain.not_found answer for the unlisted
// folder, and a refusal of a parameter outside its values. The served bundle
// reads the listing from that path, sends the parameters under the names the
// binary reads, and reads the members under the names it serves, because a
// name the binary does not serve renders as an empty table.
func TestWebUI_DomainTableReadsTheDomainListing(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"fin/pay/ARTIFACT.md":           smallteamLowArtifact("pay an approved vendor invoice"),
		"fin/ap/match/ARTIFACT.md":      smallteamLowArtifact("match a purchase order to an invoice"),
		"fin/ap/void/ARTIFACT.md":       smallteamLowArtifact("void a scheduled payment"),
		"fin/hidden/secret/ARTIFACT.md": smallteamLowArtifact("an artifact under an unlisted folder"),
		"fin/hidden/DOMAIN.md":          "---\nunlisted: true\n---\n",
		"fin/DOMAIN.md":                 "---\ndescription: Finance.\ndiscovery:\n  featured:\n    - fin/pay\n---\n",
	})
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_WEB_UI=true"},
		"serve", "--standalone", "--web-ui", "--layer-path", reg)

	type listing struct {
		DirectCount  int `json:"direct_count"`
		SubtreeCount int `json:"subtree_count"`
		Matched      int `json:"matched"`
		Artifacts    []struct {
			ID       string `json:"id"`
			Domain   string `json:"domain"`
			Featured bool   `json:"featured"`
		} `json:"artifacts"`
		NextCursor *string `json:"next_cursor"`
	}
	read := func(query string) listing {
		t.Helper()
		st, body := getRaw(t, srv.BaseURL+"/v1/domain_artifacts?"+query)
		if st != 200 {
			t.Fatalf("GET /v1/domain_artifacts?%s = %d\nbody: %s\nlog:\n%s", query, st, body, srv.log())
		}
		var l listing
		if err := json.Unmarshal(body, &l); err != nil {
			t.Fatalf("decode the listing: %v (%s)", err, body)
		}
		return l
	}
	direct := read("path=fin&limit=25")
	if direct.DirectCount != 1 || direct.SubtreeCount != 3 || len(direct.Artifacts) != 1 || direct.Artifacts[0].ID != "fin/pay" || !direct.Artifacts[0].Featured {
		t.Errorf("direct set of fin = %+v, want fin/pay featured, counts 1 and 3", direct)
	}
	sub := read("path=fin&include_subdomains=true&limit=2&sort=domain&order=desc")
	if sub.Matched != 3 || len(sub.Artifacts) != 2 || sub.Artifacts[0].Domain != "fin/ap" || sub.NextCursor == nil {
		t.Errorf("first page of the subtree set = %+v, want two fin/ap rows of three and a cursor", sub)
	}
	for _, a := range sub.Artifacts {
		if strings.HasPrefix(a.ID, "fin/hidden/") {
			t.Errorf("the subtree set lists %s, which sits under an unlisted folder", a.ID)
		}
	}

	if st, body := getRaw(t, srv.BaseURL+"/v1/domain_artifacts?path=fin/hidden"); st != 404 || !strings.Contains(string(body), "domain.not_found") {
		t.Errorf("unlisted folder = %d %s, want 404 domain.not_found", st, body)
	}
	if st, body := getRaw(t, srv.BaseURL+"/v1/domain_artifacts?path=fin&include_subdomains=yes"); st != 400 || !strings.Contains(string(body), "registry.invalid_argument") {
		t.Errorf("include_subdomains=yes = %d %s, want 400 registry.invalid_argument", st, body)
	}

	st, index := getRaw(t, srv.BaseURL+"/app/")
	if st != 200 {
		t.Fatalf("GET /app/ status = %d, want 200\nlog:\n%s", st, srv.log())
	}
	scripts := strings.Join(bundleScripts(t, srv, string(index)), "\n")
	if !strings.Contains(scripts, `"/v1/domain_artifacts"`) {
		t.Errorf("the served bundle does not read /v1/domain_artifacts")
	}
	for _, param := range []string{"include_subdomains", "query", "sort", "order", "limit", "cursor"} {
		if !strings.Contains(scripts, param) {
			t.Errorf("the served bundle sends no %q listing parameter", param)
		}
	}
	for _, field := range domainListingFields {
		if !strings.Contains(scripts, `"`+field+`"`) && !strings.Contains(scripts, "."+field) && !strings.Contains(scripts, field+":") {
			t.Errorf("the served bundle references no %q listing member", field)
		}
	}
}
