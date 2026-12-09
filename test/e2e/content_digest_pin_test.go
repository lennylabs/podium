package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Spec: §4.7.6, §4.7.11 (Request binding), §7.6.2 — through the binaries, a
// sha384: content pin in either case loads the version whose content digest
// it names through GET /v1/load_artifact, through the version_pins of a bulk
// load, and through podium-mcp, whose request binding compares the served
// content digest; a digest no version carries is not found.
func TestContentDigestPin_ResolvesThroughTheBinaries(t *testing.T) {
	t.Parallel()
	const id = "finance/pay"
	srv := startServer(t, writeRegistry(t, map[string]string{id + "/ARTIFACT.md": agentArtifact("Pay an invoice")}))
	req, err := http.NewRequest(http.MethodGet, srv.BaseURL+"/v1/load_artifact?id="+id, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Podium-Delivery-Record", "4")
	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	var latest struct {
		Version       string `json:"version"`
		ContentDigest string `json:"content_digest"`
	}
	if err := json.Unmarshal(body, &latest); err != nil || len(latest.ContentDigest) != len("sha384:")+96 {
		t.Fatalf("latest load = %s (%v)", body, err)
	}
	lower := latest.ContentDigest
	upper := "sha384:" + strings.ToUpper(strings.TrimPrefix(lower, "sha384:"))
	for _, pin := range []string{lower, upper} {
		var got struct {
			Version string `json:"version"`
		}
		getJSON(t, srv.BaseURL+"/v1/load_artifact?id="+id+"&version="+url.QueryEscape(pin), &got)
		if got.Version != "1.0.0" {
			t.Errorf("load at %s = %+v", pin[:12], got)
		}
	}
	missing := "sha384:" + strings.Repeat("e", 96)
	if st, _ := getRaw(t, srv.BaseURL+"/v1/load_artifact?id="+id+"&version="+url.QueryEscape(missing)); st != http.StatusNotFound {
		t.Errorf("load at a digest no version carries = HTTP %d, want 404", st)
	}
	status, batch := postJSON(t, srv.BaseURL+"/v1/artifacts:batchLoad", map[string]any{
		"ids": []string{id}, "version_pins": map[string]string{id: upper}, "delivery_record": 4,
	})
	var entries []struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(batch, &entries); err != nil || status != 200 || len(entries) != 1 ||
		entries[0].Status != "ok" || entries[0].Version != "1.0.0" {
		t.Fatalf("bulk load with a sha384: version pin: status %d, body %s", status, batch)
	}

	load := func(pin string) map[string]any {
		t.Helper()
		res := mcpExec(t, append([]string{"PODIUM_HARNESS=none", "PODIUM_MATERIALIZE_ROOT=" + t.TempDir()}, mcpServerEnv(t, srv.BaseURL)...),
			toolCall(1, "load_artifact", map[string]any{"id": id, "version": pin}))
		return rpcResult(t, res.Stdout, 1)
	}
	if got := load(upper); got["error"] != nil || got["version"] != "1.0.0" {
		t.Fatalf("podium-mcp load at the sha384: pin = %v", got)
	}
	if got := load(missing); got["error"] == nil {
		t.Errorf("podium-mcp load at a digest no version carries = %v, want an error", got)
	}
}
