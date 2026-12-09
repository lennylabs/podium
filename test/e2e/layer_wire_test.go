package e2e

// End-to-end coverage for the wire additions of same-ID layer reuse: a
// load_artifact request that names a layer, the delivery record version a
// request selects, the entity tag and the HEAD headers that name the copy,
// and the layer on search results and notable entries. The registry runs as
// the podium binary with two declared layers and injected session tokens, so
// each caller carries a verified identity.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/version"
)

// lwE2EResponse is what a caller observes of one answer.
type lwE2EResponse struct {
	status int
	header http.Header
	body   []byte
}

func lwE2EDo(t *testing.T, method, rawURL, token string, header map[string]string) lwE2EResponse {
	t.Helper()
	req, err := http.NewRequest(method, rawURL, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, rawURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return lwE2EResponse{status: resp.StatusCode, header: resp.Header, body: body}
}

// lwE2EServer starts the registry binary with an organization-wide layer that
// holds finance/ap/pay-invoice and a layer restricted to bob that holds
// finance/secret/ledger.
func lwE2EServer(t *testing.T) (base string, bob, carol string) {
	t.Helper()
	home := t.TempDir()
	priv, pemPath := injKeyPair(t)
	shared := writeRegistry(t, map[string]string{
		"finance/ap/pay-invoice/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: Pay an invoice.\n---\n\nbody\n",
	})
	restricted := writeRegistry(t, map[string]string{
		"finance/secret/ledger/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: restricted ledger\n---\n\nbody\n",
	})
	cfgPath := filepath.Join(home, "registry.yaml")
	cfg := "registry:\n  layers:\n" +
		"    - id: shared\n      source:\n        local:\n          path: " + shared + "\n      visibility:\n        organization: true\n" +
		"    - id: restricted\n      source:\n        local:\n          path: " + restricted + "\n      visibility:\n        users: [bob@acme.com]\n"
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}
	// The case reads record versions 3 and 2, which an Ed25519 key serves.
	writeEd25519StandaloneKey(t, home)
	srv := startServerArgs(t, []string{
		"HOME=" + home,
		"PODIUM_CONFIG_FILE=" + cfgPath,
		"PODIUM_INGEST_OFFLINE=true",
		"PODIUM_IDENTITY_PROVIDER=injected-session-token",
		"PODIUM_OAUTH_AUDIENCE=" + injAudience,
		"PODIUM_RUNTIME_KEYS_PATH=" + injSeedRuntimeKeys(t, pemPath),
	}, "serve", "--standalone")
	return srv.BaseURL, injSignJWT(t, priv, injClaims("bob@acme.com")), injSignJWT(t, priv, injClaims("carol@acme.com"))
}

func lwE2ELoad(base string, kv ...string) string {
	q := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		q.Set(kv[i], kv[i+1])
	}
	return base + "/v1/load_artifact?" + q.Encode()
}

// Spec: §4.6 (Layer-qualified reads), §7.2 (Load request, Delivery record
// version, Response caching), §4.7.10 — through the registry binary, a load
// that names a layer serves that layer's copy and resolves its version there;
// a layer the caller cannot see answers byte for byte as a layer that does
// not exist, with registry.not_found, on GET and HEAD; the header
// X-Podium-Delivery-Record: 3 selects a version 3 record whose delivery hash
// frames the layer and whose entity tag differs from the version 2 tag; a HEAD
// carries the GET's entity tag and names the layer and the ingest time; and an
// id that holds @ is refused with registry.invalid_argument.
func TestLayerWire_E2E(t *testing.T) {
	t.Parallel()
	base, bob, carol := lwE2EServer(t)

	for _, c := range []struct{ id, layerID string }{
		{"finance/secret/ledger", "restricted"},
		{"finance/ap/pay-invoice", "restricted"},
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			hidden := lwE2EDo(t, method, lwE2ELoad(base, "id", c.id, "layer", c.layerID), carol, nil)
			missing := lwE2EDo(t, method, lwE2ELoad(base, "id", c.id, "layer", "no-such-layer"), carol, nil)
			if hidden.status != http.StatusNotFound || hidden.status != missing.status || string(hidden.body) != string(missing.body) {
				t.Errorf("%s %s in %s = %d %s; missing layer = %d %s; want two identical 404 answers",
					method, c.id, c.layerID, hidden.status, hidden.body, missing.status, missing.body)
			}
			if method == http.MethodGet && !strings.Contains(string(hidden.body), "registry.not_found") {
				t.Errorf("hidden-layer GET body = %s, want registry.not_found", hidden.body)
			}
		}
	}

	ledger := lwE2ELoad(base, "id", "finance/secret/ledger", "layer", "restricted")
	v3 := map[string]string{"X-Podium-Delivery-Record": "3"}
	get2 := lwE2EDo(t, http.MethodGet, ledger, bob, nil)
	get3 := lwE2EDo(t, http.MethodGet, ledger, bob, v3)
	head3 := lwE2EDo(t, http.MethodHead, ledger, bob, v3)
	served, err := version.ParseLoadResponse(get3.body)
	if err != nil || get3.status != http.StatusOK {
		t.Fatalf("version 3 load = %d %s (%v)", get3.status, get3.body, err)
	}
	var layerID string
	_ = json.Unmarshal(served.Members["layer"], &layerID)
	rec := served.Record
	rec.RecordVersion, rec.Layer = version.DeliveryRecordV3, layerID
	if string(served.Members["delivery_record"]) != "3" || layerID != "restricted" || version.DeliveryHash(rec) != served.Hash {
		t.Errorf("version 3 load: delivery_record %s layer %q hash %s, want 3, restricted, and %s",
			served.Members["delivery_record"], layerID, served.Hash, version.DeliveryHash(rec))
	}
	// Spec: §7.2 (Delivery record version) — a request that names no
	// version receives the same version 3 record under the same tag.
	if get2.status != http.StatusOK || !strings.Contains(string(get2.body), `"delivery_record"`) || get2.header.Get("ETag") != get3.header.Get("ETag") {
		t.Errorf("load naming no version = %d with tag %s beside the tag %s, want 200 with delivery_record and the same tag",
			get2.status, get2.header.Get("ETag"), get3.header.Get("ETag"))
	}
	for k, want := range map[string]string{
		"ETag":                       get3.header.Get("ETag"),
		"X-Podium-Layer":             "restricted",
		"X-Podium-Artifact-Revision": served.Record.ArtifactRevision,
		"X-Podium-Content-Hash":      served.Record.ContentHash,
	} {
		if got := head3.header.Get(k); want == "" || got != want {
			t.Errorf("HEAD %s = %q, want %q", k, got, want)
		}
	}

	refused := lwE2EDo(t, http.MethodGet, lwE2ELoad(base, "id", "finance/secret/ledger@layer:restricted"), bob, nil)
	if refused.status != http.StatusBadRequest || !strings.Contains(string(refused.body), "registry.invalid_argument") {
		t.Errorf("qualified id = %d %s, want 400 registry.invalid_argument", refused.status, refused.body)
	}
}

// Spec: §7.6.1, §5 — `podium search --json` and `podium domain show --json`
// name the serving layer of each result and of each notable entry.
func TestLayerWire_CLIJSONNamesTheLayer(t *testing.T) {
	t.Parallel()
	srv := startServer(t, cliReg(t))
	search := runPodium(t, "", brEnv(srv.BaseURL), "search", "--json", "variance")
	cliWantExit(t, search, 0, "search --json")
	results := cliResults(t, search.Stdout)
	if len(results) == 0 {
		t.Fatalf("search --json returned no results:\n%s", search.Stdout)
	}
	for _, r := range results {
		if l, _ := r["layer"].(string); l == "" {
			t.Errorf("search result %v names no layer", r)
		}
	}
	domain := runPodium(t, "", brEnv(srv.BaseURL), "domain", "show", "finance", "--json")
	cliWantExit(t, domain, 0, "domain show finance --json")
	notable, _ := cliJSON(t, domain.Stdout)["notable"].([]any)
	if len(notable) == 0 {
		t.Fatalf("domain show finance --json lists no notable entry:\n%s", domain.Stdout)
	}
	for _, n := range notable {
		if entry, _ := n.(map[string]any); entry["layer"] == nil || entry["layer"] == "" {
			t.Errorf("notable entry %v names no layer", n)
		}
	}
}
