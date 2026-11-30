package e2e

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// cacheControlOf issues method against u with the given request headers and
// returns the status and the response's Cache-Control header.
func cacheControlOf(t *testing.T, method, u string, hdr map[string]string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, u, err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("Cache-Control")
}

// Spec: §7.2 (Response caching), §13.12 — the visibility-checked /objects
// route and the visibility-filtered control-plane responses of the booted
// registry carry the private directive, so a CDN or proxy in front of the
// registry cannot serve the bytes or the JSON one caller received to a caller
// the registry refuses. The layer routes the boot mux mounts outside the
// meta-tool handler are covered as well.
func TestResponseCaching_IdentityDependentResponsesArePrivate(t *testing.T) {
	t.Parallel()
	srv, engRoot := gwTrustedHeadersRegistry(t, "PODIUM_BOOTSTRAP_ADMINS=carol@acme.com")
	dir := filepath.Join(engRoot, "bigplan")
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ARTIFACT.md"), []byte(agentArtifact("big plan")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "data", "plan.bin"), []byte(strings.Repeat("S", 300*1024)), 0o644); err != nil {
		t.Fatal(err)
	}
	carol := http.Header{}
	carol.Set("X-Podium-User-Sub", "carol@acme.com")
	if st, body := apiDoAs(t, http.MethodPost, srv.BaseURL+"/v1/layers/reingest?id=eng-layer", carol, nil); st != 200 {
		t.Fatalf("reingest = %d %s", st, body)
	}

	alice := map[string]string{"X-Podium-User-Sub": "alice@acme.com", "X-Podium-User-Groups": "engineering"}
	bob := map[string]string{"X-Podium-User-Sub": "bob@acme.com"}
	st, body := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id=bigplan", alice)
	if st != 200 {
		t.Fatalf("alice load = %d %s", st, body)
	}
	var resp struct {
		LargeResources map[string]struct {
			URL string `json:"presigned_url"`
		} `json:"large_resources"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	objURL := resp.LargeResources["data/plan.bin"].URL
	if !strings.Contains(objURL, "/objects/") {
		t.Fatalf("large resource URL %q is not the /objects route: %s", objURL, body)
	}

	// Spec: §7.2 (Response caching) — the object's entity tag names its
	// content hash, and a revalidation is answered 304 only after the
	// visibility check, so bob's copy of alice's tag earns him a 404.
	objETag := `"sha256:` + objURL[strings.LastIndex(objURL, "/")+1:] + `"`
	withTag := func(h map[string]string) map[string]string {
		out := map[string]string{"If-None-Match": objETag}
		for k, v := range h {
			out[k] = v
		}
		return out
	}
	checks := []struct {
		name, method, url string
		hdr               map[string]string
		status            int
		want              string
	}{
		{"alice GET object", http.MethodGet, objURL, alice, 200, "private, no-cache"},
		{"alice HEAD object", http.MethodHead, objURL, alice, 200, "private, no-cache"},
		{"alice revalidates object", http.MethodGet, objURL, withTag(alice), 304, "private, no-cache"},
		{"bob GET object", http.MethodGet, objURL, bob, 404, "private, no-cache"},
		{"bob revalidates object", http.MethodGet, objURL, withTag(bob), 404, "private, no-cache"},
		{"alice load_artifact", http.MethodGet, srv.BaseURL + "/v1/load_artifact?id=bigplan", alice, 200, "private, no-cache"},
		{"bob load_artifact", http.MethodGet, srv.BaseURL + "/v1/load_artifact?id=bigplan", bob, 404, "private, no-cache"},
		{"alice search", http.MethodGet, srv.BaseURL + "/v1/search_artifacts?query=plan", alice, 200, "private, no-cache"},
		{"bob layer list", http.MethodGet, srv.BaseURL + "/v1/layers", bob, 200, "private, no-cache"},
		{"healthz", http.MethodGet, srv.BaseURL + "/healthz", nil, 200, ""},
	}
	for _, c := range checks {
		st, cc := cacheControlOf(t, c.method, c.url, c.hdr)
		if st != c.status {
			t.Errorf("%s = %d, want %d", c.name, st, c.status)
		}
		if cc != c.want {
			t.Errorf("%s Cache-Control = %q, want %q", c.name, cc, c.want)
		}
	}
}
