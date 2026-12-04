package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
)

// domainListingServer serves a registry with fin/ap/pay, fin/ap/refund, and
// fin/close/run in one public layer, with the given options.
func domainListingServer(t *testing.T, opts ...server.Option) *httptest.Server {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "default"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"fin/ap/pay", "fin/ap/refund", "fin/close/run"} {
		if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "default", ArtifactID: id, Version: "1.0.0",
			ContentHash: "sha256:" + id, Type: "skill", Description: "about " + id, Layer: "L"}); err != nil {
			t.Fatal(err)
		}
	}
	reg := core.New(st, "default", []layer.Layer{{ID: "L", Precedence: 1, Visibility: layer.Visibility{Public: true}}})
	ts := httptest.NewServer(server.New(reg, opts...).Handler())
	t.Cleanup(ts.Close)
	return ts
}

func listingGet(t *testing.T, ts *httptest.Server, method, path string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	var compact bytes.Buffer
	if json.Compact(&compact, body) == nil {
		return resp, compact.String()
	}
	return resp, string(body)
}

// Spec: §7.3.6 (Domain listing) — GET /v1/domain_artifacts answers
// {path, include_subdomains, direct_count, subtree_count, matched, artifacts,
// next_cursor}, with next_cursor null on the last page and a cursor that reads
// the next one.
func TestDomainListingHTTP_Response(t *testing.T) {
	t.Parallel()
	ts := domainListingServer(t)
	resp, body := listingGet(t, ts, http.MethodGet, "/v1/domain_artifacts?path=fin&include_subdomains=true&limit=2&sort=id&order=desc")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"path", "include_subdomains", "direct_count", "subtree_count", "matched", "artifacts", "next_cursor"} {
		if _, ok := got[key]; !ok {
			t.Errorf("response lacks %s: %s", key, body)
		}
	}
	var page struct {
		Path              string `json:"path"`
		IncludeSubdomains bool   `json:"include_subdomains"`
		DirectCount       int    `json:"direct_count"`
		SubtreeCount      int    `json:"subtree_count"`
		Matched           int    `json:"matched"`
		Artifacts         []struct {
			ID     string `json:"id"`
			Domain string `json:"domain"`
		} `json:"artifacts"`
		NextCursor *string `json:"next_cursor"`
	}
	_ = json.Unmarshal([]byte(body), &page)
	if page.Path != "fin" || !page.IncludeSubdomains || page.DirectCount != 0 || page.SubtreeCount != 3 || page.Matched != 3 ||
		len(page.Artifacts) != 2 || page.Artifacts[0].ID != "fin/close/run" || page.Artifacts[0].Domain != "fin/close" || page.NextCursor == nil {
		t.Fatalf("first page = %s", body)
	}
	_, body = listingGet(t, ts, http.MethodGet, "/v1/domain_artifacts?path=fin&include_subdomains=true&limit=2&sort=id&order=desc&cursor="+*page.NextCursor)
	if !strings.Contains(body, `"id":"fin/ap/pay"`) || !strings.Contains(body, `"next_cursor":null`) {
		t.Errorf("second page = %s, want fin/ap/pay and a null next_cursor", body)
	}
	_, body = listingGet(t, ts, http.MethodGet, "/v1/domain_artifacts?path=fin")
	if !strings.Contains(body, `"artifacts":[]`) || !strings.Contains(body, `"include_subdomains":false`) {
		t.Errorf("direct set of fin = %s, want an empty artifacts array", body)
	}
}

// Spec: §7.3.6 (Domain listing), §6.10 — a parameter outside its values is
// refused with 400 registry.invalid_argument, on a path that exists and on one
// that does not, and a path that resolves to no domain receives the 404
// domain.not_found envelope that load_domain gives it.
func TestDomainListingHTTP_Refusals(t *testing.T) {
	t.Parallel()
	ts := domainListingServer(t)
	for _, path := range []string{"fin", "nope"} {
		for _, params := range []string{
			"include_subdomains=yes", "include_subdomains=TRUE", "limit=0", "limit=abc", "limit=201",
			"sort=name", "order=up", "cursor=@@", "query=" + strings.Repeat("a", 201),
		} {
			resp, body := listingGet(t, ts, http.MethodGet, "/v1/domain_artifacts?path="+path+"&"+params)
			if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, `"registry.invalid_argument"`) {
				t.Errorf("%s on %s: %d %s, want 400 registry.invalid_argument", params, path, resp.StatusCode, body)
			}
		}
	}
	resp, body := listingGet(t, ts, http.MethodGet, "/v1/domain_artifacts?path=fin/nope")
	_, loadBody := listingGet(t, ts, http.MethodGet, "/v1/load_domain?path=fin/nope")
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, `"domain.not_found"`) {
		t.Errorf("unknown path: %d %s, want 404 domain.not_found", resp.StatusCode, body)
	}
	if code(t, body) != code(t, loadBody) {
		t.Errorf("listing envelope %s differs from load_domain's %s", body, loadBody)
	}
	if resp, _ := listingGet(t, ts, http.MethodPost, "/v1/domain_artifacts?path=fin"); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d, want 405", resp.StatusCode)
	}
}

// code returns the code and message of an error envelope.
func code(t *testing.T, body string) string {
	t.Helper()
	var env struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(body), &env); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return env.Code + ": " + env.Message
}

// Spec: §7.3.6 (Domain listing), §13.2.1, §4.7.8 — a read-only registry serves
// the listing, and the listing takes nothing from the search budget: with a
// budget of one search per second, any number of listings leave the search
// that follows them admitted.
func TestDomainListingHTTP_ReadOnlyAndNoQuota(t *testing.T) {
	t.Parallel()
	mode := server.NewModeTracker()
	ts := domainListingServer(t, server.WithMode(mode),
		server.WithQuotaLimiter(server.NewQuotaLimiter(server.QuotaLimits{SearchQPS: 1})))
	mode.Set(server.ModeReadOnly)
	for range 5 {
		resp, body := listingGet(t, ts, http.MethodGet, "/v1/domain_artifacts?path=fin&include_subdomains=true")
		if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Podium-Read-Only") != "true" {
			t.Fatalf("read-only listing: %d %s (header %q)", resp.StatusCode, body, resp.Header.Get("X-Podium-Read-Only"))
		}
	}
	if resp, body := listingGet(t, ts, http.MethodGet, "/v1/search_artifacts?query=pay"); resp.StatusCode != http.StatusOK {
		t.Errorf("the search after the listings: %d %s, want it admitted", resp.StatusCode, body)
	}
}
