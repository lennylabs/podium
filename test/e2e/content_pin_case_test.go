package e2e

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

// Spec: §4.7.6, §6.5 (Resolution cache), §7.6.2 — a content pin resolves
// whatever the case of its digits: an uppercase pin loads the version the
// lowercase pin loads through GET /v1/load_artifact, through the version_pins
// of a bulk load, and through podium-mcp, whose resolution cache answers an
// offline-only load of the uppercase pin from the entry a lowercase load
// wrote.
func TestContentPin_UppercaseDigitsResolve(t *testing.T) {
	t.Parallel()
	const id = "finance/pay"
	srv := startServer(t, writeRegistry(t, map[string]string{id + "/ARTIFACT.md": agentArtifact("Pay an invoice")}))
	var latest struct {
		Version     string `json:"version"`
		ContentHash string `json:"content_hash"`
	}
	getJSON(t, srv.BaseURL+"/v1/load_artifact?id="+id, &latest)
	lower := latest.ContentHash
	upper := "sha256:" + strings.ToUpper(strings.TrimPrefix(lower, "sha256:"))
	if lower == upper || latest.Version != "1.0.0" {
		t.Fatalf("latest load = %+v", latest)
	}

	for _, pin := range []string{lower, upper} {
		var got struct {
			Version     string `json:"version"`
			ContentHash string `json:"content_hash"`
		}
		getJSON(t, srv.BaseURL+"/v1/load_artifact?id="+id+"&version="+url.QueryEscape(pin), &got)
		if got.Version != "1.0.0" || got.ContentHash != lower {
			t.Errorf("load at %s = %+v", pin, got)
		}
	}
	status, body := postJSON(t, srv.BaseURL+"/v1/artifacts:batchLoad", map[string]any{
		"ids": []string{id}, "version_pins": map[string]string{id: upper},
	})
	var entries []struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(body, &entries); err != nil || status != 200 || len(entries) != 1 ||
		entries[0].Status != "ok" || entries[0].Version != "1.0.0" {
		t.Fatalf("bulk load with an uppercase version pin: status %d, body %s", status, body)
	}

	// Each env names a cache of its own, so the offline-only load below
	// reads the entry the lowercase load wrote and no other.
	load := func(env []string, pin string, extra ...string) map[string]any {
		t.Helper()
		res := mcpExec(t, append(append([]string{"PODIUM_HARNESS=none", "PODIUM_MATERIALIZE_ROOT=" + t.TempDir()}, env...), extra...),
			toolCall(1, "load_artifact", map[string]any{"id": id, "version": pin}))
		return rpcResult(t, res.Stdout, 1)
	}
	if got := load(mcpServerEnv(t, srv.BaseURL), upper); got["error"] != nil || got["version"] != "1.0.0" {
		t.Fatalf("podium-mcp load at the uppercase pin = %v", got)
	}
	cached := mcpServerEnv(t, srv.BaseURL)
	if got := load(cached, lower); got["error"] != nil || got["version"] != "1.0.0" {
		t.Fatalf("podium-mcp load at the lowercase pin = %v", got)
	}
	stopProc(srv.cmd)
	if got := load(cached, upper, "PODIUM_CACHE_MODE=offline-only"); got["error"] != nil || got["version"] != "1.0.0" {
		t.Fatalf("offline-only podium-mcp load at the uppercase pin = %v", got)
	}
}
