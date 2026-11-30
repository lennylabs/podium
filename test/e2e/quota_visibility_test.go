package e2e

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type quotaUsage struct {
	StorageBytes float64 `json:"storage_bytes"`
	Scope        string  `json:"scope"`
}

// quotaUsageOf reads usage from GET /v1/quota as the caller hdr names.
func quotaUsageOf(t *testing.T, base string, hdr map[string]string) quotaUsage {
	t.Helper()
	st, body := gwHeaderGet(t, base+"/v1/quota", hdr)
	if st != http.StatusOK {
		t.Fatalf("GET /v1/quota = %d %s", st, body)
	}
	var q struct {
		Usage quotaUsage `json:"usage"`
	}
	if err := json.Unmarshal(body, &q); err != nil {
		t.Fatal(err)
	}
	return q.Usage
}

// Spec: §4.7.8 — /v1/quota reports the tenant's storage usage to a tenant
// admin only. A caller who is no admin, anonymous included, reads the usage of
// its own view, so an artifact ingested into a layer the caller cannot see
// leaves the caller's figure unchanged.
func TestQuota_StorageUsageHidesOtherLayers(t *testing.T) {
	t.Parallel()
	srv, engRoot := gwTrustedHeadersRegistry(t, "PODIUM_BOOTSTRAP_ADMINS=carol@acme.com")
	bob := map[string]string{"X-Podium-User-Sub": "bob@acme.com"}
	alice := map[string]string{"X-Podium-User-Sub": "alice@acme.com", "X-Podium-User-Groups": "engineering"}
	carol := map[string]string{"X-Podium-User-Sub": "carol@acme.com"}
	read := func() map[string]quotaUsage {
		return map[string]quotaUsage{
			"bob": quotaUsageOf(t, srv.BaseURL, bob), "anonymous": quotaUsageOf(t, srv.BaseURL, nil),
			"alice": quotaUsageOf(t, srv.BaseURL, alice), "carol": quotaUsageOf(t, srv.BaseURL, carol),
		}
	}
	before := read()

	secret := agentArtifact("acquisition plan " + strings.Repeat("x", 5000))
	if err := os.MkdirAll(filepath.Join(engRoot, "plan"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(engRoot, "plan", "ARTIFACT.md"), []byte(secret), 0o644); err != nil {
		t.Fatal(err)
	}
	carolHdr := http.Header{}
	carolHdr.Set("X-Podium-User-Sub", "carol@acme.com")
	if st, body := apiDoAs(t, http.MethodPost, srv.BaseURL+"/v1/layers/reingest?id=eng-layer", carolHdr, nil); st != 200 {
		t.Fatalf("reingest = %d %s", st, body)
	}
	after := read()

	for _, name := range []string{"bob", "anonymous"} {
		if after[name].StorageBytes != before[name].StorageBytes {
			t.Errorf("%s storage_bytes moved %v -> %v with a hidden-layer ingest", name, before[name].StorageBytes, after[name].StorageBytes)
		}
	}
	if after["alice"].StorageBytes <= before["alice"].StorageBytes {
		t.Errorf("alice (engineering) storage_bytes %v -> %v, want growth", before["alice"].StorageBytes, after["alice"].StorageBytes)
	}
	if after["carol"].StorageBytes <= before["carol"].StorageBytes {
		t.Errorf("carol (admin) storage_bytes %v -> %v, want growth", before["carol"].StorageBytes, after["carol"].StorageBytes)
	}
	for name, want := range map[string]string{"bob": "visible", "anonymous": "visible", "alice": "visible", "carol": "tenant"} {
		if after[name].Scope != want {
			t.Errorf("%s usage.scope = %q, want %q", name, after[name].Scope, want)
		}
	}
}
