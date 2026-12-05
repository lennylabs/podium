package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/pkg/version"
)

// laterReleaseVerifyStub serves finance/pay as a registry of a later release
// that serves a record version this build does not implement, signed with
// signer.
func laterReleaseVerifyStub(t *testing.T, signer func(string) string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := testharness.SealDelivery(testharness.NegotiateDelivery(r.Header, map[string]any{
			"id": "finance/pay", "type": "agent", "version": "1.0.0", "layer": "team-finance",
			"content_hash": "sha256:" + strings.Repeat("a", 64),
			"frontmatter":  "---\ntype: agent\nversion: 1.0.0\n---\nbody\n", "manifest_body": "body\n",
		}, "team-finance"))
		resp["delivery_signature"] = signer(resp["delivery_hash"].(string))
		testharness.LaterReleaseRecord(resp)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Spec: §4.7.9, §4.7.10 (Verification procedure step 2), §6.10 — podium
// verify <artifact> refuses a record of version 4 with status 1: standard
// output states that the binding did not run because this client does not
// implement the served version, and standard error carries
// materialize.record_version_unsupported and the upgrade notice, for a bare
// and a layer-qualified argument under either layer verification setting.
// Matrix: §6.10 (materialize.record_version_unsupported)
func TestVerifyCmd_LaterRecordVersion(t *testing.T) {
	priv, _ := writeRegistryKeyFile(t)
	srv := laterReleaseVerifyStub(t, func(h string) string { return signWith(t, priv, h) })
	for _, setting := range []string{"false", "true"} {
		for _, arg := range []string{"finance/pay", "finance/pay@layer:team-finance"} {
			t.Run(setting+" "+arg, func(t *testing.T) {
				t.Setenv("PODIUM_REQUIRE_LAYER_VERIFICATION", setting)
				var code int
				var stdout string
				stderr := captureStderr(t, func() {
					stdout = captureStdout(t, func() { code = verifyCmd([]string{"--registry", srv.URL, arg}) })
				})
				if code != 1 {
					t.Errorf("exit = %d, want 1", code)
				}
				if !strings.Contains(stdout, "request binding: not run: the registry served delivery record version 4, which this client does not implement") {
					t.Errorf("stdout = %q", stdout)
				}
				if !strings.Contains(stderr, "verify failed: "+version.CodeRecordVersionUnsupported+": The registry served delivery record version 4") ||
					strings.Contains(stderr, "content_hash_mismatch") {
					t.Errorf("stderr = %q", stderr)
				}
			})
		}
	}
}
