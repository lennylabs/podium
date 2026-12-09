package e2e

// End-to-end tests for docs/reference/http-api.md (D-http-api). Most
// tests drive the real wire surface of a standalone `podium serve`
// process; a few behaviors the standalone binary cannot expose over
// HTTP (flipping read-only mode, a short event heartbeat, large-resource
// delivery, outbound webhook fan-out) are driven in-process against the
// real pkg/registry/server handler via httptest, which is the same
// handler the binary mounts.
//
// The HTTP reference documents several routes and field names that the
// implementation registers differently (GET vs POST load_artifact,
// /v1/load_domain vs /v1/domains/{path}, the /healthz body). The layer
// bodies agree with the reference: the registry answers the §7.3.1 layer
// object under the §7.2.1 lower snake_case convention, which is what the
// reference documents. Each test asserts what the server actually emits
// and names the divergence; unimplemented surfaces are skipped with the
// blocking implementation-gap finding.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	layerwebhook "github.com/lennylabs/podium/pkg/layer/webhook"
	"github.com/lennylabs/podium/pkg/objectstore"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/webhook"
)

// ---- fixtures & helpers (api-prefixed) ---------------------------------

// apiReg stages the registry fixture the binary-driven HTTP tests share:
// a finance domain (with a DOMAIN.md projection, a versioned artifact, a
// subdomain, and a deprecated artifact) plus skill/agent/context
// artifacts under personal.
func apiReg(t testing.TB) string {
	return writeRegistry(t, map[string]string{
		"finance/DOMAIN.md":          "---\ndescription: Vendor payments and invoice reconciliation for the finance org.\nkeywords: [vendor, payments, invoice]\n---\n\nFinance domain.\n",
		"finance/run/ARTIFACT.md":    "---\ntype: agent\nversion: 1.2.0\ntags: [finance, reporting]\ndescription: Run variance analysis for month-end close across vendor payments here.\n---\n\nVariance analysis body.\n",
		"finance/ap/pay/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ntags: [finance]\ndescription: Accounts payable pay-invoice reference for vendor payments here today.\n---\n\nAP body.\n",
		"finance/old/ARTIFACT.md":    "---\ntype: agent\nversion: 1.0.0\ndeprecated: true\nreplaced_by: finance/run\ndescription: Deprecated variance helper replaced by the run-variance artifact here.\n---\n\nOld body.\n",
		"personal/greet/ARTIFACT.md": greetSkillArtifact,
		"personal/greet/SKILL.md":    greetSkillBody,
		"personal/agent/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: A coordinating agent for release orchestration used in tests here.\n---\n\nAgent body.\n",
		"personal/note/ARTIFACT.md":  agentArtifact("Personal note about reminders and tracking for later use here today."),
	})
}

// apiJSONObj decodes a JSON object body.
func apiJSONObj(t testing.TB, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("decode JSON object: %v\nbody:\n%s", err, b)
	}
	return m
}

// apiJSONArr decodes a JSON array body.
func apiJSONArr(t testing.TB, b []byte) []any {
	t.Helper()
	var a []any
	if err := json.Unmarshal(b, &a); err != nil {
		t.Fatalf("decode JSON array: %v\nbody:\n%s", err, b)
	}
	return a
}

func apiWantStatus(t testing.TB, got, want int, what string, body []byte) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: HTTP %d, want %d\nbody:\n%s", what, got, want, body)
	}
}

// apiDo issues a request with an optional JSON body and returns the
// status and body, under the shared short-timeout client. It is apiDoAs with
// no extra headers.
func apiDo(t testing.TB, method, u string, body any) (int, []byte) {
	t.Helper()
	return apiDoAs(t, method, u, nil, body)
}

// apiDoAs is apiDo with headers added to the request, which carry the
// caller's identity on a trusted-headers registry.
func apiDoAs(t testing.TB, method, u string, headers http.Header, body any) (int, []byte) {
	t.Helper()
	var r *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	} else {
		r = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, u, r)
	if err != nil {
		t.Fatalf("%s %s: %v", method, u, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, vs := range headers {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, u, err)
	}
	defer func() { _ = resp.Body.Close() }()
	out := new(bytes.Buffer)
	_, _ = out.ReadFrom(resp.Body)
	return resp.StatusCode, out.Bytes()
}

// apiInProcCore builds a minimal public-layer core registry for the
// in-process handler tests.
func apiInProcCore(t testing.TB) *core.Registry {
	t.Helper()
	st := store.NewMemory()
	if err := st.CreateTenant(context.Background(), store.Tenant{ID: "default"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	return core.New(st, "default", []layer.Layer{
		{ID: "L", Precedence: 1, Visibility: layer.Visibility{Public: true}},
	})
}

// ===== Health ======================================

// spec: §13.9 — /healthz is a liveness signal that returns {mode} and
// conveys liveness through the 200 status; it carries no readiness
// boolean. The http-api.md doc shows {status:"ok",
// mode:"standalone", read_only:false}, recorded as a doc/impl gap.
func TestHTTPAPI_Healthz(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := getRaw(t, srv.BaseURL+"/healthz")
	apiWantStatus(t, st, 200, "/healthz", body)
	m := apiJSONObj(t, body)
	if m["mode"] != "ready" {
		t.Fatalf("/healthz mode=%v, want \"ready\" (doc says \"standalone\"/\"ok\" — divergence)", m["mode"])
	}
	if _, present := m["ready"]; present {
		t.Fatalf("/healthz carries undocumented `ready` field: %s", body)
	}
	t.Log("doc/impl gap: /healthz returns {mode:\"ready\"}; the doc documents {status:\"ok\", mode:\"standalone\", read_only:false}")
}

// spec: http-api.md § Health and § Read-only mode. Flipping mode needs
// in-process access (no HTTP route exposes it on the binary).
func TestHTTPAPI_HealthzReadOnly(t *testing.T) {
	mode := server.NewModeTracker()
	mode.Set(server.ModeReadOnly)
	srv := server.New(apiInProcCore(t), server.WithMode(mode))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	resp, err := httpClient.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	apiWantStatus(t, resp.StatusCode, 200, "/healthz read-only", nil)
	if resp.Header.Get("X-Podium-Read-Only") != "true" {
		t.Fatalf("missing X-Podium-Read-Only: true header")
	}
	if resp.Header.Get("X-Podium-Read-Only-Lag-Seconds") == "" {
		t.Fatalf("missing X-Podium-Read-Only-Lag-Seconds header")
	}
	body := new(bytes.Buffer)
	_, _ = body.ReadFrom(resp.Body)
	if apiJSONObj(t, body.Bytes())["mode"] != "read_only" {
		t.Fatalf("read-only /healthz mode != read_only: %s", body)
	}
}

// spec: §13.9 — /readyz reports ready / read_only / degraded / not_ready.
// A healthy standalone deployment reports ready→200. The degraded branch
// is exercised through the binary in readiness_degraded_test.go, and the
// not_ready→503 branch by the server unit tests, which inject a failing
// metadata-store probe.
func TestHTTPAPI_Readyz(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := getRaw(t, srv.BaseURL+"/readyz")
	apiWantStatus(t, st, 200, "/readyz", body)
	if apiJSONObj(t, body)["mode"] != "ready" {
		t.Fatalf("/readyz mode != ready: %s", body)
	}
}

// ===== Discovery / load_domain =====================

// spec: http-api.md § Discovery / load_domain (root). The server mounts
// /v1/load_domain?path=, not /v1/domains/{path}.
func TestHTTPAPI_LoadDomainRoot(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := getRaw(t, srv.BaseURL+"/v1/load_domain")
	apiWantStatus(t, st, 200, "/v1/load_domain", body)
	m := apiJSONObj(t, body)
	for _, k := range []string{"path", "subdomains", "notable"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("load_domain missing %q: %v", k, m)
		}
	}
	subs := m["subdomains"].([]any)
	if len(subs) == 0 {
		t.Fatalf("root load_domain returned no subdomains")
	}
	if _, ok := m["note"]; ok {
		t.Fatalf("note must be absent when no reduction occurred")
	}
}

// spec: http-api.md § Discovery / load_domain (path).
func TestHTTPAPI_LoadDomainPath(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := getRaw(t, srv.BaseURL+"/v1/load_domain?path=finance&session_id=abc")
	apiWantStatus(t, st, 200, "/v1/load_domain?path=finance", body)
	m := apiJSONObj(t, body)
	if m["path"] != "finance" {
		t.Fatalf("path=%v, want finance", m["path"])
	}
	found := false
	for _, s := range m["subdomains"].([]any) {
		if sd, ok := s.(map[string]any); ok && sd["path"] == "finance/ap" && sd["name"] == "ap" {
			found = true
		}
	}
	if !found {
		t.Fatalf("finance subdomains missing finance/ap: %v", m["subdomains"])
	}
}

// spec: http-api.md § load_domain; error-codes.md § domain.not_found.
func TestHTTPAPI_LoadDomainNotFound(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := getRaw(t, srv.BaseURL+"/v1/load_domain?path=does-not-exist")
	apiWantStatus(t, st, 404, "load_domain unknown", body)
	m := apiJSONObj(t, body)
	if m["code"] != "domain.not_found" {
		t.Fatalf("code=%v, want domain.not_found", m["code"])
	}
	if m["retryable"] != false {
		t.Fatalf("retryable=%v, want false", m["retryable"])
	}
	if s, _ := m["message"].(string); s == "" {
		t.Fatalf("message empty")
	}
}

// spec: http-api.md § load_domain — depth bound.
func TestHTTPAPI_LoadDomainDepth(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st1, _ := getRaw(t, srv.BaseURL+"/v1/load_domain?path=finance&depth=1")
	st2, _ := getRaw(t, srv.BaseURL+"/v1/load_domain?path=finance&depth=2")
	if st1 != 200 || st2 != 200 {
		t.Fatalf("depth requests not both 200: %d %d", st1, st2)
	}
	// Exceeding max_depth must silently cap rather than error.
	stBig, body := getRaw(t, srv.BaseURL+"/v1/load_domain?path=finance&depth=99")
	apiWantStatus(t, stBig, 200, "depth=99 (capped)", body)
}

// spec: http-api.md § load_domain — note absent when not reduced. With a
// small notable list no reduction occurs, so note is omitted.
func TestHTTPAPI_LoadDomainNoteAbsent(t *testing.T) {
	srv := startServer(t, apiReg(t))
	_, body := getRaw(t, srv.BaseURL+"/v1/load_domain?path=finance")
	if _, ok := apiJSONObj(t, body)["note"]; ok {
		t.Fatalf("note present though notable list was not reduced")
	}
}

// ===== Discovery / search_domains =================

// spec: http-api.md § search_domains. Mounted at /v1/search_domains; the
// server keys domain hits under "domains" (the doc shows "results").
// Keyword retrieval (no vector backend in standalone) matches the domain
// name/path, so "finance" returns the finance domain with a score.
func TestHTTPAPI_SearchDomains(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := getRaw(t, srv.BaseURL+"/v1/search_domains?query=finance")
	apiWantStatus(t, st, 200, "search_domains", body)
	m := apiJSONObj(t, body)
	if _, ok := m["query"]; !ok {
		t.Fatalf("search_domains missing query: %v", m)
	}
	tm, ok := m["total_matched"].(float64)
	if !ok || tm < 0 {
		t.Fatalf("search_domains total_matched invalid: %v", m["total_matched"])
	}
	domains, _ := m["domains"].([]any)
	if len(domains) == 0 {
		t.Fatalf("search_domains returned no domains for finance: %v", m)
	}
	d := domains[0].(map[string]any)
	for _, k := range []string{"path", "name"} {
		if _, ok := d[k]; !ok {
			t.Fatalf("domain result missing %q: %v", k, d)
		}
	}
	t.Log("doc/impl gap: search_domains keys hits under \"domains\" (the doc shows \"results\")")
}

// spec: http-api.md § search_domains; top_k max 50.
func TestHTTPAPI_SearchDomainsTopKCap(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := getRaw(t, srv.BaseURL+"/v1/search_domains?query=test&top_k=51")
	apiWantStatus(t, st, 400, "search_domains top_k=51", body)
	if apiJSONObj(t, body)["code"] != "registry.invalid_argument" {
		t.Fatalf("code=%v, want registry.invalid_argument", apiJSONObj(t, body)["code"])
	}
}

// spec: http-api.md § search_domains — scope restricts to a subtree.
func TestHTTPAPI_SearchDomainsScope(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := getRaw(t, srv.BaseURL+"/v1/search_domains?query=&scope=finance")
	apiWantStatus(t, st, 200, "search_domains scope", body)
	m := apiJSONObj(t, body)
	domains, _ := m["domains"].([]any)
	for _, d := range domains {
		if obj, ok := d.(map[string]any); ok {
			if p, _ := obj["path"].(string); !strings.HasPrefix(p, "finance") {
				t.Fatalf("scope=finance returned out-of-scope path %q", p)
			}
		}
	}
}

// ===== Discovery / search_artifacts =============

// spec: http-api.md § search_artifacts. Mounted at /v1/search_artifacts.
func TestHTTPAPI_SearchArtifacts(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := getRaw(t, srv.BaseURL+"/v1/search_artifacts?query=variance+analysis")
	apiWantStatus(t, st, 200, "search_artifacts", body)
	m := apiJSONObj(t, body)
	for _, k := range []string{"query", "total_matched", "results"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("search_artifacts missing %q: %v", k, m)
		}
	}
	results := m["results"].([]any)
	if len(results) == 0 {
		t.Fatalf("no results for variance analysis")
	}
	first := results[0].(map[string]any)
	for _, k := range []string{"id", "type", "version", "score"} {
		if _, ok := first[k]; !ok {
			t.Fatalf("result missing %q: %v", k, first)
		}
	}
}

// spec: http-api.md § search_artifacts — type filter.
func TestHTTPAPI_SearchArtifactsType(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := getRaw(t, srv.BaseURL+"/v1/search_artifacts?type=agent")
	apiWantStatus(t, st, 200, "search_artifacts type", body)
	for _, r := range apiJSONObj(t, body)["results"].([]any) {
		if r.(map[string]any)["type"] != "agent" {
			t.Fatalf("type=agent returned %v", r)
		}
	}
}

// spec: http-api.md § search_artifacts — tags filter.
func TestHTTPAPI_SearchArtifactsTags(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := getRaw(t, srv.BaseURL+"/v1/search_artifacts?tags=finance")
	apiWantStatus(t, st, 200, "search_artifacts tags", body)
	results := apiJSONObj(t, body)["results"].([]any)
	if len(results) == 0 {
		t.Fatalf("no finance-tagged artifacts returned")
	}
	for _, r := range results {
		fm, _ := r.(map[string]any)["frontmatter"].(map[string]any)
		tags := apiTagSet(fm, r.(map[string]any))
		if !tags["finance"] {
			t.Fatalf("tags=finance returned artifact without finance tag: %v", r)
		}
	}
}

// apiTagSet pulls the tag set from either the frontmatter object or the
// descriptor's tags array (the server flattens tags onto the descriptor).
func apiTagSet(fm map[string]any, descriptor map[string]any) map[string]bool {
	out := map[string]bool{}
	collect := func(v any) {
		if arr, ok := v.([]any); ok {
			for _, e := range arr {
				if s, ok := e.(string); ok {
					out[s] = true
				}
			}
		}
	}
	if fm != nil {
		collect(fm["tags"])
	}
	collect(descriptor["tags"])
	return out
}

// spec: http-api.md § search_artifacts — no query acts as browse.
func TestHTTPAPI_SearchArtifactsBrowse(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := getRaw(t, srv.BaseURL+"/v1/search_artifacts")
	apiWantStatus(t, st, 200, "search_artifacts browse", body)
	m := apiJSONObj(t, body)
	if len(m["results"].([]any)) == 0 {
		t.Fatalf("browse returned no results")
	}
}

// spec: http-api.md § search_artifacts — top_k max 50.
func TestHTTPAPI_SearchArtifactsTopKCap(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := getRaw(t, srv.BaseURL+"/v1/search_artifacts?query=test&top_k=51")
	apiWantStatus(t, st, 400, "search_artifacts top_k=51", body)
	if apiJSONObj(t, body)["code"] != "registry.invalid_argument" {
		t.Fatalf("code=%v, want registry.invalid_argument", apiJSONObj(t, body)["code"])
	}
}

// ===== Materialization / load_artifact ==========

// spec: http-api.md § load_artifact. The server registers a GET handler
// at /v1/load_artifact?id= (the doc shows POST /v1/artifacts/load).
func TestHTTPAPI_LoadArtifact(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := getRaw(t, srv.BaseURL+"/v1/load_artifact?id=finance/run&version=1.2.0")
	apiWantStatus(t, st, 200, "load_artifact", body)
	m := apiJSONObj(t, body)
	if m["version"] != "1.2.0" {
		t.Fatalf("version=%v, want 1.2.0", m["version"])
	}
	if h, _ := m["content_hash"].(string); !strings.HasPrefix(h, "sha256:") {
		t.Fatalf("content_hash=%q, want sha256: prefix", h)
	}
	if b, _ := m["manifest_body"].(string); strings.TrimSpace(b) == "" {
		t.Fatalf("manifest_body empty")
	}
	t.Log("doc/impl gap: load_artifact is GET ?id= (doc shows POST /v1/artifacts/load); the standalone bootstrap does not surface inline `resources`")
}

// spec: http-api.md § load_artifact — version defaults to latest.
func TestHTTPAPI_LoadArtifactDefaultLatest(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := getRaw(t, srv.BaseURL+"/v1/load_artifact?id=finance/run")
	apiWantStatus(t, st, 200, "load_artifact no version", body)
	if apiJSONObj(t, body)["version"] != "1.2.0" {
		t.Fatalf("default version != 1.2.0: %s", body)
	}
}

// spec: http-api.md § load_artifact — large resource → presigned URL.
// The standalone binary does not surface bundled resources, so this runs
// in-process against NewFromFilesystem + a filesystem object store, the
// real code path that splits resources at objectstore.InlineCutoff.
func TestHTTPAPI_LoadArtifactLargeResource(t *testing.T) {
	reg := writeRegistry(t, map[string]string{
		"finance/big/ARTIFACT.md":       "---\ntype: agent\nversion: 1.0.0\ndescription: An artifact with a large bundled script resource for delivery tests.\n---\n\nBody.\n",
		"finance/big/scripts/big.txt":   strings.Repeat("x", int(objectstore.InlineCutoff)+4096),
		"finance/big/scripts/small.txt": "tiny",
	})
	store, err := objectstore.Open(t.TempDir())
	if err != nil {
		t.Fatalf("objectstore.Open: %v", err)
	}
	// The filesystem object store requires a non-empty BaseURL to presign.
	srv, err := server.NewFromFilesystem(reg, server.WithObjectStore(store, "http://objects.test", 0))
	if err != nil {
		t.Fatalf("NewFromFilesystem: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	st, body := getRaw(t, ts.URL+"/v1/load_artifact?id=finance/big")
	apiWantStatus(t, st, 200, "load_artifact large", body)
	m := apiJSONObj(t, body)
	large, _ := m["large_resources"].(map[string]any)
	if len(large) == 0 {
		t.Fatalf("large_resources empty: %s", body)
	}
	link, _ := large["scripts/big.txt"].(map[string]any)
	if link == nil {
		t.Fatalf("scripts/big.txt missing from large_resources: %v", large)
	}
	for _, k := range []string{"presigned_url", "content_hash", "size"} {
		if _, ok := link[k]; !ok {
			t.Fatalf("large resource missing %q: %v", k, link)
		}
	}
	// The large resource must not also appear inline.
	if res, _ := m["resources"].(map[string]any); res != nil {
		if _, dup := res["scripts/big.txt"]; dup {
			t.Fatalf("large resource double-delivered inline")
		}
	}
}

// spec: http-api.md § load_artifact — unknown id → not_found.
func TestHTTPAPI_LoadArtifactNotFound(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := getRaw(t, srv.BaseURL+"/v1/load_artifact?id=no/such/artifact")
	apiWantStatus(t, st, 404, "load_artifact unknown", body)
	if apiJSONObj(t, body)["code"] != "registry.not_found" {
		t.Fatalf("code=%v, want registry.not_found", apiJSONObj(t, body)["code"])
	}
}

// spec: http-api.md § load_artifact — missing id → invalid_argument.
func TestHTTPAPI_LoadArtifactMissingID(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := getRaw(t, srv.BaseURL+"/v1/load_artifact")
	apiWantStatus(t, st, 400, "load_artifact no id", body)
	m := apiJSONObj(t, body)
	if m["code"] != "registry.invalid_argument" {
		t.Fatalf("code=%v, want registry.invalid_argument", m["code"])
	}
	if s, _ := m["message"].(string); !strings.Contains(s, "id") {
		t.Fatalf("message does not mention id: %q", s)
	}
	t.Log("doc/impl gap: load_artifact reads id from the query string (GET); the doc shows a POST JSON body")
}

// spec: http-api.md § load_artifact — session_id snapshot. The fixture
// holds one version, so this asserts that session_id is accepted and the
// version is stable across same-session loads.
func TestHTTPAPI_LoadArtifactSession(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st1, b1 := getRaw(t, srv.BaseURL+"/v1/load_artifact?id=finance/run&session_id=abc-123")
	st2, b2 := getRaw(t, srv.BaseURL+"/v1/load_artifact?id=finance/run&session_id=abc-123")
	if st1 != 200 || st2 != 200 {
		t.Fatalf("session loads not both 200: %d %d", st1, st2)
	}
	if apiJSONObj(t, b1)["version"] != apiJSONObj(t, b2)["version"] {
		t.Fatalf("session-pinned version changed between loads")
	}
}

// ===== Materialization / batchLoad ==============

// spec: http-api.md § load_artifacts (bulk) — per-item envelopes.
func TestHTTPAPI_BatchLoad(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := apiDo(t, "POST", srv.BaseURL+"/v1/artifacts:batchLoad",
		map[string]any{"ids": []string{"finance/run", "no/such/artifact"}})
	apiWantStatus(t, st, 200, "batchLoad", body)
	arr := apiJSONArr(t, body)
	if len(arr) != 2 {
		t.Fatalf("batchLoad returned %d items, want 2", len(arr))
	}
	byID := map[string]map[string]any{}
	for _, e := range arr {
		obj := e.(map[string]any)
		byID[obj["id"].(string)] = obj
	}
	if byID["finance/run"]["status"] != "ok" {
		t.Fatalf("finance/run status=%v, want ok", byID["finance/run"]["status"])
	}
	if byID["no/such/artifact"]["status"] != "error" {
		t.Fatalf("missing item status=%v, want error", byID["no/such/artifact"]["status"])
	}
}

// spec: http-api.md § load_artifacts (bulk) — restricted item per-item
// error. The authenticated, visibility-capable harness places one
// artifact in a restricted (users:) layer and one in a public layer, then
// issues a batchLoad as a caller who cannot see the restricted item. §7.6.2
// requires the denied item to surface as a per-item visibility.denied envelope
// (not a top-level error and not an existence leak) while the visible item
// loads. An authorized caller sees both as ok.
func TestHTTPAPI_BatchLoadVisibilityDenied(t *testing.T) {
	t.Parallel()
	srv := startAuthServer(t, authServerSpec{
		Layers: []authLayer{
			{
				ID:         "public",
				Files:      map[string]string{"finance/run/ARTIFACT.md": authAgent("public run report")},
				Visibility: authVisibility{Public: true},
			},
			{
				ID:         "restricted",
				Files:      map[string]string{"finance/ledger/ARTIFACT.md": authAgent("restricted ledger")},
				Visibility: authVisibility{Users: []string{"bob@acme.com"}},
			},
		},
	})

	// alice cannot see the restricted layer; bob can.
	alice := srv.token(authIdentity{Sub: "alice@acme.com", Email: "alice@acme.com"})
	bob := srv.token(authIdentity{Sub: "bob@acme.com", Email: "bob@acme.com"})

	reqBody, _ := json.Marshal(map[string]any{"ids": []string{"finance/run", "finance/ledger"}})

	// alice: the public item is ok; the restricted item is a per-item
	// visibility.denied with status "error".
	st, body := srv.do(http.MethodPost, "/v1/artifacts:batchLoad", alice, reqBody)
	apiWantStatus(t, st, 200, "batchLoad (alice)", body)
	byID := batchByID(t, body)
	if byID["finance/run"]["status"] != "ok" {
		t.Errorf("finance/run status=%v, want ok", byID["finance/run"]["status"])
	}
	denied := byID["finance/ledger"]
	if denied["status"] != "error" {
		t.Fatalf("restricted finance/ledger status=%v, want error", denied["status"])
	}
	errObj, _ := denied["error"].(map[string]any)
	if errObj["code"] != "visibility.denied" {
		t.Errorf("restricted item code=%v, want visibility.denied (no existence leak)", errObj["code"])
	}

	// bob sees both items as ok.
	st, body = srv.do(http.MethodPost, "/v1/artifacts:batchLoad", bob, reqBody)
	apiWantStatus(t, st, 200, "batchLoad (bob)", body)
	byID = batchByID(t, body)
	if byID["finance/run"]["status"] != "ok" {
		t.Errorf("bob finance/run status=%v, want ok", byID["finance/run"]["status"])
	}
	if byID["finance/ledger"]["status"] != "ok" {
		t.Errorf("bob finance/ledger status=%v, want ok (authorized)", byID["finance/ledger"]["status"])
	}
}

// batchByID indexes a batchLoad response array by item id.
func batchByID(t *testing.T, body []byte) map[string]map[string]any {
	t.Helper()
	arr := apiJSONArr(t, body)
	out := map[string]map[string]any{}
	for _, e := range arr {
		obj := e.(map[string]any)
		out[obj["id"].(string)] = obj
	}
	return out
}

// spec: http-api.md § load_artifacts (bulk) — >50 ids → invalid_argument.
func TestHTTPAPI_BatchLoadCap(t *testing.T) {
	srv := startServer(t, apiReg(t))
	ids := make([]string, 51)
	for i := range ids {
		ids[i] = "finance/run"
	}
	st, body := apiDo(t, "POST", srv.BaseURL+"/v1/artifacts:batchLoad", map[string]any{"ids": ids})
	apiWantStatus(t, st, 400, "batchLoad 51 ids", body)
	if apiJSONObj(t, body)["code"] != "registry.invalid_argument" {
		t.Fatalf("code=%v, want registry.invalid_argument", apiJSONObj(t, body)["code"])
	}
}

// spec: http-api.md § load_artifacts (bulk) — empty ids → invalid_argument.
func TestHTTPAPI_BatchLoadEmpty(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := apiDo(t, "POST", srv.BaseURL+"/v1/artifacts:batchLoad", map[string]any{"ids": []string{}})
	apiWantStatus(t, st, 400, "batchLoad empty", body)
	if apiJSONObj(t, body)["code"] != "registry.invalid_argument" {
		t.Fatalf("code=%v, want registry.invalid_argument", apiJSONObj(t, body)["code"])
	}
}

// spec: http-api.md § load_artifacts (bulk) — version_pins applied.
func TestHTTPAPI_BatchLoadVersionPins(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := apiDo(t, "POST", srv.BaseURL+"/v1/artifacts:batchLoad", map[string]any{
		"ids":          []string{"finance/run"},
		"version_pins": map[string]string{"finance/run": "1.2.0"},
	})
	apiWantStatus(t, st, 200, "batchLoad version_pins", body)
	arr := apiJSONArr(t, body)
	if arr[0].(map[string]any)["version"] != "1.2.0" {
		t.Fatalf("pinned version not applied: %v", arr[0])
	}
}

// ===== Layer management =========================

// spec: http-api.md § Register a layer. The body is flat
// (source_type/repo/ref/root/groups), not the doc's nested
// source.git/visibility.groups.
func TestHTTPAPI_RegisterGitLayer(t *testing.T) {
	srv := startServer(t, "")
	st, body := apiDo(t, "POST", srv.BaseURL+"/v1/layers", map[string]any{
		"id": "team-finance", "source_type": "git",
		"repo": "git@github.com:acme/podium-finance.git",
		"ref":  "main", "root": "artifacts/", "groups": []string{"acme-finance"},
	})
	apiWantStatus(t, st, 201, "register git layer", body)
	m := apiJSONObj(t, body)
	if _, ok := m["layer"]; !ok {
		t.Fatalf("response missing layer: %v", m)
	}
	if u, _ := m["webhook_url"].(string); u == "" {
		t.Fatalf("missing webhook_url")
	}
	secret, _ := m["webhook_secret"].(string)
	if len(secret) != 64 {
		t.Fatalf("webhook_secret=%q, want 64 hex chars", secret)
	}
}

// spec: http-api.md § Register a layer — missing required fields → 400.
func TestHTTPAPI_RegisterMissingFields(t *testing.T) {
	srv := startServer(t, "")
	st, body := apiDo(t, "POST", srv.BaseURL+"/v1/layers", map[string]any{"id": "team-finance"})
	apiWantStatus(t, st, 400, "register missing source_type", body)
	if apiJSONObj(t, body)["code"] != "registry.invalid_argument" {
		t.Fatalf("code=%v, want registry.invalid_argument", apiJSONObj(t, body)["code"])
	}
}

// spec: http-api.md § Register a layer — admin auth for admin-defined.
func TestHTTPAPI_RegisterAdminAuth(t *testing.T) {
	t.Skip("requires a standard deployment with admin authorization; standalone wires a no-op admin authorizer so admin-defined layer registration returns 201")
}

// spec: http-api.md § List layers. GET /v1/layers must not leak the
// inbound webhook HMAC secret; the secret is a one-time registration credential
// and the list endpoint is not admin-gated.
func TestHTTPAPI_ListLayers(t *testing.T) {
	srv := startServer(t, "")
	_, regBody := apiDo(t, "POST", srv.BaseURL+"/v1/layers", map[string]any{
		"id": "team-finance", "source_type": "git", "repo": "git@github.com:acme/x.git", "ref": "main",
	})
	secret, _ := apiJSONObj(t, regBody)["webhook_secret"].(string)
	if secret == "" {
		t.Fatalf("register response omitted the one-time webhook_secret: %s", regBody)
	}
	st, body := getRaw(t, srv.BaseURL+"/v1/layers")
	apiWantStatus(t, st, 200, "list layers", body)
	m := apiJSONObj(t, body)
	layers, _ := m["layers"].([]any)
	if len(layers) == 0 {
		t.Fatalf("layers list empty")
	}
	if strings.Contains(string(body), secret) {
		t.Errorf("GET /v1/layers leaked the inbound webhook HMAC secret:\n%s", body)
	}
	if strings.Contains(string(body), "WebhookSecret") || strings.Contains(string(body), "webhook_secret") {
		t.Errorf("GET /v1/layers emitted a webhook-secret field:\n%s", body)
	}
}

// spec: http-api.md § Reingest. Server uses POST /v1/layers/reingest?id=.
func TestHTTPAPI_Reingest(t *testing.T) {
	srv := startServer(t, "")
	apiDo(t, "POST", srv.BaseURL+"/v1/layers", map[string]any{"id": "team-finance", "source_type": "local", "local_path": t.TempDir()})
	st, body := apiDo(t, "POST", srv.BaseURL+"/v1/layers/reingest?id=team-finance", nil)
	apiWantStatus(t, st, 200, "reingest", body)
	m := apiJSONObj(t, body)
	if m["queued"] != "team-finance" {
		t.Fatalf("queued=%v, want team-finance", m["queued"])
	}
	if _, ok := m["queued_at"]; !ok {
		t.Fatalf("missing queued_at")
	}
}

// spec: http-api.md § Reingest — unknown layer → not_found.
func TestHTTPAPI_ReingestNotFound(t *testing.T) {
	srv := startServer(t, "")
	st, body := apiDo(t, "POST", srv.BaseURL+"/v1/layers/reingest?id=no-such-layer", nil)
	apiWantStatus(t, st, 404, "reingest unknown", body)
	if apiJSONObj(t, body)["code"] != "registry.not_found" {
		t.Fatalf("code=%v, want registry.not_found", apiJSONObj(t, body)["code"])
	}
}

// spec: http-api.md § Reorder. Server uses POST /v1/layers/reorder with
// field `order` (doc shows /v1/layers/user:reorder with field `ids`).
func TestHTTPAPI_Reorder(t *testing.T) {
	srv := startServer(t, "")
	for _, id := range []string{"layer-a", "layer-b"} {
		apiDo(t, "POST", srv.BaseURL+"/v1/layers", map[string]any{"id": id, "source_type": "local", "local_path": t.TempDir(), "user_defined": true, "owner": "alice@acme.com"})
	}
	st, body := apiDo(t, "POST", srv.BaseURL+"/v1/layers/reorder", map[string]any{"order": []string{"layer-b", "layer-a"}})
	apiWantStatus(t, st, 200, "reorder", body)
	orderA, orderB := apiLayerOrder(t, body, "layer-a"), apiLayerOrder(t, body, "layer-b")
	if !(orderB < orderA) {
		t.Fatalf("order [layer-b, layer-a]: order(layer-b)=%v should be below order(layer-a)=%v", orderB, orderA)
	}
}

func apiLayerOrder(t testing.TB, body []byte, id string) float64 {
	t.Helper()
	for _, l := range apiJSONObj(t, body)["layers"].([]any) {
		obj := l.(map[string]any)
		if obj["id"] == id {
			order, ok := obj["order"].(float64)
			if !ok {
				t.Fatalf("layer %q carries no numeric \"order\":\n%s", id, body)
			}
			return order
		}
	}
	t.Fatalf("layer %q not in reorder response:\n%s", id, body)
	return -1
}

// spec: http-api.md § Unregister. Server uses DELETE /v1/layers?id=.
func TestHTTPAPI_Unregister(t *testing.T) {
	srv := startServer(t, "")
	apiDo(t, "POST", srv.BaseURL+"/v1/layers", map[string]any{"id": "team-finance", "source_type": "local", "local_path": t.TempDir()})
	st, body := apiDo(t, "DELETE", srv.BaseURL+"/v1/layers?id=team-finance", nil)
	apiWantStatus(t, st, 200, "unregister", body)
	if apiJSONObj(t, body)["unregistered"] != "team-finance" {
		t.Fatalf("unregistered=%v, want team-finance", apiJSONObj(t, body)["unregistered"])
	}
	_, listBody := getRaw(t, srv.BaseURL+"/v1/layers")
	if strings.Contains(string(listBody), "team-finance") {
		t.Fatalf("team-finance still present after unregister")
	}
}

// spec: http-api.md § Unregister — unknown id → not_found.
func TestHTTPAPI_UnregisterNotFound(t *testing.T) {
	srv := startServer(t, "")
	st, body := apiDo(t, "DELETE", srv.BaseURL+"/v1/layers?id=no-such-layer", nil)
	apiWantStatus(t, st, 404, "unregister unknown", body)
	if apiJSONObj(t, body)["code"] != "registry.not_found" {
		t.Fatalf("code=%v, want registry.not_found", apiJSONObj(t, body)["code"])
	}
}

// spec: §7.3.1 / §1.4 — the default cap is 3 user-defined
// layers per identity. Registering a 4th through the standalone binary
// is rejected with quota.layer_count_exceeded at HTTP 429, and the
// rejected layer never appears in the layer list.
func TestDocHTTPAPI_LayerCapDefaultThree(t *testing.T) {
	srv := startServer(t, "")
	reg := func(id string) (int, []byte) {
		return apiDo(t, "POST", srv.BaseURL+"/v1/layers", map[string]any{
			"id": id, "source_type": "local", "local_path": t.TempDir(),
			"user_defined": true, "owner": "alice@acme.com",
		})
	}
	for _, id := range []string{"personal-a", "personal-b", "personal-c"} {
		st, body := reg(id)
		apiWantStatus(t, st, 201, "register "+id, body)
	}
	st, body := reg("personal-d")
	apiWantStatus(t, st, 429, "register 4th over cap", body)
	if code := apiJSONObj(t, body)["code"]; code != "quota.layer_count_exceeded" {
		t.Fatalf("code=%v, want quota.layer_count_exceeded", code)
	}
	_, listBody := getRaw(t, srv.BaseURL+"/v1/layers")
	if strings.Contains(string(listBody), "personal-d") {
		t.Fatalf("rejected layer personal-d must not be persisted:\n%s", listBody)
	}
}

// spec: §7.3.1 / §4.4 — the cap is configurable per tenant.
// PODIUM_MAX_USER_LAYERS is the deployment default that a tenant record with a
// zero max_user_layers selects (§4.7.8, §13.12). The standalone bootstrap
// tenant holds zero, so PODIUM_MAX_USER_LAYERS=1 sets its cap to 1 and the
// second user-defined registration is rejected.
func TestDocHTTPAPI_LayerCapConfigurable(t *testing.T) {
	srv := startServerArgs(t,
		[]string{"HOME=" + t.TempDir(), "PODIUM_MAX_USER_LAYERS=1"},
		"serve", "--standalone")
	reg := func(id string) (int, []byte) {
		return apiDo(t, "POST", srv.BaseURL+"/v1/layers", map[string]any{
			"id": id, "source_type": "local", "local_path": t.TempDir(),
			"user_defined": true, "owner": "alice@acme.com",
		})
	}
	st, body := reg("personal-a")
	apiWantStatus(t, st, 201, "register first under cap=1", body)
	st, body = reg("personal-b")
	apiWantStatus(t, st, 429, "register second over cap=1", body)
	if code := apiJSONObj(t, body)["code"]; code != "quota.layer_count_exceeded" {
		t.Fatalf("code=%v, want quota.layer_count_exceeded", code)
	}
}

// ===== Scope preview ============================

// spec: http-api.md § Scope preview.
func TestHTTPAPI_ScopePreview(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := getRaw(t, srv.BaseURL+"/v1/scope/preview")
	apiWantStatus(t, st, 200, "scope/preview", body)
	m := apiJSONObj(t, body)
	for _, k := range []string{"layers", "artifact_count", "by_type", "by_sensitivity"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("scope/preview missing %q: %v", k, m)
		}
	}
	if strings.Contains(string(body), "manifest_body") {
		t.Fatalf("scope/preview leaked manifest bodies")
	}
}

// spec: http-api.md § Scope preview — 403 when disabled. the
// standalone binary honors PODIUM_EXPOSE_SCOPE_PREVIEW=false and answers
// 403 config.scope_preview_disabled.
func TestHTTPAPI_ScopePreviewDisabled(t *testing.T) {
	t.Parallel()
	srv := startServerArgs(t,
		[]string{"HOME=" + t.TempDir(), "PODIUM_EXPOSE_SCOPE_PREVIEW=false"},
		"serve", "--standalone")
	st, body := getRaw(t, srv.BaseURL+"/v1/scope/preview")
	apiWantStatus(t, st, 403, "scope/preview disabled", body)
	m := apiJSONObj(t, body)
	if m["code"] != "config.scope_preview_disabled" {
		t.Fatalf("error code = %v, want config.scope_preview_disabled\nbody:\n%s", m["code"], body)
	}
}

// ===== Ingest webhook ==============================

// spec: http-api.md § Ingest webhook (§7.3.1). The inbound Git-provider
// webhook endpoint is mounted at /v1/ingest/webhook/{id}: an invalid HMAC
// signature is rejected as ingest.webhook_invalid and never reaches the
// content store; a valid signature drives the ingest pipeline.
func TestHTTPAPI_IngestWebhookInvalid(t *testing.T) {
	t.Parallel()
	srv := startServer(t, "")

	// Register a git layer; the response advertises the per-layer webhook URL
	// and the generated HMAC secret to register on the source repo.
	st, body := apiDo(t, "POST", srv.BaseURL+"/v1/layers", map[string]any{
		"id": "vendor-hooks", "source_type": "git",
		"repo": "git@github.com:acme/vendor.git", "ref": "main",
	})
	apiWantStatus(t, st, 201, "register git layer", body)
	var reg struct {
		WebhookURL    string `json:"webhook_url"`
		WebhookSecret string `json:"webhook_secret"`
	}
	if err := json.Unmarshal(body, &reg); err != nil {
		t.Fatalf("decode register response: %v\n%s", err, body)
	}
	// spec §14.10: register advertises an absolute webhook URL
	// built from the server's public base URL, not the relative path.
	wantWebhook := srv.BaseURL + "/v1/ingest/webhook/vendor-hooks"
	if reg.WebhookURL != wantWebhook {
		t.Fatalf("webhook_url = %q, want %q", reg.WebhookURL, wantWebhook)
	}
	if reg.WebhookSecret == "" {
		t.Fatalf("register did not return a webhook secret")
	}

	payload := []byte(`{"ref":"refs/heads/main"}`)

	// Invalid signature → 401 ingest.webhook_invalid, never ingests. The
	// advertised webhook URL is already absolute, so post to it directly.
	badReq, _ := http.NewRequest("POST", reg.WebhookURL, bytes.NewReader(payload))
	badSig, _ := layerwebhook.Sign("github", payload, "the-wrong-secret")
	badReq.Header.Set("X-Hub-Signature-256", badSig)
	badResp, err := httpClient.Do(badReq)
	if err != nil {
		t.Fatalf("POST webhook (bad sig): %v", err)
	}
	badBody := new(bytes.Buffer)
	_, _ = badBody.ReadFrom(badResp.Body)
	_ = badResp.Body.Close()
	apiWantStatus(t, badResp.StatusCode, 401, "invalid webhook signature", badBody.Bytes())
	if code := apiJSONObj(t, badBody.Bytes())["code"]; code != "ingest.webhook_invalid" {
		t.Fatalf("code = %v, want ingest.webhook_invalid\n%s", code, badBody.Bytes())
	}

	// Valid signature → verification passes and the ingest pipeline runs. The
	// fake repo is unreachable, so the pipeline surfaces ingest.source_unreachable
	// (502), which proves the delivery passed verification and reached ingest
	// rather than 404/401.
	okReq, _ := http.NewRequest("POST", reg.WebhookURL, bytes.NewReader(payload))
	okSig, _ := layerwebhook.Sign("github", payload, reg.WebhookSecret)
	okReq.Header.Set("X-Hub-Signature-256", okSig)
	okResp, err := httpClient.Do(okReq)
	if err != nil {
		t.Fatalf("POST webhook (valid sig): %v", err)
	}
	okBody := new(bytes.Buffer)
	_, _ = okBody.ReadFrom(okResp.Body)
	_ = okResp.Body.Close()
	if okResp.StatusCode == http.StatusNotFound || okResp.StatusCode == http.StatusUnauthorized {
		t.Fatalf("valid signature still returned %d (route or verification broken): %s",
			okResp.StatusCode, okBody.Bytes())
	}
}

// ===== Subscriptions / events ==================

// spec: http-api.md § Subscriptions (SDK). Driven in-process so the
// heartbeat interval can be shortened (SetHeartbeatForTesting).
func TestHTTPAPI_EventsHeartbeat(t *testing.T) {
	srv := server.New(apiInProcCore(t))
	srv.SetHeartbeatForTesting(50 * time.Millisecond)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+"/v1/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /v1/events: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if ct := resp.Header.Get("Content-Type"); ct != "application/x-ndjson" {
		t.Fatalf("Content-Type=%q, want application/x-ndjson", ct)
	}
	if got := resp.Header.Get("Cache-Control"); got != "private, no-cache" {
		t.Fatalf("Cache-Control = %q, want private, no-cache", got)
	}
	if resp.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("missing X-Accel-Buffering: no")
	}
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil {
		t.Fatalf("reading heartbeat line: %v", err)
	}
	if !strings.Contains(line, "_heartbeat") {
		t.Fatalf("first event line is not a heartbeat: %q", line)
	}
}

// spec: http-api.md § Subscriptions (SDK) — type filter.
func TestHTTPAPI_EventsTypeFilter(t *testing.T) {
	srv := server.New(apiInProcCore(t))
	// A short heartbeat flushes the response headers promptly; heartbeat
	// lines are ignored below.
	srv.SetHeartbeatForTesting(100 * time.Millisecond)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+"/v1/events?type=artifact.published", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /v1/events: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	lines := make(chan string, 8)
	go func() {
		r := bufio.NewReader(resp.Body)
		for {
			l, err := r.ReadString('\n')
			if l != "" {
				lines <- l
			}
			if err != nil {
				return
			}
		}
	}()

	time.Sleep(300 * time.Millisecond) // let the handler subscribe
	// Spec: §7.6 — each scope names the tenant apiInProcCore binds, so the
	// anonymous public-mode subscriber receives both and the type filter
	// alone decides what the stream carries.
	srv.PublishEvent(context.Background(),
		core.EventScope{TenantID: "default", Layers: []string{"L"}, Path: "finance/run"},
		"artifact.published", map[string]any{"id": "finance/run"})
	srv.PublishEvent(context.Background(),
		core.EventScope{TenantID: "default", Layers: []string{"team-finance"}},
		"layer.ingested", map[string]any{"layer": "team-finance"})

	sawPublished, sawIngested := false, false
	deadline := time.After(2 * time.Second)
	for {
		select {
		case l := <-lines:
			if strings.Contains(l, "artifact.published") {
				sawPublished = true
			}
			if strings.Contains(l, "layer.ingested") {
				sawIngested = true
			}
		case <-deadline:
			if !sawPublished {
				t.Fatalf("subscriber did not receive the filtered artifact.published event")
			}
			if sawIngested {
				t.Fatalf("subscriber received a layer.ingested event despite the type filter")
			}
			return
		}
	}
}

// ===== Outbound webhooks =======================

// spec: http-api.md § Outbound webhooks. Driven in-process so an event
// can be published to a configured receiver. The delivered body carries
// the full §7.3.2 schema {event, trace_id, timestamp, actor, data}, an
// X-Podium-Signature header, and an X-Podium-Signature-384 header.
func TestHTTPAPI_OutboundWebhook(t *testing.T) {
	received := make(chan []byte, 1)
	sigHeader := make(chan [2]string, 1)
	recv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := new(bytes.Buffer)
		_, _ = b.ReadFrom(r.Body)
		select {
		case received <- b.Bytes():
			sigHeader <- [2]string{r.Header.Get("X-Podium-Signature"), r.Header.Get("X-Podium-Signature-384")}
		default:
		}
		w.WriteHeader(200)
	}))
	t.Cleanup(recv.Close)

	wstore := store.NewMemory()
	if err := wstore.CreateWebhookReceiver(context.Background(), store.WebhookReceiver{
		ID: "r1", TenantID: "default", URL: recv.URL, Secret: "testsecret",
	}); err != nil {
		t.Fatalf("seed webhook receiver: %v", err)
	}
	worker := &webhook.Worker{Store: wstore}
	srv := server.New(apiInProcCore(t), server.WithWebhooks(worker))
	// The ingest path commits the event's record with its change and then
	// publishes it; the dispatcher expands and delivers the record.
	scope := core.EventScope{TenantID: "default", Layers: []string{"L"}, Path: "finance/run"}
	data := map[string]any{"id": "finance/run"}
	ev, ok := srv.WebhookEvent(context.Background(), scope, "artifact.published", data)
	if !ok {
		t.Fatal("WebhookEvent declined the event")
	}
	if err := wstore.RecordWebhookEvents(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	srv.PublishEvent(context.Background(), scope, "artifact.published", data)
	worker.Pass(context.Background())

	select {
	case body := <-received:
		m := apiJSONObj(t, body)
		if m["event"] != "artifact.published" {
			t.Fatalf("event=%v, want artifact.published", m["event"])
		}
		for _, k := range []string{"trace_id", "timestamp", "actor", "data"} {
			if _, ok := m[k]; !ok {
				t.Fatalf("webhook body missing %q: %v", k, m)
			}
		}
		// actor is always an object so the schema stays stable even when
		// no caller is resolved (here the in-process publish carries none).
		if _, ok := m["actor"].(map[string]any); !ok {
			t.Fatalf("webhook body actor is not an object: %v", m["actor"])
		}
		sigs := <-sigHeader
		if err := webhook.VerifyBody(body, sigs[0], "testsecret"); err != nil || !strings.HasPrefix(sigs[0], "sha256=") {
			t.Fatalf("X-Podium-Signature=%q, want a sha256= HMAC of the body: %v", sigs[0], err)
		}
		if err := webhook.VerifyBody384(body, sigs[1], "testsecret"); err != nil || !strings.HasPrefix(sigs[1], "sha384=") {
			t.Fatalf("X-Podium-Signature-384=%q, want a sha384= HMAC of the body: %v", sigs[1], err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("no outbound webhook delivery within deadline")
	}
}

// spec: http-api.md § Outbound webhooks — all five events.
func TestHTTPAPI_AllOutboundEvents(t *testing.T) {
	t.Skip("requires a wired ingest orchestrator to emit artifact.published/deprecated, domain.published, layer.ingested, layer.history_rewritten end to end; not available against the standalone fixture")
}

// ===== Read-only mode ==========================

// spec: http-api.md § Read-only mode — write endpoints rejected. Driven
// in-process against the layer endpoint (the write surface that consults
// the mode tracker).
func TestHTTPAPI_ReadOnlyRejectsWrites(t *testing.T) {
	st := store.NewMemory()
	if err := st.CreateTenant(context.Background(), store.Tenant{ID: "default"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	mode := server.NewModeTracker()
	mode.Set(server.ModeReadOnly)
	le := server.NewLayerEndpoint(st, "default", mode)
	ts := httptest.NewServer(le.Handler())
	t.Cleanup(ts.Close)
	code, body := apiDo(t, "POST", ts.URL+"/v1/layers", map[string]any{
		"id": "team-finance", "source_type": "local", "local_path": t.TempDir(),
	})
	apiWantStatus(t, code, 503, "read-only register", body)
	// spec: §13.2.1 — every write endpoint rejects with the
	// single registry.read_only code; the spec defines no config.read_only.
	got := apiJSONObj(t, body)["code"]
	if got != "registry.read_only" {
		t.Fatalf("code=%v, want registry.read_only", got)
	}
}

// spec: http-api.md § Read-only mode — reads continue + carry headers.
func TestHTTPAPI_ReadOnlyServesReads(t *testing.T) {
	mode := server.NewModeTracker()
	mode.Set(server.ModeReadOnly)
	srv := server.New(apiInProcCore(t), server.WithMode(mode))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	for _, path := range []string{"/v1/load_domain", "/v1/search_artifacts?query=test"} {
		resp, err := httpClient.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_ = resp.Body.Close()
		apiWantStatus(t, resp.StatusCode, 200, "read-only "+path, nil)
		if resp.Header.Get("X-Podium-Read-Only") != "true" {
			t.Fatalf("%s: missing X-Podium-Read-Only: true", path)
		}
		if resp.Header.Get("X-Podium-Read-Only-Lag-Seconds") == "" {
			t.Fatalf("%s: missing lag header", path)
		}
	}
}

// ===== Cache modes =============================
// PODIUM_CACHE_MODE governs the MCP/SDK consumer cache path; these
// offline behaviors are exercised by the D-handling-responses and
// D-custom-sdk suites against the MCP server and SDKs.

func TestHTTPAPI_CacheAlwaysRevalidateOffline(t *testing.T) {
	t.Skip("PODIUM_CACHE_MODE=always-revalidate is an MCP/SDK consumer-cache behavior; covered by the D-handling-responses / D-custom-sdk suites")
}

func TestHTTPAPI_CacheAlwaysRevalidateMiss(t *testing.T) {
	t.Skip("PODIUM_CACHE_MODE=always-revalidate cache-miss behavior is an MCP/SDK consumer-cache concern; covered by the D-handling-responses / D-custom-sdk suites")
}

func TestHTTPAPI_CacheOfflineFirst(t *testing.T) {
	t.Skip("PODIUM_CACHE_MODE=offline-first is an MCP/SDK consumer-cache behavior; covered by the D-handling-responses / D-custom-sdk suites")
}

func TestHTTPAPI_CacheOfflineOnly(t *testing.T) {
	t.Skip("PODIUM_CACHE_MODE=offline-only is an MCP/SDK consumer-cache behavior; covered by the D-handling-responses / D-custom-sdk suites")
}

// ===== Authentication ==========================

// spec: http-api.md § Authentication — unauthenticated rejected. In
// injected-session-token mode the registry verifies the bearer token on
// every meta-tool call (§6.3.2), so a call with no Authorization header is
// rejected rather than served anonymously.
func TestHTTPAPI_AuthRequired(t *testing.T) {
	t.Parallel()
	priv, pem := injKeyPair(t)
	srv := injServer(t, apiReg(t), priv, pem)
	status, body := injGet(t, srv.BaseURL+"/v1/search_artifacts?query=variance", "")
	if status != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 (no token)\nbody: %s", status, body)
	}
	env := apiJSONObj(t, body)
	if code, _ := env["code"].(string); code != "auth.untrusted_runtime" {
		t.Errorf("code = %v, want auth.untrusted_runtime", env["code"])
	}
}

// spec: http-api.md § Authentication; error-codes.md § auth.untrusted_runtime.
// A token whose issuer is not a registered runtime key is rejected with
// auth.untrusted_runtime carrying details.runtime_iss.
func TestHTTPAPI_UntrustedRuntime(t *testing.T) {
	t.Parallel()
	priv, pem := injKeyPair(t)
	srv := injServer(t, apiReg(t), priv, pem)
	claims := injClaims("alice")
	claims["iss"] = "ghost-runtime" // unregistered issuer
	claims["act"] = "ghost-runtime"
	token := injSignJWT(t, priv, claims)
	status, body := injGet(t, srv.BaseURL+"/v1/search_artifacts?query=variance", token)
	if status != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401\nbody: %s", status, body)
	}
	env := apiJSONObj(t, body)
	if code, _ := env["code"].(string); code != "auth.untrusted_runtime" {
		t.Errorf("code = %v, want auth.untrusted_runtime", env["code"])
	}
	details, _ := env["details"].(map[string]any)
	if details["runtime_iss"] != "ghost-runtime" {
		t.Errorf("details.runtime_iss = %v, want ghost-runtime", details["runtime_iss"])
	}
}

// spec: §6.3.2 — a token signed by the registered runtime key verifies and
// the meta-tool call succeeds (the positive path for 50/51).
func TestHTTPAPI_RegisteredRuntimeAccepted(t *testing.T) {
	t.Parallel()
	priv, pem := injKeyPair(t)
	srv := injServer(t, apiReg(t), priv, pem)
	token := injSignJWT(t, priv, injClaims("alice"))
	status, body := injGet(t, srv.BaseURL+"/v1/search_artifacts?query=variance", token)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200 (registered runtime)\nbody: %s", status, body)
	}
}

// spec: §6.3.2 — aud ("registry endpoint") is a required claim. With the
// registry audience configured, a runtime-signed token that omits aud is
// rejected with auth.untrusted_runtime rather than accepted.
func TestHTTPAPI_MissingAudRejected(t *testing.T) {
	t.Parallel()
	priv, pem := injKeyPair(t)
	srv := injServer(t, apiReg(t), priv, pem)
	claims := injClaims("alice")
	delete(claims, "aud") // omit the required aud claim
	token := injSignJWT(t, priv, claims)
	status, body := injGet(t, srv.BaseURL+"/v1/search_artifacts?query=variance", token)
	if status != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 (token missing aud)\nbody: %s", status, body)
	}
	env := apiJSONObj(t, body)
	if code, _ := env["code"].(string); code != "auth.untrusted_runtime" {
		t.Errorf("code = %v, want auth.untrusted_runtime", env["code"])
	}
}

// spec: http-api.md § Authentication — public mode records system:public.
// spec: §8.1 / §13.2.2 / §13.10 "Caller identity in audit events" — in public
// mode a read event records caller.identity=system:public, the
// caller.public_mode flag, and the source IP and any X-Forwarded-User under
// caller.network, plus a trace id (§8.1 "W3C Trace Context"). The caller
// attributes nest under a single caller object so the spec's dotted keys
// resolve.
func TestHTTPAPI_PublicModeAudit(t *testing.T) {
	reg := apiReg(t)
	auditPath := filepath.Join(t.TempDir(), "audit.log")
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_AUDIT_LOG_PATH=" + auditPath},
		"serve", "--standalone", "--public-mode", "--layer-path", reg)
	req, err := http.NewRequest(http.MethodGet, srv.BaseURL+"/v1/search_artifacts?query=variance", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("X-Forwarded-User", "upstream-alice")
	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("public-mode search: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("public-mode search = %d, want 200", resp.StatusCode)
	}
	// The audit emission is synchronous within the handler; poll the sink
	// briefly to absorb the out-of-process file flush.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		got := readOrEmpty(auditPath)
		if strings.Contains(got, "public_mode") {
			for _, want := range []string{
				`"caller":{"identity":"system:public"`,
				`"public_mode":true`,
				`"source_ip":"127.0.0.1"`,
				`"forwarded_user":"upstream-alice"`,
				`"trace_id"`,
			} {
				if !strings.Contains(got, want) {
					t.Errorf("public-mode audit log missing %s\nlog:\n%s", want, got)
				}
			}
			// The flat snake_case keys must no longer appear.
			for _, gone := range []string{"caller_public_mode", "caller_network", "caller_email", "caller_groups"} {
				if strings.Contains(got, gone) {
					t.Errorf("public-mode audit log still emits flat key %q\nlog:\n%s", gone, got)
				}
			}
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("audit log did not record §8.1 public-mode caller fields\nlog:\n%s", readOrEmpty(auditPath))
}

func readOrEmpty(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

// ===== Error envelope, objects, quota ===========

// spec: error-codes.md § Error envelope.
func TestHTTPAPI_ErrorEnvelope(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := getRaw(t, srv.BaseURL+"/v1/load_domain?path=does-not-exist")
	apiWantStatus(t, st, 404, "error envelope", body)
	m := apiJSONObj(t, body)
	if _, ok := m["code"].(string); !ok {
		t.Fatalf("envelope missing string code: %v", m)
	}
	if _, ok := m["message"].(string); !ok {
		t.Fatalf("envelope missing string message: %v", m)
	}
	if _, ok := m["retryable"].(bool); !ok {
		t.Fatalf("envelope missing bool retryable: %v", m)
	}
}

// spec: http-api.md § load_artifact (presigned URLs) — /objects/{key}.
// Driven in-process (the standalone bootstrap does not surface large
// resources). The revocation re-check needs non-public layer visibility,
// which the NewFromFilesystem bootstrap (all layers public) cannot model.
func TestHTTPAPI_ObjectsServesBytes(t *testing.T) {
	payload := strings.Repeat("z", int(objectstore.InlineCutoff)+2048)
	reg := writeRegistry(t, map[string]string{
		"finance/big/ARTIFACT.md":     "---\ntype: agent\nversion: 1.0.0\ndescription: An artifact with a large bundled resource for object serving tests.\n---\n\nBody.\n",
		"finance/big/scripts/big.txt": payload,
	})
	ostore, err := objectstore.Open(t.TempDir())
	if err != nil {
		t.Fatalf("objectstore.Open: %v", err)
	}
	srv, err := server.NewFromFilesystem(reg, server.WithObjectStore(ostore, "http://objects.test", 0))
	if err != nil {
		t.Fatalf("NewFromFilesystem: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	_, body := getRaw(t, ts.URL+"/v1/load_artifact?id=finance/big")
	link := apiJSONObj(t, body)["large_resources"].(map[string]any)["scripts/big.txt"].(map[string]any)
	u, err := url.Parse(link["presigned_url"].(string))
	if err != nil {
		t.Fatalf("parse object url %q: %v", link["presigned_url"], err)
	}
	resp, err := httpClient.Get(ts.URL + u.Path)
	if err != nil {
		t.Fatalf("GET object: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	apiWantStatus(t, resp.StatusCode, 200, "GET /objects/{key}", nil)
	if !strings.HasPrefix(resp.Header.Get("X-Content-Hash"), "sha256:") {
		t.Fatalf("X-Content-Hash=%q, want sha256: prefix", resp.Header.Get("X-Content-Hash"))
	}
	got := new(bytes.Buffer)
	_, _ = got.ReadFrom(resp.Body)
	if got.Len() != len(payload) {
		t.Fatalf("object byte length=%d, want %d", got.Len(), len(payload))
	}
}

// spec: http-api.md (quota endpoint not explicitly documented).
func TestHTTPAPI_Quota(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := getRaw(t, srv.BaseURL+"/v1/quota")
	apiWantStatus(t, st, 200, "quota", body)
	m := apiJSONObj(t, body)
	if _, ok := m["tenant_id"]; !ok {
		t.Fatalf("quota missing tenant_id: %v", m)
	}
	usage, _ := m["usage"].(map[string]any)
	if usage == nil {
		t.Fatalf("quota missing usage: %v", m)
	}
	if _, ok := usage["storage_bytes"]; !ok {
		t.Fatalf("quota usage missing storage_bytes: %v", usage)
	}
	t.Log("note: the /v1/quota endpoint is implemented but not listed in the HTTP API reference")
}

// spec: error-codes.md § quota.search_qps_exceeded.
func TestHTTPAPI_SearchQPSQuota(t *testing.T) {
	reg := apiReg(t)
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_QUOTA_SEARCH_QPS=1"},
		"serve", "--standalone", "--layer-path", reg)
	exceeded := false
	for i := 0; i < 20 && !exceeded; i++ {
		st, body := getRaw(t, srv.BaseURL+"/v1/search_artifacts?query=test")
		if st == 429 || st == 400 {
			env := apiJSONObj(t, body)
			if env["code"] == "quota.search_qps_exceeded" {
				exceeded = true
				// spec: error-codes.md § Error envelope — a
				// rate-limit code is retryable and carries a remediation hint.
				if env["retryable"] != true {
					t.Errorf("retryable=%v, want true for quota.search_qps_exceeded", env["retryable"])
				}
				if s, _ := env["suggested_action"].(string); s == "" {
					t.Errorf("suggested_action empty, want a remediation hint: %v", env)
				}
			}
		}
	}
	if !exceeded {
		t.Fatalf("rapid searches never returned quota.search_qps_exceeded under PODIUM_QUOTA_SEARCH_QPS=1")
	}
}

// spec: error-codes.md § quota.materialize_rate_exceeded.
func TestHTTPAPI_MaterializeRateQuota(t *testing.T) {
	reg := apiReg(t)
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_QUOTA_MATERIALIZE_RATE=1"},
		"serve", "--standalone", "--layer-path", reg)
	exceeded := false
	for i := 0; i < 20 && !exceeded; i++ {
		st, body := getRaw(t, srv.BaseURL+"/v1/load_artifact?id=finance/run")
		if st == 429 || st == 400 {
			if apiJSONObj(t, body)["code"] == "quota.materialize_rate_exceeded" {
				exceeded = true
			}
		}
	}
	if !exceeded {
		t.Fatalf("rapid loads never returned quota.materialize_rate_exceeded under PODIUM_QUOTA_MATERIALIZE_RATE=1")
	}
}

// apiQuotaLimits returns the limits object the registry's GET /v1/quota
// reports for an anonymous caller.
func apiQuotaLimits(t *testing.T, srv *serverProc) map[string]any {
	t.Helper()
	st, body := getRaw(t, srv.BaseURL+"/v1/quota")
	apiWantStatus(t, st, 200, "quota", body)
	limits, _ := apiJSONObj(t, body)["limits"].(map[string]any)
	if limits == nil {
		t.Fatalf("quota carries no limits: %s", body)
	}
	return limits
}

// apiWantLimits fails the test unless each named limit holds its wanted value.
func apiWantLimits(t *testing.T, limits map[string]any, want map[string]float64) {
	t.Helper()
	for name, w := range want {
		if got, _ := limits[name].(float64); got != w {
			t.Errorf("limits.%s=%v, want %v (limits %v)", name, limits[name], w, limits)
		}
	}
}

// Spec: §4.7.8, §13.12 — a single-tenant registry takes its search,
// materialization, and audit-volume limits from the PODIUM_QUOTA_* deployment
// defaults alone, and GET /v1/quota reports those enforced values. Unset
// variables report 0, the unenforced budget. A positive search_qps stored on
// the bootstrap tenant's record, such as one written under multi-tenant mode,
// is ignored by both the report and the limiter. The stale-record boot sets
// PODIUM_SIGN=none because a SQLite store outside HOME refuses a signing key
// generated under HOME.
func TestHTTPAPI_QuotaReportsDeploymentDefaults(t *testing.T) {
	reg := apiReg(t)
	t.Run("set", func(t *testing.T) {
		srv := startServerArgs(t, []string{"HOME=" + t.TempDir(),
			"PODIUM_QUOTA_SEARCH_QPS=4", "PODIUM_QUOTA_MATERIALIZE_RATE=5", "PODIUM_QUOTA_AUDIT_VOLUME_PER_DAY=6"},
			"serve", "--standalone", "--layer-path", reg)
		apiWantLimits(t, apiQuotaLimits(t, srv),
			map[string]float64{"search_qps": 4, "materialize_rate": 5, "audit_volume_per_day": 6})
	})
	t.Run("unset", func(t *testing.T) {
		srv := startServerArgs(t, []string{"HOME=" + t.TempDir()},
			"serve", "--standalone", "--layer-path", reg)
		apiWantLimits(t, apiQuotaLimits(t, srv),
			map[string]float64{"search_qps": 0, "materialize_rate": 0, "audit_volume_per_day": 0})
	})
	t.Run("stale_bootstrap_record_ignored", func(t *testing.T) {
		home := t.TempDir()
		dbPath := filepath.Join(home, "podium.db")
		apiSeedBootstrapQuota(t, dbPath, store.Quota{SearchQPS: 50})
		srv := startServerArgs(t, []string{"HOME=" + home, "PODIUM_SQLITE_PATH=" + dbPath, "PODIUM_SIGN=none", "PODIUM_QUOTA_SEARCH_QPS=1"},
			"serve", "--standalone", "--layer-path", reg)
		apiWantLimits(t, apiQuotaLimits(t, srv), map[string]float64{"search_qps": 1})
		for i := 0; i < 20; i++ {
			st, body := getRaw(t, srv.BaseURL+"/v1/search_artifacts?query=test")
			if st == 429 && apiJSONObj(t, body)["code"] == "quota.search_qps_exceeded" {
				return
			}
		}
		t.Fatalf("20 immediate searches never returned quota.search_qps_exceeded; the limiter read the stored search_qps 50")
	})
}

// apiSeedBootstrapQuota creates the bootstrap tenant in the SQLite file at
// path with quota, before the binary boots over it. Boot's bootstrap is
// idempotent, so the record survives.
func apiSeedBootstrapQuota(t *testing.T, path string, quota store.Quota) {
	t.Helper()
	st, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatalf("open sqlite %s: %v", path, err)
	}
	defer func() { _ = st.Close() }()
	if err := st.CreateTenant(context.Background(), store.Tenant{
		ID: core.OrgIDForName("default"), Name: "default", Quota: quota,
	}); err != nil {
		t.Fatalf("create bootstrap tenant: %v", err)
	}
}

// ===== Undocumented endpoints & SLOs ============

// spec: http-api.md (domain analyze not explicitly documented).
func TestHTTPAPI_DomainAnalyze(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := getRaw(t, srv.BaseURL+"/v1/domain/analyze?path=finance")
	apiWantStatus(t, st, 200, "domain/analyze", body)
	if apiJSONObj(t, body)["path"] != "finance" {
		t.Fatalf("domain/analyze path != finance: %s", body)
	}
	t.Log("note: /v1/domain/analyze is implemented but not listed in the HTTP API reference")
}

// spec: http-api.md / §4.7.2 — POST/DELETE /v1/admin/grants. An
// authenticated admin grants (201) and revokes (204) the admin role; a
// verified non-admin is refused with HTTP 403 (auth.forbidden). The
// authenticated harness supplies the admin identity the
// standalone server alone cannot.
func TestHTTPAPI_AdminGrants(t *testing.T) {
	t.Parallel()
	srv := startAuthServer(t, authServerSpec{
		BootstrapAdmins: []string{"alice@acme.com"},
		Layers: []authLayer{{
			ID:         "restricted",
			Files:      map[string]string{"finance/ledger/ARTIFACT.md": authAgent("restricted ledger")},
			Visibility: authVisibility{Users: []string{"bob@acme.com"}},
		}},
	})
	adminToken := srv.adminToken("alice@acme.com")
	carolToken := srv.token(authIdentity{Sub: "carol@acme.com", Email: "carol@acme.com"})
	grantsURL := "/v1/admin/grants"

	// A verified non-admin is refused at the gate with auth.forbidden (403).
	if st, body := srv.do(http.MethodPost, grantsURL, carolToken, []byte(`{"user_id":"dave@acme.com"}`)); st != http.StatusForbidden {
		t.Errorf("non-admin grant = %d, want 403 (body=%s)", st, body)
	} else if code := authErrCode(body); code != "auth.forbidden" {
		t.Errorf("non-admin grant code = %q, want auth.forbidden", code)
	}

	// The admin grants bob: 201, echoing the granted user id.
	if st, body := srv.do(http.MethodPost, grantsURL, adminToken, []byte(`{"user_id":"bob@acme.com"}`)); st != http.StatusCreated {
		t.Fatalf("admin grant bob = %d, want 201 (body=%s)", st, body)
	}

	// The grant took effect: bob can now exercise an admin-only endpoint.
	bobToken := srv.token(authIdentity{Sub: "bob@acme.com", Email: "bob@acme.com"})
	if st, body := srv.get("/v1/admin/show-effective?user_id=carol@acme.com", bobToken); st != http.StatusOK {
		t.Errorf("granted bob show-effective = %d, want 200 (body=%s)", st, body)
	}

	// The admin revokes bob: 204.
	if st, body := srv.do(http.MethodDelete, grantsURL+"?user_id=bob@acme.com", adminToken, nil); st != http.StatusNoContent {
		t.Fatalf("admin revoke bob = %d, want 204 (body=%s)", st, body)
	}

	// After revocation bob is no longer an admin: show-effective is 403.
	if st, _ := srv.get("/v1/admin/show-effective?user_id=carol@acme.com", bobToken); st != http.StatusForbidden {
		t.Errorf("revoked bob show-effective = %d, want 403", st)
	}
}

// spec: http-api.md / §4.6.1 — GET /v1/admin/show-effective. An
// authenticated admin reads the per-layer visibility for a target
// identity, computed per target; a verified non-admin is refused with
// HTTP 403 (auth.forbidden).
func TestHTTPAPI_AdminShowEffective(t *testing.T) {
	t.Parallel()
	srv := startAuthServer(t, authServerSpec{
		BootstrapAdmins: []string{"alice@acme.com"},
		Layers: []authLayer{{
			ID:         "restricted",
			Files:      map[string]string{"finance/ledger/ARTIFACT.md": authAgent("restricted ledger")},
			Visibility: authVisibility{Users: []string{"bob@acme.com"}},
		}},
	})
	adminToken := srv.adminToken("alice@acme.com")
	carolToken := srv.token(authIdentity{Sub: "carol@acme.com", Email: "carol@acme.com"})

	// The admin reads the per-layer view for bob: the restricted layer is
	// visible because bob is in its user list.
	st, body := srv.get("/v1/admin/show-effective?user_id=bob@acme.com", adminToken)
	apiWantStatus(t, st, 200, "admin show-effective bob", body)
	var eff struct {
		UserID string `json:"user_id"`
		Layers []struct {
			LayerID string `json:"layer_id"`
			Visible bool   `json:"visible"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(body, &eff); err != nil {
		t.Fatalf("decode show-effective: %v (body=%s)", err, body)
	}
	if eff.UserID != "bob@acme.com" {
		t.Errorf("show-effective user_id = %q, want bob@acme.com", eff.UserID)
	}
	var sawRestricted, restrictedVisible bool
	for _, l := range eff.Layers {
		if l.LayerID == "restricted" {
			sawRestricted = true
			restrictedVisible = l.Visible
		}
	}
	if !sawRestricted {
		t.Fatalf("show-effective missing the restricted layer: %s", body)
	}
	if !restrictedVisible {
		t.Errorf("restricted layer not visible to its listed user bob: %s", body)
	}

	// The same diagnostic for carol, who is not listed, reports the restricted
	// layer as not visible, confirming the view is computed per target.
	st, body = srv.get("/v1/admin/show-effective?user_id=carol@acme.com", adminToken)
	apiWantStatus(t, st, 200, "admin show-effective carol", body)
	eff.Layers = nil
	if err := json.Unmarshal(body, &eff); err != nil {
		t.Fatalf("decode show-effective (carol): %v (body=%s)", err, body)
	}
	for _, l := range eff.Layers {
		if l.LayerID == "restricted" && l.Visible {
			t.Errorf("restricted layer visible to non-listed carol: %s", body)
		}
	}

	// A verified non-admin is refused at the gate with auth.forbidden (403).
	if st, b := srv.get("/v1/admin/show-effective?user_id=bob@acme.com", carolToken); st != http.StatusForbidden {
		t.Errorf("non-admin show-effective = %d, want 403 (body=%s)", st, b)
	} else if code := authErrCode(b); code != "auth.forbidden" {
		t.Errorf("non-admin show-effective code = %q, want auth.forbidden", code)
	}
}

// spec: http-api.md / §13.8 — the registry exposes a Prometheus /metrics route.
func TestHTTPAPI_Metrics(t *testing.T) {
	srv := startServer(t, apiReg(t))
	assertMetricsScrape(t, srv.BaseURL)
}

// spec: http-api.md § SLO targets — load_domain p99.
func TestHTTPAPI_SLOLoadDomain(t *testing.T) {
	t.Skip("SLO p99 latency is a benchmark concern; covered by test/bench/latency_test.go rather than the doc e2e suite")
}

// spec: http-api.md § SLO targets — load_artifact p99.
func TestHTTPAPI_SLOLoadArtifact(t *testing.T) {
	t.Skip("SLO p99 latency is a benchmark concern; covered by test/bench/latency_test.go rather than the doc e2e suite")
}

// Spec: §4.7.4, §13.4 — "When the manifest sets replaced_by:, every load of
// the artifact returns the upgrade target." A SQLite-backed registry derives
// it from the admitted manifest, so a load of an artifact that is not
// deprecated returns its declared replaced_by on the single load and on the
// batch item, with no deprecation warning.
func TestHTTPAPI_LoadNonDeprecatedArtifactReturnsReplacedBy(t *testing.T) {
	srv := startServer(t, writeRegistry(t, map[string]string{
		"finance/live/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\nreplaced_by: finance/next\ndescription: A live artifact that already names its successor for callers here.\n---\n\nLive body.\n",
	}))
	st, body := getRaw(t, srv.BaseURL+"/v1/load_artifact?id=finance/live")
	apiWantStatus(t, st, 200, "load_artifact non-deprecated", body)
	m := apiJSONObj(t, body)
	if m["replaced_by"] != "finance/next" || m["deprecation_warning"] != nil {
		t.Errorf("load_artifact replaced_by = %v, deprecation_warning = %v; want finance/next and none", m["replaced_by"], m["deprecation_warning"])
	}

	resp, err := http.Post(srv.BaseURL+"/v1/artifacts:batchLoad", "application/json", strings.NewReader(`{"ids":["finance/live"]}`))
	if err != nil {
		t.Fatalf("POST batchLoad: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var items []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&items); err != nil || len(items) != 1 {
		t.Fatalf("decode batchLoad: %v (%d items)", err, len(items))
	}
	if items[0]["replaced_by"] != "finance/next" || items[0]["deprecation_warning"] != nil {
		t.Errorf("batch item replaced_by = %v, deprecation_warning = %v; want finance/next and none", items[0]["replaced_by"], items[0]["deprecation_warning"])
	}
}

// spec: http-api.md § load_artifact — deprecated/replaced_by fields.
func TestHTTPAPI_DeprecatedFields(t *testing.T) {
	srv := startServer(t, apiReg(t))
	st, body := getRaw(t, srv.BaseURL+"/v1/load_artifact?id=finance/old")
	apiWantStatus(t, st, 200, "load_artifact deprecated", body)
	m := apiJSONObj(t, body)
	// Deprecated artifacts are still served, with deprecated=true.
	if m["deprecated"] != true {
		t.Fatalf("deprecated=%v, want true", m["deprecated"])
	}
	// replaced_by is preserved in the raw frontmatter blob and also surfaces as
	// the structured top-level field. The store schema has no replaced_by column,
	// so the §13.4 stored-row admission check derives it from the admitted
	// frontmatter for the SQL backends, satisfying the §4.7.4 documented
	// round-trip.
	fm, _ := m["frontmatter"].(string)
	if !strings.Contains(fm, "replaced_by: finance/run") {
		t.Fatalf("frontmatter does not preserve replaced_by: %q", fm)
	}
	if m["replaced_by"] != "finance/run" {
		t.Errorf("structured replaced_by = %v, want finance/run (the §4.7.4 upgrade target round-trips)", m["replaced_by"])
	}
	if dw, _ := m["deprecation_warning"].(string); !strings.Contains(dw, "finance/run") {
		t.Errorf("deprecation_warning = %q does not name the replaced_by target", dw)
	}
}
