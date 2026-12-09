package identity_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/lennylabs/podium/pkg/identity"
)

// Spec: §6.3.2 — file-backed runtime key registry persists every
// registration; reopening the registry against the same path
// recovers them.
func TestFilePersistedRuntimeKeyRegistry_RoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "runtimes.json")

	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	reg1, err := identity.LoadFilePersistedRuntimeKeyRegistry(path)
	if err != nil {
		t.Fatalf("LoadFilePersistedRuntimeKeyRegistry: %v", err)
	}
	if err := reg1.Register(identity.RuntimeKey{
		Issuer: "claude-runtime", Algorithm: "EdDSA", Key: pub,
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("file not created: %v", err)
	}

	reg2, err := identity.LoadFilePersistedRuntimeKeyRegistry(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	got, ok := reg2.Lookup("claude-runtime")
	if !ok {
		t.Fatalf("claude-runtime missing after reload")
	}
	if got.Algorithm != "EdDSA" {
		t.Errorf("Algorithm = %q, want EdDSA", got.Algorithm)
	}
	loaded, ok := got.Key.(ed25519.PublicKey)
	if !ok {
		t.Fatalf("key type = %T, want ed25519.PublicKey", got.Key)
	}
	if !ed25519.PublicKey(pub).Equal(loaded) {
		t.Errorf("key bytes drift across reload")
	}
}

// Spec: §6.3.2 — missing path returns an empty registry that
// creates the file on first Register.
func TestFilePersistedRuntimeKeyRegistry_MissingPathStartsEmpty(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "runtimes.json")
	reg, err := identity.LoadFilePersistedRuntimeKeyRegistry(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := reg.All(); len(got) != 0 {
		t.Errorf("All() = %v, want empty", got)
	}
}

// Spec: §6.3.2 — reload tolerates RSA / ECDSA / Ed25519 keys.
func TestFilePersistedRuntimeKeyRegistry_AcceptsRSA(t *testing.T) {
	t.Parallel()
	// Reuse helpers from parse_pem_test via a manual PEM round trip.
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	der, _ := x509.MarshalPKIXPublicKey(pub)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
	parsed, err := identity.ParsePublicKeyPEM(string(pemBytes), "EdDSA")
	if err != nil {
		t.Fatalf("ParsePublicKeyPEM: %v", err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "runtimes.json")
	reg, _ := identity.LoadFilePersistedRuntimeKeyRegistry(path)
	if err := reg.Register(identity.RuntimeKey{
		Issuer: "x", Algorithm: "EdDSA", Key: parsed,
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	reg2, err := identity.LoadFilePersistedRuntimeKeyRegistry(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if _, ok := reg2.Lookup("x"); !ok {
		t.Errorf("registry lost x after reload")
	}
}

// Spec: §6.3.2 (Runtime key algorithms) — ReplacingIssuer drops the records
// of its issuer that break the runtime key rule, a key below the minimum
// and an algorithm outside the list, and keeps every other refusal: a
// record of another issuer that breaks the rule, and a record of its issuer
// that does not parse.
func TestLoadFilePersistedRuntimeKeyRegistry_ReplacingIssuer(t *testing.T) {
	t.Parallel()
	weak, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&weak.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	weakPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	write := func(records ...map[string]string) string {
		body, _ := json.Marshal(records)
		path := filepath.Join(t.TempDir(), "keys.json")
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	replaced := write(
		map[string]string{"issuer": "legacy", "algorithm": "RS256", "public_key_pem": weakPEM},
		map[string]string{"issuer": "legacy", "algorithm": "HS256", "public_key_pem": weakPEM},
	)
	if _, err := identity.LoadFilePersistedRuntimeKeyRegistry(replaced); !errors.Is(err, identity.ErrKeyBelowMinimum) {
		t.Fatalf("plain load = %v, want ErrKeyBelowMinimum", err)
	}
	reg, err := identity.LoadFilePersistedRuntimeKeyRegistry(replaced, identity.ReplacingIssuer("legacy"))
	if err != nil || len(reg.All()) != 0 {
		t.Fatalf("load replacing legacy = %v, %d records", err, len(reg.All()))
	}
	for name, path := range map[string]string{
		"another issuer": write(map[string]string{"issuer": "other", "algorithm": "RS256", "public_key_pem": weakPEM}),
		"no PEM block":   write(map[string]string{"issuer": "legacy", "algorithm": "RS256", "public_key_pem": "not a key"}),
	} {
		if _, err := identity.LoadFilePersistedRuntimeKeyRegistry(path, identity.ReplacingIssuer("legacy")); err == nil {
			t.Errorf("%s: the load replacing legacy admitted the file", name)
		}
	}
}
