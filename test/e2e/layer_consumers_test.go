package e2e

// End-to-end coverage for the consumers of same-ID layer reuse: podium sync,
// podium artifact show, podium verify, and podium-mcp, each run as its
// binary. One registry is the podium binary with two declared layers and
// injected session tokens, a 0.8.0 registry that serves version 3 records.
// The other is a stub that answers as a release before 0.8.0: it ignores the
// layer parameter and the X-Podium-Delivery-Record header and serves version
// 2 records.

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	stdsync "sync"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/version"
)

// lcE2EServer starts the registry binary with the two layers of
// lwE2EServer and returns its URL, its home directory, which holds the
// registry signing key, and bob's token. The registry generates its key, an
// ML-DSA-87 key, and serves record version 4.
func lcE2EServer(t *testing.T) (base, home, bob string) {
	t.Helper()
	return lcE2EServerIn(t, t.TempDir())
}

// lcE2EEd25519Server is lcE2EServer on an Ed25519 registry key, for a case
// about record version 3 or 2 or about an envelope over the content hash.
func lcE2EEd25519Server(t *testing.T) (base, home, bob string) {
	t.Helper()
	home = t.TempDir()
	writeEd25519StandaloneKey(t, home)
	return lcE2EServerIn(t, home)
}

// lcE2EServerIn is lcE2EServer on the given home directory.
func lcE2EServerIn(t *testing.T, home string) (string, string, string) {
	t.Helper()
	priv, pemPath := injKeyPair(t)
	shared := writeRegistry(t, map[string]string{
		"finance/ap/pay-invoice/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: Pay an invoice.\n---\n\nbody\n",
	})
	restricted := writeRegistry(t, map[string]string{
		"finance/secret/ledger/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: restricted ledger\n---\n\nledger body\n",
	})
	cfgPath := filepath.Join(home, "registry.yaml")
	cfg := "registry:\n  layers:\n" +
		"    - id: shared\n      source:\n        local:\n          path: " + shared + "\n      visibility:\n        organization: true\n" +
		"    - id: restricted\n      source:\n        local:\n          path: " + restricted + "\n      visibility:\n        users: [bob@acme.com]\n"
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}
	srv := startServerArgs(t, []string{
		"HOME=" + home,
		"PODIUM_CONFIG_FILE=" + cfgPath,
		"PODIUM_INGEST_OFFLINE=true",
		"PODIUM_IDENTITY_PROVIDER=injected-session-token",
		"PODIUM_OAUTH_AUDIENCE=" + injAudience,
		"PODIUM_RUNTIME_KEYS_PATH=" + injSeedRuntimeKeys(t, pemPath),
	}, "serve", "--standalone")
	return srv.BaseURL, home, injSignJWT(t, priv, injClaims("bob@acme.com"))
}

// lcClientEnv is the environment of a CLI or podium-mcp process that acts as
// bob and verifies delivery signatures under the registry's key.
func lcClientEnv(t *testing.T, home, bob string, extra ...string) []string {
	t.Helper()
	return append([]string{
		"HOME=" + t.TempDir(),
		"PODIUM_SESSION_TOKEN=" + bob,
		"PODIUM_IDENTITY_PROVIDER=injected-session-token",
		"PODIUM_SIGN_KEY_PATH=" + filepath.Join(home, ".podium", "standalone", "registry-signing.key"),
	}, extra...)
}

// lcLegacyRegistry is a stub registry of a release before 0.8.0: its sync
// manifest names the layer, and every load is answered with a version 2
// record whatever layer or record version the request names, signed under a
// registry-managed key whose public half it returns base64-encoded for
// PODIUM_SIGNATURE_VERIFY_KEY.
func lcLegacyRegistry(t *testing.T) (string, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/sync/manifest":
			_, _ = w.Write([]byte(`{"artifacts":[{"id":"team/glossary","type":"agent","version":"1.0.0","layer":"team"}]}`))
		case "/v1/load_artifact":
			fm := "---\ntype: agent\nversion: 1.0.0\ndescription: glossary\n---\n\nglossary body\n"
			resp := testharness.SealDelivery(map[string]any{
				"id": "team/glossary", "type": "agent", "version": "1.0.0", "layer": "team",
				"content_hash": "sha256:" + version.CanonicalContentHash([]byte(fm), nil, nil),
				"frontmatter":  fm, "manifest_body": "glossary body\n",
			})
			if sig, err := (sign.RegistryManagedKey{PrivateKey: sign.PrivateKey(priv)}).Sign(r.Context(), resp["delivery_hash"].(string)); err == nil {
				resp["delivery_signature"] = sig
			}
			_ = json.NewEncoder(w).Encode(resp)
		default:
			http.Error(w, `{"code":"registry.not_found","message":"x"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, base64.StdEncoding.EncodeToString(pub)
}

// Spec: §7.5, §7.5.1, §7.5.3, §4.7.10 — podium sync loads each manifest entry
// by its layer and records the layer in the lock; a qualified include selects
// the named layer's copy; a qualified exclude and an invalid layer
// verification setting exit 2 before the run writes anything.
func TestLayerConsumers_Sync_E2E(t *testing.T) {
	t.Parallel()
	base, home, bob := lcE2EServer(t)
	env := lcClientEnv(t, home, bob)
	target := t.TempDir()
	res := runPodium(t, "", env, "sync", "--registry", base, "--target", target, "--harness", "none")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	lock := readFile(t, filepath.Join(target, ".podium", "sync.lock"))
	for _, want := range []string{"layer: shared", "layer: restricted"} {
		if !strings.Contains(lock, want) {
			t.Errorf("lock lacks %q:\n%s", want, lock)
		}
	}
	scoped := t.TempDir()
	res = runPodium(t, "", env, "sync", "--registry", base, "--target", scoped, "--harness", "none",
		"--include", "finance/**@layer:restricted", "--dry-run", "--json")
	if res.Exit != 0 || !strings.Contains(res.Stdout, "finance/secret/ledger") || strings.Contains(res.Stdout, "pay-invoice") {
		t.Errorf("qualified include exit=%d stdout=%s stderr=%s, want the restricted copy alone", res.Exit, res.Stdout, res.Stderr)
	}
	res = runPodium(t, "", env, "sync", "--registry", base, "--target", t.TempDir(), "--harness", "none",
		"--exclude", "finance/**@layer:restricted")
	if res.Exit != 2 || !strings.Contains(res.Stderr, "config.invalid") {
		t.Errorf("qualified exclude exit=%d stderr=%s, want 2 and config.invalid", res.Exit, res.Stderr)
	}
	bad := t.TempDir()
	res = runPodium(t, "", lcClientEnv(t, home, bob, "PODIUM_REQUIRE_LAYER_VERIFICATION=sometimes"),
		"sync", "--registry", base, "--target", bad, "--harness", "none")
	if res.Exit != 2 || !strings.Contains(res.Stderr, "PODIUM_REQUIRE_LAYER_VERIFICATION") {
		t.Errorf("invalid setting exit=%d stderr=%s, want 2 naming the variable", res.Exit, res.Stderr)
	}
	if _, err := os.Stat(filepath.Join(bad, ".podium", "sync.lock")); err == nil {
		t.Error("a sync with an invalid setting wrote a lock")
	}
	res = runPodium(t, "", lcClientEnv(t, home, bob, "PODIUM_REQUIRE_LAYER_VERIFICATION=true"),
		"sync", "--registry", base, "--target", t.TempDir(), "--harness", "none")
	if res.Exit != 0 {
		t.Errorf("sync under true against a 0.8.0 registry exit=%d stderr=%s", res.Exit, res.Stderr)
	}
}

// Spec: §7.5.5, §7.5 — podium sync override --add <id>@layer:<layer-ref>
// records the layer on the toggle, and a later sync that serves the ID from
// another layer than the lock records prints the layer-change line.
func TestLayerConsumers_OverrideAndLayerChange_E2E(t *testing.T) {
	t.Parallel()
	base, home, bob := lcE2EServer(t)
	env := lcClientEnv(t, home, bob)
	target := t.TempDir()
	if res := runPodium(t, "", env, "sync", "--registry", base, "--target", target, "--harness", "none",
		"--include", "finance/ap/**"); res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	res := runPodium(t, target, env, "sync", "override", "--registry", base, "--target", target, "--harness", "none",
		"--add", "finance/secret/ledger@layer:restricted")
	if res.Exit != 0 || !strings.Contains(res.Stdout, "finance/secret/ledger@layer:restricted") {
		t.Fatalf("override exit=%d stdout=%s stderr=%s", res.Exit, res.Stdout, res.Stderr)
	}
	lock := readFile(t, filepath.Join(target, ".podium", "sync.lock"))
	if !strings.Contains(lock, "layer: restricted") {
		t.Errorf("lock lacks the toggle's layer:\n%s", lock)
	}
	if res := runPodium(t, target, env, "sync", "override", "--target", target, "--remove", "finance/secret/ledger@layer:restricted"); res.Exit == 0 {
		t.Errorf("a qualified --remove exited 0: %s", res.Stderr)
	}
	// Rewrite the lock so it records another layer for the ID; the next
	// sync reports the move between copies on standard error.
	if err := os.WriteFile(filepath.Join(target, ".podium", "sync.lock"),
		[]byte(strings.ReplaceAll(lock, "layer: shared", "layer: team-finance")), 0o644); err != nil {
		t.Fatal(err)
	}
	res = runPodium(t, "", env, "sync", "--registry", base, "--target", target, "--harness", "none", "--include", "finance/ap/**")
	if res.Exit != 0 || !strings.Contains(res.Stderr, "finance/ap/pay-invoice: served from shared (was team-finance)") {
		t.Errorf("sync exit=%d stderr=%s, want the layer-change line", res.Exit, res.Stderr)
	}
}

// Spec: §7.6.1, §4.7.9, §4.7.10 — podium artifact show --layer loads that
// layer's copy and prints the layer line; podium verify asks for a version 3
// record, binds it under require_layer_verification true, and exits 2 on an
// invalid value before the request.
func TestLayerConsumers_ShowAndVerify_E2E(t *testing.T) {
	t.Parallel()
	base, home, bob := lcE2EServer(t)
	env := lcClientEnv(t, home, bob)
	res := runPodium(t, "", env, "artifact", "show", "--registry", base, "--layer", "restricted", "finance/secret/ledger")
	if res.Exit != 0 || !strings.Contains(res.Stderr, "layer: restricted") {
		t.Errorf("show exit=%d stderr=%s, want the layer line", res.Exit, res.Stderr)
	}
	res = runPodium(t, "", lcClientEnv(t, home, bob, "PODIUM_REQUIRE_LAYER_VERIFICATION=true"),
		"verify", "--registry", base, "finance/secret/ledger")
	if res.Exit != 0 || !strings.Contains(res.Stdout, "request binding: ok") {
		t.Errorf("verify under true exit=%d stdout=%s stderr=%s", res.Exit, res.Stdout, res.Stderr)
	}
	res = runPodium(t, "", lcClientEnv(t, home, bob, "PODIUM_REQUIRE_LAYER_VERIFICATION=1"),
		"verify", "--registry", base, "finance/secret/ledger")
	if res.Exit != 2 {
		t.Errorf("verify with an invalid setting exit=%d stderr=%s, want 2", res.Exit, res.Stderr)
	}
}

// Spec: §5 (Layer in load_artifact), §6.2, §6.4, §4.7.10 — podium-mcp
// forwards the layer argument, refuses one that is not a string, answers a
// named load from that layer rather than the workspace overlay, and returns
// the serving layer; with
// --require-layer-verification set to a value other than true or false it
// refuses to start.
func TestLayerConsumers_MCP_E2E(t *testing.T) {
	t.Parallel()
	base, home, bob := lcE2EServer(t)
	env := lcClientEnv(t, home, bob, "PODIUM_REGISTRY="+base, "PODIUM_CACHE_DIR="+t.TempDir(), "PODIUM_HARNESS=none")
	res := mcpExec(t, env,
		toolCall(1, "load_artifact", map[string]any{"id": "finance/secret/ledger", "layer": "restricted"}),
		toolCall(2, "load_artifact", map[string]any{"id": "finance/ap/pay-invoice"}),
		toolCall(3, "load_artifact", map[string]any{"id": "finance/ap/pay-invoice", "layer": "restricted"}))
	if got := rpcResult(t, res.Stdout, 1); got["layer"] != "restricted" {
		t.Errorf("named load = %v, want layer restricted", got)
	}
	if got := rpcResult(t, res.Stdout, 2); got["layer"] != "shared" {
		t.Errorf("bare load = %v, want layer shared", got)
	}
	if got := rpcResult(t, res.Stdout, 3); got["code"] != "registry.not_found" {
		t.Errorf("load from a layer without the copy = %v, want registry.not_found", got)
	}
	// Spec: §5 (Layer in load_artifact) — a layer argument that is not a
	// string is refused rather than sent as its printed form.
	typed := mcpExec(t, env,
		toolCall(1, "load_artifact", map[string]any{"id": "finance/secret/ledger", "layer": 5}),
		toolCall(2, "load_artifact", map[string]any{"id": "finance/secret/ledger", "layer": []string{"restricted"}}))
	for id := 1; id <= 2; id++ {
		if got := rpcResult(t, typed.Stdout, id); got["code"] != "registry.invalid_argument" {
			t.Errorf("non-string layer call %d = %v, want registry.invalid_argument", id, got)
		}
	}
	// Spec: §6.4 — with the workspace overlay holding the ID, a bare load is
	// answered by the overlay, and a load that names a layer by that
	// layer's copy.
	overlay := writeRegistry(t, map[string]string{
		"finance/secret/ledger/ARTIFACT.md": agentArtifact("overlay ledger"),
	})
	withOverlay := mcpExec(t, append(env, "PODIUM_OVERLAY_PATH="+overlay),
		toolCall(1, "load_artifact", map[string]any{"id": "finance/secret/ledger"}),
		toolCall(2, "load_artifact", map[string]any{"id": "finance/secret/ledger", "layer": "restricted"}))
	if got := rpcResult(t, withOverlay.Stdout, 1); got["layer"] != "overlay" {
		t.Errorf("bare load with the overlay = %v, want the overlay copy", got)
	}
	if got := rpcResult(t, withOverlay.Stdout, 2); got["layer"] != "restricted" {
		t.Errorf("named load with the overlay = %v, want the restricted copy", got)
	}
	bad := mcpExec(t, append(env, "PODIUM_REQUIRE_LAYER_VERIFICATION=yes"), toolCall(1, "load_artifact", map[string]any{"id": "x"}))
	if bad.Exit != 2 || !strings.Contains(bad.Stderr, "layer verification setting must be true | false") {
		t.Errorf("invalid setting exit=%d stderr=%s, want a refused start", bad.Exit, bad.Stderr)
	}
}

// Spec: §4.7.10 (Record version negotiation, Layer verification setting),
// §7.5 — against a registry before 0.8.0, podium-mcp accepts the version 2
// record of a bare load under the default setting and refuses it under true,
// podium verify binds it under the default, and podium sync, which names the
// manifest entry's layer implicitly, writes it under the manifest's layer and
// records no record version floor.
func TestLayerConsumers_AgainstPre080Registry_E2E(t *testing.T) {
	t.Parallel()
	legacy, legacyKey := lcLegacyRegistry(t)
	base := []string{"HOME=" + t.TempDir(), "PODIUM_REGISTRY=" + legacy, "PODIUM_VERIFY_SIGNATURES=never", "PODIUM_HARNESS=none"}
	ok := mcpExec(t, append(base, "PODIUM_CACHE_DIR="+t.TempDir()), toolCall(1, "load_artifact", map[string]any{"id": "team/glossary"}))
	if got := rpcResult(t, ok.Stdout, 1); got["manifest_body"] != "glossary body\n" {
		t.Errorf("default setting = %v, want the version 2 record", got)
	}
	strict := mcpExec(t, append(base, "PODIUM_CACHE_DIR="+t.TempDir(), "PODIUM_REQUIRE_LAYER_VERIFICATION=true"),
		toolCall(1, "load_artifact", map[string]any{"id": "team/glossary"}))
	got := rpcResult(t, strict.Stdout, 1)
	details, _ := got["details"].(map[string]any)
	if got["code"] != "materialize.request_mismatch" || details["constraint"] != "delivery_record" || details["served"] != float64(2) {
		t.Errorf("true = %v, want request_mismatch (delivery_record) served 2", got)
	}
	target := t.TempDir()
	res := runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_VERIFY_SIGNATURES=never"},
		"sync", "--registry", legacy, "--target", target, "--harness", "none")
	if res.Exit != 0 {
		t.Errorf("sync exit=%d stderr=%s, want the version 2 record written", res.Exit, res.Stderr)
	}
	lock := readFile(t, filepath.Join(target, ".podium", "sync.lock"))
	if !strings.Contains(lock, "layer: team") || strings.Contains(lock, "delivery_record") {
		t.Errorf("lock = %s, want the manifest's layer and no floor", lock)
	}
	res = runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_SIGNATURE_VERIFY_KEY=" + legacyKey}, "verify", "--registry", legacy, "team/glossary")
	if res.Exit != 0 || !strings.Contains(res.Stdout, "request binding: ok") {
		t.Errorf("verify stdout=%s stderr=%s, want the binding to pass under the default", res.Stdout, res.Stderr)
	}
}

// Spec: §4.7.10 (Record version negotiation) — a client of a release before
// 0.8.0 sends no X-Podium-Delivery-Record header, and a registry whose signing
// key is Ed25519 answers it with a version 2 record that the version 2
// serialization verifies.
func TestLayerConsumers_Pre080ClientAgainstRegistry_E2E(t *testing.T) {
	t.Parallel()
	base, _, bob := lcE2EEd25519Server(t)
	resp := lwE2EDo(t, http.MethodGet, lwE2ELoad(base, "id", "finance/ap/pay-invoice"), bob, nil)
	served, err := version.ParseLoadResponse(resp.body)
	if err != nil || resp.status != http.StatusOK {
		t.Fatalf("load = %d %s (%v)", resp.status, resp.body, err)
	}
	if served.Record.RecordVersion != version.DeliveryRecordV2 || version.DeliveryHash(served.Record) != served.Hash {
		t.Errorf("record version %d, hash %s; want a version 2 record whose hash verifies", served.Record.RecordVersion, served.Hash)
	}
}

// lcMixedRegistry is a stub registry whose sync manifest lists legacy/a and
// modern/b. It answers a load as a 0.8.0 registry does when v3 reports true
// for the ID and the number of sync manifests served so far, and otherwise
// with a version 2 record whatever the request asks for, as a request whose
// header a party on the path removed is answered.
func lcMixedRegistry(t *testing.T, v3 func(id string, manifests int) bool) string {
	t.Helper()
	var mu stdsync.Mutex
	manifests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/v1/sync/manifest":
			manifests++
			_, _ = w.Write([]byte(`{"artifacts":[{"id":"legacy/a","type":"agent","version":"1.0.0","layer":"team"},{"id":"modern/b","type":"agent","version":"1.0.0","layer":"team"}]}`))
		case "/v1/load_artifact":
			id := r.URL.Query().Get("id")
			fm := "---\ntype: agent\nversion: 1.0.0\ndescription: " + id + "\n---\n\nbody\n"
			resp := map[string]any{
				"id": id, "type": "agent", "version": "1.0.0", "layer": "team",
				"content_hash": "sha256:" + version.CanonicalContentHash([]byte(fm), nil, nil),
				"frontmatter":  fm, "manifest_body": "body\n",
			}
			if v3(id, manifests) {
				testharness.NegotiateDelivery(r.Header, resp, "team")
			}
			_ = json.NewEncoder(w).Encode(testharness.SealDelivery(resp))
		default:
			http.Error(w, `{"code":"registry.not_found","message":"x"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// Spec: §7.5 (Record version floor), §7.5.3, §6.10 — through the podium
// binary: a materialization that loads a version 3 record refuses the
// version 2 record it also loads and writes nothing; a --config run whose
// earlier target receives only version 2 writes it, and its later target
// writes its version 3 record and records the floor; that target then
// refuses a version 2 record of an ID it does not hold, until the operator
// removes the top-level member, after which the entries are unchanged and
// the version 2 record is written.
// Matrix: §6.10 (materialize.request_mismatch)
func TestLayerConsumers_RecordVersionFloor_E2E(t *testing.T) {
	t.Parallel()
	env := []string{"HOME=" + t.TempDir(), "PODIUM_VERIFY_SIGNATURES=never"}
	// Every load of modern/b is answered with version 3, and every load of
	// legacy/a with version 2.
	perID := lcMixedRegistry(t, func(id string, _ int) bool { return id == "modern/b" })
	fresh := t.TempDir()
	res := runPodium(t, "", env, "sync", "--registry", perID, "--target", fresh, "--harness", "none")
	if res.Exit != 1 || !strings.Contains(res.Stderr, "served version 3 to other requests of this materialization") {
		t.Errorf("mixed sync exit=%d stderr=%s, want 1 with the in-materialization message", res.Exit, res.Stderr)
	}
	if entries, _ := os.ReadDir(fresh); len(entries) != 0 {
		t.Errorf("the refused sync wrote %v", entries)
	}

	// The first materialization's requests all lose the header; every later
	// one is answered with version 3.
	mixed := lcMixedRegistry(t, func(_ string, manifests int) bool { return manifests > 1 })
	ws := t.TempDir()
	early, late := filepath.Join(ws, "early"), filepath.Join(ws, "late")
	cfg := writeWorkspaceConfig(t, ws, "defaults:\n  registry: "+mixed+"\ntargets:\n"+
		"  - id: early\n    kind: workspace\n    harness: none\n    target: "+early+"\n    include: [legacy/a]\n"+
		"  - id: late\n    kind: workspace\n    harness: none\n    target: "+late+"\n    include: [modern/b]\n")
	res = runPodium(t, "", env, "sync", "--config", cfg)
	if res.Exit != 0 {
		t.Fatalf("--config exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	if lock := readFile(t, filepath.Join(early, ".podium", "sync.lock")); !strings.Contains(lock, "legacy/a") || strings.Contains(lock, "delivery_record") {
		t.Errorf("early lock = %s, want legacy/a and no floor", lock)
	}
	lateLock := filepath.Join(late, ".podium", "sync.lock")
	if lock := readFile(t, lateLock); !strings.Contains(lock, "modern/b") || !strings.Contains(lock, "delivery_record: 3") || strings.Contains(lock, "legacy/a") {
		t.Errorf("late lock = %s, want modern/b and the floor", lock)
	}

	// Against a registry that answers every load with version 2, the floor
	// refuses legacy/a, which the target does not hold.
	legacyOnly := lcMixedRegistry(t, func(string, int) bool { return false })
	res = runPodium(t, "", env, "sync", "--registry", legacyOnly, "--target", late, "--harness", "none", "--include", "legacy/a")
	if res.Exit != 1 || !strings.Contains(res.Stderr, "version 3 record floor") || !strings.Contains(res.Stderr, "delivery_record") {
		t.Errorf("floor sync exit=%d stderr=%s, want 1 with the floor message", res.Exit, res.Stderr)
	}
	held := readFile(t, lateLock)
	removed := strings.Replace(held, "delivery_record: 3\n", "", 1)
	if err := os.WriteFile(lateLock, []byte(removed), 0o644); err != nil {
		t.Fatal(err)
	}
	res = runPodium(t, "", env, "sync", "--registry", legacyOnly, "--target", late, "--harness", "none", "--include", "legacy/a")
	if res.Exit != 0 {
		t.Errorf("sync after removing the floor exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	if lock := readFile(t, lateLock); !strings.Contains(lock, "legacy/a") || strings.Contains(lock, "delivery_record") {
		t.Errorf("lock after the recovery = %s, want legacy/a and no floor", lock)
	}
}

// Spec: §4.2 (Layer-qualified references), §4.7.9, §4.7.10 (Record version
// negotiation) — podium verify <id>@layer:<layer-ref> reads that layer's copy
// and binds the record to that layer: the restricted layer's copy passes, an
// ID the named layer does not hold fails, a pin is refused before the request
// with materialize.request_mismatch, and against a registry before 0.8.0 the
// version 2 record of a qualified argument is refused although the default
// setting accepts it for a bare one.
// Matrix: §6.10 (materialize.request_mismatch)
func TestLayerConsumers_VerifyLayerQualified_E2E(t *testing.T) {
	t.Parallel()
	base, home, bob := lcE2EServer(t)
	env := lcClientEnv(t, home, bob)
	res := runPodium(t, "", env, "verify", "--registry", base, "finance/secret/ledger@layer:restricted")
	if res.Exit != 0 || !strings.Contains(res.Stdout, "request binding: ok") || !strings.Contains(res.Stderr, "verify ok") {
		t.Errorf("qualified verify exit=%d stdout=%s stderr=%s, want the restricted copy to pass", res.Exit, res.Stdout, res.Stderr)
	}
	res = runPodium(t, "", env, "verify", "--registry", base, "finance/ap/pay-invoice@layer:restricted")
	if res.Exit != 1 || !strings.Contains(res.Stderr, "HTTP 404") {
		t.Errorf("verify of a copy the layer does not hold exit=%d stderr=%s, want 1 and the 404", res.Exit, res.Stderr)
	}
	res = runPodium(t, "", env, "verify", "--registry", base, "finance/secret/ledger@layer:restricted@1.0.0")
	if res.Exit != 1 || !strings.Contains(res.Stderr, "materialize.request_mismatch") {
		t.Errorf("verify with a pin exit=%d stderr=%s, want 1 and materialize.request_mismatch", res.Exit, res.Stderr)
	}
	legacy, legacyKey := lcLegacyRegistry(t)
	res = runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_SIGNATURE_VERIFY_KEY=" + legacyKey}, "verify", "--registry", legacy, "team/glossary@layer:team")
	if res.Exit != 1 || !strings.Contains(res.Stdout, "materialize.request_mismatch (delivery_record)") {
		t.Errorf("qualified verify against a release before 0.8.0 exit=%d stdout=%s stderr=%s, want the version 2 record refused",
			res.Exit, res.Stdout, res.Stderr)
	}
}
