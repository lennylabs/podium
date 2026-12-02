package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
)

// listedOutcome is the attestation_outcome member the registry serves on a
// search result and a notable entry.
var listedOutcome = map[string]any{"outcome": "verified", "evaluated_at": "2026-11-20T10:05:00Z"}

// searchRegistry serves a /v1/search_artifacts response whose one result
// carries an attestation outcome.
func searchRegistry(t *testing.T) string {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"query":         "variance",
			"total_matched": 1,
			"results": []map[string]any{{"id": "registry/a", "type": "skill", "version": "1.0.0",
				"description": "variance helper", "attestation_outcome": listedOutcome}},
		})
	}))
	t.Cleanup(ts.Close)
	return ts.URL
}

// encoded returns the JSON encoding of a meta-tool result.
func encoded(t *testing.T, out any) string {
	t.Helper()
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Spec: §7.2 (Attestation outcome of a listed artifact), §5 — the search
// result the bridge returns with no workspace overlay carries no
// attestation_outcome, which belongs to the HTTP response.
func TestSearchArtifacts_StripsListedOutcomeNoOverlay(t *testing.T) {
	t.Parallel()
	srv := &mcpServer{cfg: &config{registry: searchRegistry(t)}, http: &http.Client{}}
	out := encoded(t, srv.searchArtifacts(map[string]any{"query": "variance"}))
	want := `{"query":"variance","results":[{"description":"variance helper","id":"registry/a","type":"skill","version":"1.0.0"}],"total_matched":1}`
	if out != want {
		t.Errorf("result = %s, want %s", out, want)
	}
}

// Spec: §7.2 (Attestation outcome of a listed artifact), §5 — the fused
// result of the overlay path carries no attestation_outcome either.
func TestSearchArtifacts_StripsListedOutcomeFused(t *testing.T) {
	t.Parallel()
	srv := &mcpServer{
		cfg:  &config{registry: searchRegistry(t)},
		http: &http.Client{},
		overlay: []filesystem.ArtifactRecord{{
			ID: "overlay/local-variance",
			Artifact: &manifest.Artifact{Type: manifest.TypeSkill, Name: "local-variance",
				Description: "local variance helper", Version: "0.1.0"},
		}},
	}
	body := srv.searchArtifacts(map[string]any{"query": "variance", "top_k": float64(10)}).(map[string]any)
	results, _ := body["results"].([]map[string]any)
	if len(results) != 2 {
		t.Fatalf("results = %v, want the registry hit and the overlay hit", results)
	}
	for _, r := range results {
		if _, present := r["attestation_outcome"]; present {
			t.Errorf("attestation_outcome reached the host in the fused path: %v", r)
		}
	}
}

// Spec: §7.2 (Attestation outcome of a listed artifact), §5 — a load_domain
// notable entry the bridge passes through with no overlay carries no
// attestation_outcome, and neither does one of the merged result.
func TestLoadDomain_StripsListedOutcome(t *testing.T) {
	t.Parallel()
	payload := map[string]any{
		"path":       "finance",
		"subdomains": []map[string]any{},
		"notable": []map[string]any{{"id": "finance/x", "type": "skill", "summary": "x", "source": "signal",
			"attestation_outcome": listedOutcome}},
	}
	srv := fakeRegistry(t, payload, nil)
	out := encoded(t, srv.loadDomain(map[string]any{"path": "finance"}))
	want := `{"notable":[{"id":"finance/x","source":"signal","summary":"x","type":"skill"}],"path":"finance","subdomains":[]}`
	if out != want {
		t.Errorf("no-overlay result = %s, want %s", out, want)
	}

	merged := fakeRegistry(t, payload, nil)
	merged.overlay = []filesystem.ArtifactRecord{{ID: "finance/local",
		Artifact: &manifest.Artifact{Type: manifest.TypeSkill, Name: "local", Description: "local", Version: "0.1.0"}}}
	for _, n := range decodeRaw(t, merged.loadDomain(map[string]any{"path": "finance"}))["notable"].([]any) {
		if _, present := n.(map[string]any)["attestation_outcome"]; present {
			t.Errorf("attestation_outcome reached the host in the merge path: %v", n)
		}
	}
}

// Spec: §7.2 (Attestation outcome filter), §5 — the search_artifacts
// meta-tool declares no attestation_outcome argument, so the bridge does not
// forward one a host sends to the registry.
func TestSearchArtifacts_DoesNotForwardOutcomeFilter(t *testing.T) {
	t.Parallel()
	queries := make(chan string, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries <- r.URL.RawQuery
		_ = json.NewEncoder(w).Encode(map[string]any{"query": "x", "total_matched": 0, "results": []any{}})
	}))
	t.Cleanup(ts.Close)
	srv := &mcpServer{cfg: &config{registry: ts.URL}, http: &http.Client{}}
	srv.searchArtifacts(map[string]any{"query": "x", "attestation_outcome": "verified"})
	q := <-queries
	if strings.Contains(q, "attestation_outcome") || !strings.Contains(q, "query=x") {
		t.Errorf("registry query = %q, want query=x and no attestation_outcome", q)
	}
}

// Spec: §5 — a registry body that is not an object, or that holds no list
// under the key, passes through unchanged.
func TestStripRegistryOnlyMembers_LeavesOtherBodies(t *testing.T) {
	t.Parallel()
	list := []any{"x"}
	stripRegistryOnlyMembers(list, "results")
	noList := map[string]any{"results": "none", "attestation_outcome": listedOutcome}
	stripRegistryOnlyMembers(noList, "results")
	if len(list) != 1 || len(noList) != 2 {
		t.Errorf("bodies changed: %v %v", list, noList)
	}
}

// decodeRaw returns a meta-tool result as a generic JSON object.
func decodeRaw(t *testing.T, out any) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(encoded(t, out)), &m); err != nil {
		t.Fatal(err)
	}
	return m
}
