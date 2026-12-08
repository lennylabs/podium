package serverboot

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/sign"
)

// writeAnchorKeyFileOf writes a fresh key file of alg to dir and returns its
// path and the key.
func writeAnchorKeyFileOf(t *testing.T, dir, name string, alg sign.Algorithm) (string, sign.RegistryManagedKey) {
	t.Helper()
	priv, err := sign.GenerateKey(alg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := sign.WriteKeyFile(path, sign.KeyFile{Private: priv, Public: priv.Public()}); err != nil {
		t.Fatal(err)
	}
	return path, sign.RegistryManagedKey{PrivateKey: priv, PublicKey: priv.Public()}
}

// Spec: §4.7.9 (Key formats), §8.6, §13.12 (PODIUM_AUDIT_SIGNING_KEY_PATH) —
// an anchor key file whose private: line holds an ML-DSA-87 seed loads, and
// the signer carries the podium/audit-anchor/v1 context, so its anchors
// verify under that context and under no other.
func TestLoadAnchorSigner_AdmitsAnMLDSA87Key(t *testing.T) {
	dir := t.TempDir()
	sink, err := audit.OpenFile(filepath.Join(dir, "audit.log"), audit.OpenOptions{})
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	t.Cleanup(sink.Shutdown)
	keyPath, want := writeAnchorKeyFileOf(t, dir, "audit.key", sign.AlgorithmMLDSA87)
	_, registry := writeAnchorKeyFileOf(t, dir, "registry.key", sign.AlgorithmMLDSA87)

	cfg := &Config{auditAnchorInterval: 60, auditSigningKeyPath: keyPath}
	key, on, err := loadAnchorSigner(cfg, sink, registry, true)
	if err != nil || !on {
		t.Fatalf("loadAnchorSigner = (%v, %v), want the ML-DSA-87 anchor key admitted", on, err)
	}
	if !key.PublicKey.Equal(want.PublicKey) || key.Context != sign.ContextAuditAnchor {
		t.Fatalf("anchor signer = key_id %s context %q, want key_id %s context %q", key.PublicKey.KeyID(), key.Context, want.PublicKey.KeyID(), sign.ContextAuditAnchor)
	}
	head := "sha256:" + strings.Repeat("e", 64)
	envelope, err := key.Sign(context.Background(), head)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if err := (sign.RegistryManagedKey{PublicKey: want.PublicKey, Context: sign.ContextAuditAnchor}).Verify(context.Background(), head, envelope); err != nil {
		t.Errorf("anchor signature does not verify under the anchor context: %v", err)
	}
	if err := (sign.RegistryManagedKey{PublicKey: want.PublicKey, Context: sign.ContextArtifact}).Verify(context.Background(), head, envelope); err == nil {
		t.Error("anchor signature verified under the artifact context")
	}
}

// Spec: §8.6, §13.12 (PODIUM_AUDIT_SIGNING_KEY_PATH) — the shared-key refusal
// compares keys whatever their algorithm: an ML-DSA-87 anchor key that the
// registry key file carries as its signing key or as a verify: key refuses,
// and an anchor key of one algorithm beside registry keys of the other is
// admitted, because keys of different algorithms are never equal.
func TestRefuseSharedAnchorKey_AcrossAlgorithms(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_, mlAnchor := writeAnchorKeyFileOf(t, dir, "ml-anchor.key", sign.AlgorithmMLDSA87)
	_, edAnchor := writeAnchorKeyFileOf(t, dir, "ed-anchor.key", sign.AlgorithmEd25519)
	_, mlRegistry := writeAnchorKeyFileOf(t, dir, "ml-registry.key", sign.AlgorithmMLDSA87)
	_, edRegistry := writeAnchorKeyFileOf(t, dir, "ed-registry.key", sign.AlgorithmEd25519)

	cases := []struct {
		name     string
		anchor   sign.RegistryManagedKey
		registry sign.RegistryManagedKey
		wantRole string
	}{
		{name: "ML-DSA-87 anchor is the registry signing key", anchor: mlAnchor, registry: mlAnchor, wantRole: "as its signing key"},
		{name: "ML-DSA-87 anchor is a verify: key beside an Ed25519 signing key", anchor: mlAnchor, registry: sign.RegistryManagedKey{
			PrivateKey: edRegistry.PrivateKey, PublicKey: edRegistry.PublicKey, Trusted: []sign.PublicKey{mlAnchor.PublicKey},
		}, wantRole: "as its verify: key"},
		{name: "Ed25519 anchor is a verify: key beside an ML-DSA-87 signing key", anchor: edAnchor, registry: sign.RegistryManagedKey{
			PrivateKey: mlRegistry.PrivateKey, PublicKey: mlRegistry.PublicKey, Trusted: []sign.PublicKey{edAnchor.PublicKey},
		}, wantRole: "as its verify: key"},
		{name: "ML-DSA-87 anchor beside Ed25519 registry keys", anchor: mlAnchor, registry: sign.RegistryManagedKey{
			PrivateKey: edRegistry.PrivateKey, PublicKey: edRegistry.PublicKey, Trusted: []sign.PublicKey{edAnchor.PublicKey},
		}},
		{name: "Ed25519 anchor beside ML-DSA-87 registry keys", anchor: edAnchor, registry: sign.RegistryManagedKey{
			PrivateKey: mlRegistry.PrivateKey, PublicKey: mlRegistry.PublicKey, Trusted: []sign.PublicKey{mlAnchor.PublicKey},
		}},
	}
	for _, tc := range cases {
		err := refuseSharedAnchorKey(tc.anchor, "/keys/audit.key", tc.registry, "/keys/registry-signing.key")
		if tc.wantRole == "" {
			if err != nil {
				t.Errorf("%s: refuseSharedAnchorKey = %v, want nil", tc.name, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: refuseSharedAnchorKey = nil, want a refusal", tc.name)
			continue
		}
		for _, want := range []string{"config.audit_anchor_key_shared", tc.wantRole, tc.anchor.PublicKey.KeyID(), "must be distinct keypairs"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %q does not contain %q", tc.name, err, want)
			}
		}
	}
}
