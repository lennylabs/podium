package identity_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/identity"
)

// Spec: §6.3.2 (Runtime key algorithms) — ParsePublicKeyPEM, which both the
// keys-file loader and `podium admin runtime register` call, admits an
// ML-DSA-87 key in its PKIX form and refuses a key below the identity key
// minimum or an algorithm outside the closed list.
func TestParsePublicKeyPEM_RuntimeKeyRule(t *testing.T) {
	t.Parallel()
	pq, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	got, err := identity.ParsePublicKeyPEM(encodePKIX(t, pq.PublicKey()), "ML-DSA-87")
	if err != nil {
		t.Fatalf("ML-DSA-87 PEM: %v", err)
	}
	if k, ok := got.(*mldsa.PublicKey); !ok || !k.Equal(pq.PublicKey()) {
		t.Errorf("ML-DSA-87 PEM returned %T", got)
	}

	pq65, _ := mldsa.GenerateKey(mldsa.MLDSA65())
	weak, _ := rsa.GenerateKey(rand.Reader, 1024)
	strong, _ := rsa.GenerateKey(rand.Reader, 2048)
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	for _, tc := range []struct {
		name string
		key  any
		alg  string
		want error
	}{
		{"ML-DSA-65 key under ML-DSA-87", pq65.PublicKey(), "ML-DSA-87", identity.ErrKeyBelowMinimum},
		{"RSA-1024", &weak.PublicKey, "RS256", identity.ErrKeyBelowMinimum},
		{"P-384 key under ES256", &p384.PublicKey, "ES256", identity.ErrKeyBelowMinimum},
		{"lowercase algorithm", &strong.PublicKey, "rs256", identity.ErrUnsupportedKey},
		{"algorithm prefix only", &strong.PublicKey, "RSFOO", identity.ErrUnsupportedKey},
		{"RSA key under ML-DSA-87", &strong.PublicKey, "ML-DSA-87", identity.ErrUnsupportedKey},
	} {
		if _, err := identity.ParsePublicKeyPEM(encodePKIX(t, tc.key), tc.alg); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
}

// Spec: §6.3.2 — an ML-DSA-87 record survives a write and a reload of the
// keys file, and a file that holds a record below the minimum fails to load
// with an error naming the record's issuer.
func TestFilePersistedRuntimeKeyRegistry_MLDSA87AndBelowMinimum(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "runtimes.json")
	pq, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	reg, err := identity.LoadFilePersistedRuntimeKeyRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(identity.RuntimeKey{Issuer: "pq-runtime", Algorithm: "ML-DSA-87", Key: pq.PublicKey()}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	reloaded, err := identity.LoadFilePersistedRuntimeKeyRegistry(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	got, ok := reloaded.Lookup("pq-runtime")
	if !ok || got.Algorithm != "ML-DSA-87" || !got.Key.(*mldsa.PublicKey).Equal(pq.PublicKey()) {
		t.Fatalf("reloaded record = %+v, want the ML-DSA-87 key", got)
	}

	weak, _ := rsa.GenerateKey(rand.Reader, 1024)
	body, _ := json.Marshal([]map[string]string{{
		"issuer": "legacy-runtime", "algorithm": "RS256", "public_key_pem": encodePKIX(t, &weak.PublicKey),
	}})
	bad := filepath.Join(t.TempDir(), "runtimes.json")
	if err := os.WriteFile(bad, body, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = identity.LoadFilePersistedRuntimeKeyRegistry(bad)
	if !errors.Is(err, identity.ErrKeyBelowMinimum) || !strings.Contains(err.Error(), `"legacy-runtime"`) {
		t.Errorf("load = %v, want ErrKeyBelowMinimum naming legacy-runtime", err)
	}
}
