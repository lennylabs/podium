package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
)

// Spec: §6.4.1 — when the workspace overlay holds a record that
// also matches the search query, the MCP server fuses it into the
// registry's response via RRF. Items unique to either stream
// still appear in the output.
func TestSearchArtifacts_FanoutRRF(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"query":         "variance",
			"total_matched": 2,
			"results": []map[string]any{
				{"id": "registry/a", "type": "skill", "version": "1.0.0", "description": "a"},
				{"id": "registry/b", "type": "skill", "version": "1.0.0", "description": "b"},
			},
		})
	}))
	t.Cleanup(ts.Close)

	srv := &mcpServer{
		cfg:  &config{registry: ts.URL},
		http: &http.Client{},
		overlay: []filesystem.ArtifactRecord{
			{
				ID: "overlay/local-variance",
				Artifact: &manifest.Artifact{
					Type:        manifest.TypeSkill,
					Name:        "local-variance",
					Description: "local variance helper for the workspace",
					Version:     "0.1.0",
				},
			},
		},
	}
	out := srv.searchArtifacts(map[string]any{"query": "variance", "top_k": float64(10)})
	body, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("got %T, want map", out)
	}
	results, _ := body["results"].([]map[string]any)
	if len(results) != 3 {
		t.Fatalf("len = %d, want 3 (2 registry + 1 overlay)", len(results))
	}
	ids := map[string]bool{}
	for _, r := range results {
		id, _ := r["id"].(string)
		ids[id] = true
	}
	for _, want := range []string{"registry/a", "registry/b", "overlay/local-variance"} {
		if !ids[want] {
			t.Errorf("missing %q in fused results: %+v", want, ids)
		}
	}
	// total_matched bumps by the local hit count so callers can
	// see overlay artifacts existed.
	if body["total_matched"].(int) != 3 {
		t.Errorf("total_matched = %v, want 3", body["total_matched"])
	}
}

// Spec: §6.4.1 — empty overlay leaves the registry response
// untouched (no fan-out, no rewrite) so deployments without an
// overlay see the same shape they did before.
func TestSearchArtifacts_NoOverlayPassthrough(t *testing.T) {
	t.Parallel()
	registryPayload := map[string]any{
		"query":         "x",
		"total_matched": 1,
		"results": []map[string]any{
			{"id": "team/a", "type": "skill"},
		},
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(registryPayload)
	}))
	t.Cleanup(ts.Close)

	srv := &mcpServer{cfg: &config{registry: ts.URL}, http: &http.Client{}}
	out := srv.searchArtifacts(map[string]any{"query": "x"})

	// The output is whatever jsonAny decoded; assert a top-level
	// total_matched of 1.
	body, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("got %T, want map", out)
	}
	if got, _ := body["total_matched"].(float64); got != 1 {
		t.Errorf("total_matched = %v, want 1 (no fanout)", body["total_matched"])
	}
}

// Spec: §6.4.1 — when a draft on the overlay is also returned by
// the registry, the fused total_matched counts it once. The pre-fix code
// summed registry.TotalMatched + len(local), so an overlapping hit inflated
// the total above the deduplicated result count.
func TestSearchArtifacts_OverlapTotalNotDoubleCounted(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// total_matched (5) exceeds the two returned results: the registry's
		// count is pre-top_k-truncation. The overlay draft shared/variance is
		// also returned by the registry.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"query":         "variance",
			"total_matched": 5,
			"results": []map[string]any{
				{"id": "shared/variance", "type": "skill", "version": "1.0.0", "description": "variance helper"},
				{"id": "registry/b", "type": "skill", "version": "1.0.0", "description": "b"},
			},
		})
	}))
	t.Cleanup(ts.Close)

	srv := &mcpServer{
		cfg:  &config{registry: ts.URL},
		http: &http.Client{},
		overlay: []filesystem.ArtifactRecord{
			{
				ID: "shared/variance",
				Artifact: &manifest.Artifact{
					Type:        manifest.TypeSkill,
					Name:        "variance",
					Description: "local variance helper for the workspace",
					Version:     "0.1.0",
				},
			},
		},
	}
	out := srv.searchArtifacts(map[string]any{"query": "variance", "top_k": float64(10)})
	body, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("got %T, want map", out)
	}
	results, _ := body["results"].([]map[string]any)
	// The overlapping artifact is merged into a single descriptor.
	if len(results) != 2 {
		t.Fatalf("len(results) = %d, want 2 (shared merged)", len(results))
	}
	// total_matched is the registry's distinct count; the overlapping
	// overlay hit adds nothing because it is already in that count.
	if got := body["total_matched"].(int); got != 5 {
		t.Errorf("total_matched = %d, want 5 (no double count); pre-fix value was 6", got)
	}
	// The merged descriptor is annotated as also living on the overlay.
	for _, r := range results {
		if r["id"] == "shared/variance" && r["overlay"] != true {
			t.Errorf("overlapping descriptor not annotated overlay=true: %+v", r)
		}
	}
}

// Spec: §5, §6.4 (Overlay layer label) — every search result the workspace
// overlay serves carries the layer `overlay`: an overlay-only hit, and a hit
// that shares its ID with a registry result, which the overlay replaces. A
// registry-only hit keeps the layer the registry names.
func TestSearchArtifacts_OverlayHitsCarryTheOverlayLayer(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"query":         "variance",
			"total_matched": 2,
			"results": []map[string]any{
				{"id": "shared/variance", "type": "skill", "version": "1.0.0", "description": "variance helper", "layer": "team"},
				{"id": "registry/b", "type": "skill", "version": "1.0.0", "description": "b variance", "layer": "team"},
			},
		})
	}))
	t.Cleanup(ts.Close)
	overlayRecord := func(id string) filesystem.ArtifactRecord {
		return filesystem.ArtifactRecord{ID: id, Artifact: &manifest.Artifact{
			Type: manifest.TypeSkill, Description: "local variance helper for the workspace", Version: "0.1.0"}}
	}
	srv := &mcpServer{
		cfg:     &config{registry: ts.URL},
		http:    &http.Client{},
		overlay: []filesystem.ArtifactRecord{overlayRecord("shared/variance"), overlayRecord("overlay/variance-draft")},
	}
	body := srv.searchArtifacts(map[string]any{"query": "variance", "top_k": float64(10)}).(map[string]any)
	layers := map[string]any{}
	for _, r := range body["results"].([]map[string]any) {
		layers[r["id"].(string)] = r["layer"]
	}
	want := map[string]any{"shared/variance": "overlay", "overlay/variance-draft": "overlay", "registry/b": "team"}
	for id, layer := range want {
		if layers[id] != layer {
			t.Errorf("%s: layer = %v, want %v (all: %v)", id, layers[id], layer, layers)
		}
	}
}

// Spec: §5, §6.4 (Collisions with registry-side artifacts, Overlay layer
// label) — a registry result whose ID the overlay holds describes the
// overlay's copy, as load_artifact does, whether or not the overlay's text
// matches the query: the overlay's type, version, description, and tags, the
// layer `overlay`, and no registry-only member. A result whose overlay copy
// fails the type filter is dropped.
func TestSearchArtifacts_OverlayCopyReplacesTheRegistryResult(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, query, overlayDesc string
	}{
		{"overlay text misses the query", "budget", "an unrelated local draft text"},
		{"overlay text matches the query", "budget", "local budget draft"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"query":         tc.query,
					"total_matched": 2,
					"results": []map[string]any{
						{"id": "shared/variance", "type": "skill", "version": "1.0.0", "description": "budget helper",
							"tags": []string{"registry"}, "layer": "team", "score": 0.9, "attestation_outcome": map[string]any{"outcome": "verified"}},
						{"id": "shared/other", "type": "skill", "version": "1.0.0", "description": "budget other", "layer": "team"},
					},
				})
			}))
			t.Cleanup(ts.Close)
			srv := &mcpServer{
				cfg:  &config{registry: ts.URL},
				http: &http.Client{},
				overlay: []filesystem.ArtifactRecord{{ID: "shared/variance", Artifact: &manifest.Artifact{
					Type: manifest.TypeSkill, Version: "9.0.0", Description: tc.overlayDesc, Tags: []string{"local"}}}},
			}
			body := srv.searchArtifacts(map[string]any{"query": tc.query, "top_k": float64(10)}).(map[string]any)
			byID := map[string]map[string]any{}
			for _, r := range body["results"].([]map[string]any) {
				byID[r["id"].(string)] = r
			}
			got := byID["shared/variance"]
			if got == nil || got["layer"] != "overlay" || got["version"] != "9.0.0" || got["description"] != tc.overlayDesc ||
				got["overlay"] != true || got["attestation_outcome"] != nil {
				t.Errorf("shared/variance = %v, want the overlay copy labelled overlay", got)
			}
			// The registry's score only ranks the result, so it stays.
			if got["score"] != 0.9 {
				t.Errorf("shared/variance score = %v, want the registry's 0.9", got["score"])
			}
			if tags, _ := got["tags"].([]string); len(tags) != 1 || tags[0] != "local" {
				t.Errorf("shared/variance tags = %v, want the overlay's", got["tags"])
			}
			if byID["shared/other"]["layer"] != "team" {
				t.Errorf("shared/other = %v, want the registry copy", byID["shared/other"])
			}
			typed := srv.searchArtifacts(map[string]any{"query": tc.query, "type": "agent", "top_k": float64(10)}).(map[string]any)
			for _, r := range typed["results"].([]map[string]any) {
				if r["id"] == "shared/variance" {
					t.Errorf("type agent kept %v, whose overlay copy is a skill", r)
				}
			}
		})
	}
}

// Spec: §5, §6.4 (Collisions with registry-side artifacts) — an overlay that
// holds only types the bridge hides still replaces the registry copy of each
// ID it holds, so a registry result sharing such an ID is dropped and
// total_matched counts it no more.
func TestSearchArtifacts_HiddenOverlayCopyDropsTheRegistryResult(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"query":         "budget",
			"total_matched": 2,
			"results": []map[string]any{
				{"id": "shared/variance", "type": "skill", "version": "1.0.0", "description": "budget helper", "layer": "team"},
				{"id": "shared/other", "type": "skill", "version": "1.0.0", "description": "budget other", "layer": "team"},
			},
		})
	}))
	t.Cleanup(ts.Close)
	srv := &mcpServer{
		cfg:  &config{registry: ts.URL},
		http: &http.Client{},
		overlay: []filesystem.ArtifactRecord{{ID: "shared/variance", Artifact: &manifest.Artifact{
			Type: manifest.TypeMCPServer, Version: "9.0.0", Description: "budget server"}}},
	}
	body := srv.searchArtifacts(map[string]any{"query": "budget", "top_k": float64(10)}).(map[string]any)
	results, _ := body["results"].([]map[string]any)
	if len(results) != 1 || results[0]["id"] != "shared/other" {
		t.Errorf("results = %v, want shared/other alone", body["results"])
	}
	if got := body["total_matched"]; got != 1 {
		t.Errorf("total_matched = %v, want 1", got)
	}
}

// Spec: §6.4.1 — an overlay-only draft (absent from the registry's
// returned results) adds exactly one to the registry's pre-truncation total.
func TestSearchArtifacts_OverlayOnlyAddsOne(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"query":         "variance",
			"total_matched": 5,
			"results": []map[string]any{
				{"id": "registry/a", "type": "skill", "version": "1.0.0", "description": "a variance note"},
			},
		})
	}))
	t.Cleanup(ts.Close)

	srv := &mcpServer{
		cfg:  &config{registry: ts.URL},
		http: &http.Client{},
		overlay: []filesystem.ArtifactRecord{
			{
				ID: "overlay/variance-draft",
				Artifact: &manifest.Artifact{
					Type:        manifest.TypeSkill,
					Name:        "variance-draft",
					Description: "draft variance helper on the workspace overlay",
					Version:     "0.1.0",
				},
			},
		},
	}
	out := srv.searchArtifacts(map[string]any{"query": "variance", "top_k": float64(10)})
	body := out.(map[string]any)
	if got := body["total_matched"].(int); got != 6 {
		t.Errorf("total_matched = %d, want 6 (registry 5 + 1 overlay-only)", got)
	}
}

// Spec: §6.4.1 — direct coverage of the count helper: registry
// total plus distinct overlay-only IDs, deduped across the local and
// semantic streams, ignoring overlap and empty IDs.
func TestFusedTotalMatched(t *testing.T) {
	t.Parallel()
	reg := []map[string]any{{"id": "r/a"}, {"id": "r/b"}}
	cases := []struct {
		name     string
		total    int
		results  []map[string]any
		locals   [][]localSearchResult
		expected int
	}{
		{"no overlay", 5, reg, nil, 5},
		{"overlay-only", 5, reg, [][]localSearchResult{{{ID: "o/x"}}}, 6},
		{"overlap not counted", 5, reg, [][]localSearchResult{{{ID: "r/a"}}}, 5},
		{"dedup across streams", 5, reg, [][]localSearchResult{{{ID: "o/x"}}, {{ID: "o/x"}}}, 6},
		{"empty id ignored", 5, reg, [][]localSearchResult{{{ID: ""}}}, 5},
		{"offline no registry", 0, nil, [][]localSearchResult{{{ID: "o/x"}, {ID: "o/y"}}}, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := fusedTotalMatched(tc.total, tc.results, tc.locals...)
			if got != tc.expected {
				t.Errorf("fusedTotalMatched = %d, want %d", got, tc.expected)
			}
		})
	}
}

// Spec: §6.4.1 — overlay records that don't match the query are
// dropped from the fused output (BM25 scores zero filter out).
func TestSearchArtifacts_OverlayMissDropped(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"query":         "variance",
			"total_matched": 1,
			"results": []map[string]any{
				{"id": "registry/a", "type": "skill"},
			},
		})
	}))
	t.Cleanup(ts.Close)

	srv := &mcpServer{
		cfg:  &config{registry: ts.URL},
		http: &http.Client{},
		overlay: []filesystem.ArtifactRecord{
			{
				ID: "overlay/unrelated",
				Artifact: &manifest.Artifact{
					Type:        manifest.TypeSkill,
					Name:        "unrelated",
					Description: "completely different topic",
				},
			},
		},
	}
	out := srv.searchArtifacts(map[string]any{"query": "variance", "top_k": float64(10)})
	body, _ := out.(map[string]any)
	results, _ := body["results"].([]map[string]any)
	for _, r := range results {
		id, _ := r["id"].(string)
		if id == "overlay/unrelated" {
			t.Errorf("overlay miss leaked into results")
		}
	}
}
