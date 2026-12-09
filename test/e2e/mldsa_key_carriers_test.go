package e2e

// ML-DSA-87 keys in the registry-managed key carriers (§4.7.9 Key formats),
// driven through the compiled binaries: podium verify checks an ML-DSA-87
// envelope over a content hash under the artifact context with the key given
// in PODIUM_SIGNATURE_VERIFY_KEY. record_v4_rotation_test.go covers the
// registry and podium sign signing under an ML-DSA-87 key, and
// audit_anchor_mldsa_test.go the audit anchor signer.

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/sign"
)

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
