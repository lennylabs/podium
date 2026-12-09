package audit_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/sign"
)

// anchorKey returns a registry-managed anchor signer of alg under the anchor
// context, as the registry builds it from the anchor key file.
func anchorKey(t *testing.T, alg sign.Algorithm) sign.RegistryManagedKey {
	t.Helper()
	priv, err := sign.GenerateKey(alg)
	if err != nil {
		t.Fatal(err)
	}
	return sign.RegistryManagedKey{PrivateKey: priv, PublicKey: priv.Public(), Context: sign.ContextAuditAnchor}
}

// lastAnchored returns the target and envelope of the last audit.anchored
// record in the file at path, and how many such records the file holds.
func lastAnchored(t *testing.T, path string) (target, envelope string, n int) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var rec struct {
			Type    string            `json:"type"`
			Target  string            `json:"target"`
			Context map[string]string `json:"context"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("parse %q: %v", line, err)
		}
		if rec.Type == string(audit.EventAuditAnchored) {
			target, envelope, n = rec.Target, rec.Context["envelope"], n+1
		}
	}
	return target, envelope, n
}

// openWithHead writes one record whose hash is head to a new audit file and
// opens the file, so the next anchor signs head.
func openWithHead(t *testing.T, head string) (*audit.Stream, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "audit.log")
	line := `{"type":"artifact.loaded","timestamp":"2026-12-08T00:00:00Z","target":"skill/x","hash":"` + head + `"}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := audit.OpenFile(path, audit.OpenOptions{})
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	t.Cleanup(s.Shutdown)
	return s, path
}

// Spec: §8.6 (Local chain-head anchoring), §4.7.9 — the anchor key is an
// Ed25519 key or an ML-DSA-87 key, and the anchor signs the chain head under
// the tag of its length: sha256: for a 64-digit head and sha384: for a
// 96-digit head, so the signature covers the 32 or 48 bytes the head encodes.
// An ML-DSA-87 anchor signature is made under the podium/audit-anchor/v1
// context and verifies under no other purpose's context.
func TestAnchor_SignsTheHeadUnderTheTagOfItsLength(t *testing.T) {
	t.Parallel()
	heads := map[string]string{
		"sha256": strings.Repeat("ab", 32),
		"sha384": strings.Repeat("cd", 48),
	}
	for _, alg := range []sign.Algorithm{sign.AlgorithmEd25519, sign.AlgorithmMLDSA87} {
		for tag, head := range heads {
			t.Run(string(alg)+"/"+tag, func(t *testing.T) {
				t.Parallel()
				key := anchorKey(t, alg)
				s, path := openWithHead(t, head)
				if _, err := audit.Anchor(context.Background(), s, key); err != nil {
					t.Fatalf("Anchor: %v", err)
				}
				target, envelope, n := lastAnchored(t, path)
				if n != 1 || target != head {
					t.Fatalf("anchored records = %d with target %q, want one naming %q", n, target, head)
				}
				verifier := sign.RegistryManagedKey{PublicKey: key.PublicKey, Context: sign.ContextAuditAnchor}
				if err := verifier.Verify(context.Background(), tag+":"+head, envelope); err != nil {
					t.Errorf("anchor envelope does not verify over %s:<head>: %v", tag, err)
				}
				other := map[string]string{"sha256": "sha384", "sha384": "sha256"}[tag]
				otherHead := strings.Repeat("0", map[string]int{"sha256": 64, "sha384": 96}[other])
				if err := verifier.Verify(context.Background(), other+":"+otherHead, envelope); err == nil {
					t.Errorf("anchor envelope verified over a %s value", other)
				}
				if alg != sign.AlgorithmMLDSA87 {
					return
				}
				for _, ctx := range []string{sign.ContextArtifact, sign.ContextDelivery} {
					wrong := sign.RegistryManagedKey{PublicKey: key.PublicKey, Context: ctx}
					if err := wrong.Verify(context.Background(), tag+":"+head, envelope); err == nil {
						t.Errorf("ML-DSA-87 anchor envelope verified under the %s context", ctx)
					}
				}
			})
		}
	}
}

// Spec: §8.6 (Local chain-head anchoring) — a head of any other form is not
// signed, the attempt fails, and no audit.anchored record is appended.
func TestAnchor_RefusesAHeadOfAnotherForm(t *testing.T) {
	t.Parallel()
	for name, head := range map[string]string{
		"40 digits":       strings.Repeat("a", 40),
		"uppercase":       strings.Repeat("A", 64),
		"not hexadecimal": strings.Repeat("g", 96),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, path := openWithHead(t, head)
			if _, err := audit.Anchor(context.Background(), s, anchorKey(t, sign.AlgorithmMLDSA87)); err == nil {
				t.Fatal("Anchor signed a malformed chain head")
			}
			if _, _, n := lastAnchored(t, path); n != 0 {
				t.Errorf("a failed anchor appended %d audit.anchored records", n)
			}
		})
	}
}
