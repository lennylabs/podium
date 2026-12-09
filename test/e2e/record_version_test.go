package e2e

// End-to-end coverage of the §4.7.10 record version rule: podium-mcp,
// podium sync, and podium verify, each run as its binary against a stub of a
// later registry release that serves delivery record version 5, report the
// upgrade notice of materialize.record_version_unsupported rather than a
// content hash mismatch. A real registry binary answers a request that names
// a later record version with version 3.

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
	"sync/atomic"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/version"
)

// rvUpgradeNotice is the §6.10 message of a version 5 record, the version
// above the highest one this build implements.
const rvUpgradeNotice = "The registry served delivery record version 5, which this release of the Podium client does not implement; update the client."

// rvLaterRegistry is a stub of a later registry release: its sync manifest
// lists team/glossary, and every load is answered with a record of version
// 5, signed under a registry-managed key whose public half it returns
// base64-encoded for PODIUM_SIGNATURE_VERIFY_KEY.
func rvLaterRegistry(t *testing.T) (string, string) {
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
			hash, digest := testharness.OtherSerializationContentHash("team/glossary")
			resp := testharness.SealDelivery(testharness.NegotiateDelivery(r.Header, map[string]any{
				"id": "team/glossary", "type": "agent", "version": "1.0.0",
				"content_hash": hash, "content_digest": digest,
				"frontmatter": fm, "manifest_body": "glossary body\n",
			}, "team"))
			if sig, err := (sign.RegistryManagedKey{PrivateKey: sign.PrivateKey(priv)}).Sign(r.Context(), resp["delivery_hash"].(string)); err == nil {
				resp["delivery_signature"] = sig
			}
			_ = json.NewEncoder(w).Encode(testharness.LaterReleaseRecord(resp))
		default:
			http.Error(w, `{"code":"registry.not_found","message":"x"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, base64.StdEncoding.EncodeToString(pub)
}

// Spec: §4.7.10 (Record version changes, Verification procedure step 2),
// §6.10, §7.5 — against a registry of a later release that serves delivery
// record version 5, podium-mcp returns materialize.record_version_unsupported
// with the served and implemented versions and the upgrade notice, under
// either signature policy and either layer verification setting; podium sync
// reports the code and the notice, exits non-zero, and writes nothing; and
// podium verify exits 1 with the notice. None of them reports a content hash
// mismatch.
// Matrix: §6.10 (materialize.record_version_unsupported)
func TestRecordVersion_LaterRegistry_E2E(t *testing.T) {
	t.Parallel()
	later, key := rvLaterRegistry(t)
	for _, env := range [][]string{
		{"PODIUM_VERIFY_SIGNATURES=never"},
		{"PODIUM_SIGNATURE_VERIFY_KEY=" + key, "PODIUM_VERIFY_SIGNATURES=always", "PODIUM_REQUIRE_LAYER_VERIFICATION=true"},
	} {
		base := append([]string{"HOME=" + t.TempDir(), "PODIUM_REGISTRY=" + later, "PODIUM_HARNESS=none", "PODIUM_CACHE_DIR=" + t.TempDir()}, env...)
		res := mcpExec(t, base,
			toolCall(1, "load_artifact", map[string]any{"id": "team/glossary"}),
			toolCall(2, "load_artifact", map[string]any{"id": "team/glossary", "layer": "team"}))
		for id := 1; id <= 2; id++ {
			got := rpcResult(t, res.Stdout, id)
			details, _ := got["details"].(map[string]any)
			if got["code"] != version.CodeRecordVersionUnsupported || got["message"] != rvUpgradeNotice ||
				details["served"] != float64(testharness.LaterRecordVersion) || details["implemented"] != float64(version.DeliveryRecordImplemented) || got["retryable"] != false {
				t.Errorf("%v: load %d = %v, want the record version refusal", env, id, got)
			}
		}

		target := t.TempDir()
		syncRes := runPodium(t, "", append([]string{"HOME=" + t.TempDir()}, env...),
			"sync", "--registry", later, "--target", target, "--harness", "none")
		if syncRes.Exit == 0 || !strings.Contains(syncRes.Stderr, version.CodeRecordVersionUnsupported+": "+rvUpgradeNotice) ||
			strings.Contains(syncRes.Stderr, "content_hash_mismatch") {
			t.Errorf("%v: sync exit=%d stderr=%s, want the record version refusal", env, syncRes.Exit, syncRes.Stderr)
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Errorf("%v: the refused sync wrote %v", env, entries)
		}
	}

	res := runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_SIGNATURE_VERIFY_KEY=" + key}, "verify", "--registry", later, "team/glossary")
	if res.Exit != 1 || !strings.Contains(res.Stdout, "request binding: not run: the registry served delivery record version 5") ||
		!strings.Contains(res.Stderr, version.CodeRecordVersionUnsupported+": "+rvUpgradeNotice) {
		t.Errorf("verify exit=%d stdout=%s stderr=%s, want the record version refusal", res.Exit, res.Stdout, res.Stderr)
	}
}

// Spec: §7.2 (Delivery record version), §4.7.10 (Record version negotiation)
// — a registry binary whose signing key is Ed25519 answers every load with a
// version 3 record, whatever its X-Podium-Delivery-Record names, so a client
// of a later release that names a later version reads a record it verifies.
func TestRecordVersion_RegistryAnswersALaterVersionWithVersion3_E2E(t *testing.T) {
	t.Parallel()
	base, _, bob := lcE2EEd25519Server(t)
	for header, want := range map[string]bool{"4": true, "2147483647": true, "2147483648": true, "+4": true, "2": true} {
		req, err := http.NewRequest(http.MethodGet, base+"/v1/load_artifact?id=finance%2Fap%2Fpay-invoice", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+bob)
		req.Header.Set("X-Podium-Delivery-Record", header)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&body)
		_ = resp.Body.Close()
		if got := body["delivery_record"] == float64(3); got != want || resp.StatusCode != http.StatusOK {
			t.Errorf("header %s: status %d delivery_record %v, want version 3 = %v", header, resp.StatusCode, body["delivery_record"], want)
		}
	}
}

// Spec: §7.5.3 (Record version floor), §6.10 — podium sync on a target whose
// lock records delivery_record 5, a floor a later release recorded, exits 1
// with materialize.record_version_unsupported and the upgrade notice before
// it sends any request, and leaves the lock as it was.
// Matrix: §6.10 (materialize.record_version_unsupported)
func TestRecordVersion_LockFloorAboveImplemented_E2E(t *testing.T) {
	t.Parallel()
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, `{"code":"registry.unavailable","message":"x"}`, http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	target := t.TempDir()
	lockPath := filepath.Join(target, ".podium", "sync.lock")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		t.Fatal(err)
	}
	lock := "version: 2\nprofile: null\ndelivery_record: 5\n"
	if err := os.WriteFile(lockPath, []byte(lock), 0o644); err != nil {
		t.Fatal(err)
	}
	res := runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_VERIFY_SIGNATURES=never"},
		"sync", "--registry", srv.URL, "--target", target, "--harness", "none")
	if res.Exit != 1 || !strings.Contains(res.Stderr, "sync failed: "+version.CodeRecordVersionUnsupported+": "+rvUpgradeNotice) {
		t.Errorf("sync exit=%d stderr=%s, want exit 1 and the record version refusal", res.Exit, res.Stderr)
	}
	if got, _ := os.ReadFile(lockPath); string(got) != lock {
		t.Errorf("the refused sync changed the lock to %q", got)
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("the refused sync sent %d requests, want none", n)
	}
}
