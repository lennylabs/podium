package e2e

// ML-DSA-87 keys in the registry-managed key carriers (§4.7.9 Key formats),
// driven through the compiled binaries: the anchor signer refuses an
// ML-DSA-87 seed at start, and podium verify checks an ML-DSA-87 envelope over
// a content hash under the artifact context with the key given in
// PODIUM_SIGNATURE_VERIFY_KEY. record_v4_rotation_test.go covers the
// registry and podium sign signing under an ML-DSA-87 key.

import (
	"context"
	"encoding/base64"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/sign"
)

// mldsaKeyFile writes a key file whose private: line holds a fresh ML-DSA-87
// seed and returns its path and the key.
func mldsaKeyFile(t *testing.T, name string) (string, sign.PrivateKey) {
	t.Helper()
	seed, err := sign.GenerateKey(sign.AlgorithmMLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), name)
	if err := sign.WriteKeyFile(path, sign.KeyFile{Private: seed, Public: seed.Public()}); err != nil {
		t.Fatal(err)
	}
	return path, seed
}

// Spec: §4.7.9 (Key formats), §8.6 — the anchor signer signs only under an
// Ed25519 key, so an anchor key file that holds an ML-DSA-87
// seed refuses the start and names the file.
// Matrix: §6.10 (config.audit_anchor_key_unavailable)
func TestAuditAnchor_MLDSA87KeyRefusesStart(t *testing.T) {
	t.Parallel()
	keyPath, _ := mldsaKeyFile(t, "audit.key")
	auditPath := filepath.Join(t.TempDir(), "audit.log")
	out := anchorExpectRefusal(t, "config.audit_anchor_key_unavailable",
		"PODIUM_AUDIT_SIGNING_KEY_PATH="+keyPath,
		"PODIUM_AUDIT_LOG_PATH="+auditPath,
		anchorIntervalOn,
	)
	if !strings.Contains(out, keyPath) || !strings.Contains(out, "signs only under an Ed25519 key") {
		t.Errorf("refusal does not name %s and the Ed25519 requirement:\n%s", keyPath, out)
	}
	anchorAssertNoAnchorEvent(t, auditPath)
}

// Spec: §4.7.9 — podium verify --content-hash reads an ML-DSA-87 key from
// PODIUM_SIGNATURE_VERIFY_KEY by its length and verifies an envelope made
// under the artifact context, for a sha256: and a sha384: value. An envelope
// over the same value under the delivery context fails, because each purpose
// verifies under its own context.
func TestPodiumVerify_MLDSA87EnvelopeOverAContentHash(t *testing.T) {
	t.Parallel()
	seed, err := sign.GenerateKey(sign.AlgorithmMLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	env := []string{"PODIUM_SIGNATURE_VERIFY_KEY=" + base64.StdEncoding.EncodeToString(seed.Public())}
	for _, value := range []string{"sha256:" + strings.Repeat("a", 64), "sha384:" + strings.Repeat("b", 96)} {
		artifact, err := sign.RegistryManagedKey{PrivateKey: seed, Context: sign.ContextArtifact}.Sign(context.Background(), value)
		if err != nil {
			t.Fatal(err)
		}
		res := runPodium(t, "", env, "verify", "--content-hash", value, "--signature", artifact)
		if res.Exit != 0 || !strings.Contains(res.Stderr, "verify ok") {
			t.Errorf("verify %s exit=%d stderr=%s, want 0 with verify ok", value[:7], res.Exit, res.Stderr)
		}
		delivery, err := sign.RegistryManagedKey{PrivateKey: seed, Context: sign.ContextDelivery}.Sign(context.Background(), value)
		if err != nil {
			t.Fatal(err)
		}
		res = runPodium(t, "", env, "verify", "--content-hash", value, "--signature", delivery)
		if res.Exit == 0 || !strings.Contains(res.Stderr, "signature_invalid") {
			t.Errorf("delivery-context envelope %s exit=%d stderr=%s, want a signature_invalid failure", value[:7], res.Exit, res.Stderr)
		}
	}
}
