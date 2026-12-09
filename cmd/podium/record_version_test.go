package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/pkg/sign"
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
// verify <artifact> refuses a record of version 5 with status 1: standard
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
				if !strings.Contains(stdout, "request binding: not run: the registry served delivery record version 5, which this client does not implement") {
					t.Errorf("stdout = %q", stdout)
				}
				if !strings.Contains(stderr, "verify failed: "+version.CodeRecordVersionUnsupported+": The registry served delivery record version 5") ||
					strings.Contains(stderr, "content_hash_mismatch") {
					t.Errorf("stderr = %q", stderr)
				}
			})
		}
	}
}

// verifyStub serves body for every load.
func verifyStub(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Spec: §4.7.9, §4.7.10 (Verification procedure step 2), §6.10 — podium
// verify <artifact> reads delivery_record before any other member, so a
// record of version 5 that omits content_hash, or carries it as a number,
// gets the upgrade notice rather than a decoding failure of the member.
// Matrix: §6.10 (materialize.record_version_unsupported)
func TestVerifyCmd_LaterRecordVersionReadsNoOtherMember(t *testing.T) {
	writeRegistryKeyFile(t)
	for name, body := range map[string]string{
		"no content_hash":      `{"delivery_record":5,"id":"finance/pay","content_digest":"sha384:x","delivery_hash":"sha512:x"}`,
		"numeric content_hash": `{"delivery_record":5,"id":"finance/pay","content_hash":5,"delivery_hash":"sha512:x"}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv := verifyStub(t, body)
			var code int
			var stdout string
			stderr := captureStderr(t, func() {
				stdout = captureStdout(t, func() { code = verifyCmd([]string{"--registry", srv.URL, "finance/pay"}) })
			})
			if code != 1 || !strings.Contains(stdout, "request binding: not run: the registry served delivery record version 5") ||
				!strings.Contains(stderr, "verify failed: "+version.CodeRecordVersionUnsupported+": The registry served delivery record version 5") {
				t.Errorf("exit %d stdout %q stderr %q, want the record version refusal", code, stdout, stderr)
			}
		})
	}
}

// Spec: §4.7.9, §4.7.10 (Verification procedure step 2) — a version 2 or
// version 3 record whose content_hash is a number is refused by the step 2
// type check with materialize.content_hash_mismatch.
// Matrix: §6.10 (materialize.content_hash_mismatch)
func TestVerifyCmd_NumericContentHash(t *testing.T) {
	writeRegistryKeyFile(t)
	for name, body := range map[string]string{
		"version 2": `{"id":"finance/pay","type":"agent","version":"1.0.0","content_hash":5,"delivery_hash":"sha256:x"}`,
		"version 3": `{"delivery_record":3,"id":"finance/pay","type":"agent","version":"1.0.0","layer":"team-finance","content_hash":5,"content_digest":"sha384:x","delivery_hash":"sha384:x"}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv := verifyStub(t, body)
			var code int
			stderr := captureStderr(t, func() {
				_ = captureStdout(t, func() { code = verifyCmd([]string{"--registry", srv.URL, "finance/pay"}) })
			})
			if code != 1 || !strings.Contains(stderr, "verify failed: materialize.content_hash_mismatch") {
				t.Errorf("exit %d stderr %q, want materialize.content_hash_mismatch", code, stderr)
			}
		})
	}
}

// Spec: §4.7.9 — podium sign <artifact> signs the content_hash the load
// serves, and exits 1 when the body does not decode or carries no
// content_hash, without signing.
func TestSignCmd_ArtifactContentHash(t *testing.T) {
	writeRegistryKeyFile(t)
	hash := "sha256:" + strings.Repeat("a", 64)
	for name, c := range map[string]struct {
		body, stderr string
		code         int
	}{
		"signs":           {`{"content_hash":"` + hash + `"}`, "", 0},
		"numeric":         {`{"content_hash":5}`, "decode response", 1},
		"no content hash": {`{"id":"finance/pay"}`, "registry returned no content hash", 1},
	} {
		t.Run(name, func(t *testing.T) {
			srv := verifyStub(t, c.body)
			var code int
			var stdout string
			stderr := captureStderr(t, func() {
				stdout = captureStdout(t, func() { code = signCmd([]string{"--registry", srv.URL, "finance/pay"}) })
			})
			if code != c.code || !strings.Contains(stderr, c.stderr) || (c.code == 0) != (strings.TrimSpace(stdout) != "") {
				t.Errorf("exit %d stdout %q stderr %q, want exit %d and %q", code, stdout, stderr, c.code, c.stderr)
			}
		})
	}
}

// Spec: §4.7.9 — under an ML-DSA-87 registry key, podium sign <artifact>
// signs the content digest of the served record under the artifact context,
// and exits 1 without signing when the record carries no content digest.
func TestSignCmd_MLDSA87SignsTheContentDigest(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PODIUM_SIGNATURE_VERIFY_KEY", "")
	t.Setenv("PODIUM_SIGNATURE_PROVIDER", "")
	seed, err := sign.GenerateKey(sign.AlgorithmMLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "registry-signing.key")
	if err := sign.WriteKeyFile(path, sign.KeyFile{Private: seed, Public: seed.Public()}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PODIUM_SIGN_KEY_PATH", path)
	hash, digest := "sha256:"+strings.Repeat("a", 64), "sha384:"+strings.Repeat("b", 96)
	srv := verifyStub(t, `{"content_hash":"`+hash+`","content_digest":"`+digest+`"}`)
	var code int
	var stdout string
	stderr := captureStderr(t, func() {
		stdout = captureStdout(t, func() { code = signCmd([]string{"--registry", srv.URL, "finance/pay"}) })
	})
	if code != 0 {
		t.Fatalf("sign = %d, stderr %q", code, stderr)
	}
	verifier := sign.RegistryManagedKey{Trusted: []sign.PublicKey{seed.Public()}, Context: sign.ContextArtifact}
	env := strings.TrimSpace(stdout)
	if err := verifier.Verify(context.Background(), digest, env); err != nil {
		t.Errorf("the envelope does not cover the content digest: %v", err)
	}
	if err := verifier.Verify(context.Background(), hash, env); err == nil {
		t.Error("the envelope covers the content hash")
	}

	noDigest := verifyStub(t, `{"content_hash":"`+hash+`"}`)
	stderr = captureStderr(t, func() {
		stdout = captureStdout(t, func() { code = signCmd([]string{"--registry", noDigest.URL, "finance/pay"}) })
	})
	if code != 1 || strings.TrimSpace(stdout) != "" || !strings.Contains(stderr, "no content digest") {
		t.Errorf("sign of a record with no content digest = %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

// Spec: §4.7.10 (Verification procedure step 7), §4.7.11 — a version 3 or
// version 4 record whose served delivery_hash carries an unknown tag, the
// version 2 tag, or a sha384: value with uppercase digits does not reproduce
// the recomputed digest and is refused with materialize.content_hash_mismatch
// before any signature is read.
// Matrix: §6.10 (materialize.content_hash_mismatch)
func TestVerifyCmd_MalformedDigestTag(t *testing.T) {
	writeRegistryKeyFile(t)
	upper := "sha384:" + strings.Repeat("AB", 48)
	for name, hash := range map[string]string{
		"unknown tag":       "sha3-384:" + strings.Repeat("ab", 48),
		"version 2 tag":     "sha256:" + strings.Repeat("ab", 32),
		"uppercase digits":  upper,
		"short sha384":      "sha384:" + strings.Repeat("ab", 32),
		"empty value":       "",
		"sha384 with space": "sha384: " + strings.Repeat("ab", 48),
	} {
		t.Run(name, func(t *testing.T) {
			body := `{"delivery_record":3,"id":"finance/pay","type":"agent","version":"1.0.0","layer":"team-finance","content_hash":"sha256:` +
				strings.Repeat("a", 64) + `","content_digest":"sha384:` + strings.Repeat("b", 96) + `","delivery_hash":"` + hash + `"}`
			srv := verifyStub(t, body)
			var code int
			stderr := captureStderr(t, func() {
				_ = captureStdout(t, func() { code = verifyCmd([]string{"--registry", srv.URL, "finance/pay"}) })
			})
			if code != 1 || !strings.Contains(stderr, "materialize.content_hash_mismatch") {
				t.Errorf("exit %d stderr %q, want materialize.content_hash_mismatch", code, stderr)
			}
		})
	}
}
