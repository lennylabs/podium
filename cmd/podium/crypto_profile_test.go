package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/sign"
)

// Spec: §13.12 (Cryptography profile) — every command but version and help
// refuses an invalid profile, and version reports the profile, the entries,
// or the refusal.
func TestCheckCryptoProfileAndVersion(t *testing.T) {
	t.Setenv("PODIUM_CRYPTO_PROFILE", "")
	t.Setenv("PODIUM_CRYPTO_EXCEPTIONS", "")
	if err := checkCryptoProfile("sync"); err == nil || !strings.Contains(err.Error(), "config.invalid") {
		t.Fatalf("an empty profile: %v", err)
	}
	for _, cmd := range []string{"version", "--version", "-v", "help"} {
		if err := checkCryptoProfile(cmd); err != nil {
			t.Errorf("%s refused: %v", cmd, err)
		}
	}
	if got := versionLines(); len(got) != 2 || !strings.HasPrefix(got[1], "cryptography: invalid (config.invalid") {
		t.Fatalf("version lines = %q", got)
	}
	t.Setenv("PODIUM_CRYPTO_PROFILE", "cnsa2")
	t.Setenv("PODIUM_CRYPTO_EXCEPTIONS", "registry-client, content-pin")
	if err := checkCryptoProfile("verify"); err != nil {
		t.Fatalf("a valid profile was refused: %v", err)
	}
	if got := versionLines(); !strings.HasPrefix(got[0], "podium ") || got[1] != "cryptography: profile cnsa2, exceptions registry-client,content-pin" {
		t.Fatalf("version lines = %q", got)
	}
}

// Spec: §13.12 (Cryptography profile) — the CLI's policy takes the
// environment's settings, or the default profile's when they do not parse,
// which checkCryptoProfile refuses first.
func TestCLICryptoSettings(t *testing.T) {
	t.Setenv("PODIUM_CRYPTO_PROFILE", "cnsa2")
	t.Setenv("PODIUM_CRYPTO_EXCEPTIONS", "")
	if !cliCryptoSettings().CNSA2() {
		t.Fatal("cnsa2 was not read")
	}
	t.Setenv("PODIUM_CRYPTO_PROFILE", "")
	if cliCryptoSettings().CNSA2() {
		t.Fatal("an invalid profile did not fall back to default")
	}
}

// writeCLIKey writes a registry key file of alg and points
// PODIUM_SIGN_KEY_PATH at it.
func writeCLIKey(t *testing.T, alg sign.Algorithm) sign.PrivateKey {
	t.Helper()
	priv, err := sign.GenerateKey(alg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "registry.key")
	if err := sign.WriteKeyFile(path, sign.KeyFile{Private: priv, Public: priv.Public()}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PODIUM_SIGN_KEY_PATH", path)
	t.Setenv("PODIUM_SIGNATURE_VERIFY_KEY", "")
	return priv
}

// Spec: §4.7.9, §13.12 (Evaluation) — podium sign and podium verify refuse,
// under cnsa2, an Ed25519 registry-managed key and the sigstore-keyless
// provider with exit 2, and a sha256: value without content-pin with exit 1;
// the matching entries and the default profile refuse nothing, and a key
// that does not load is left to the command.
func TestSignProfileCheck(t *testing.T) {
	sha256Value := "sha256:" + strings.Repeat("a", 64)
	sha384Value := "sha384:" + strings.Repeat("b", 96)
	t.Setenv("PODIUM_CRYPTO_EXCEPTIONS", "")
	t.Setenv("PODIUM_CRYPTO_PROFILE", "default")
	writeCLIKey(t, sign.AlgorithmEd25519)
	var stderr bytes.Buffer
	if code := signProfileCheck(&stderr, "registry-managed", sha256Value, keyForSign); code != 0 {
		t.Fatalf("default: %d %s", code, stderr.String())
	}
	t.Setenv("PODIUM_CRYPTO_PROFILE", "cnsa2")
	for _, tc := range []struct {
		name, entries, provider, value string
		uses                           []keyUse
		want                           int
		message                        string
	}{
		{"Ed25519 key", "", "registry-managed", sha384Value, []keyUse{keyForSign}, 2, "config.crypto_profile_violation"},
		{"Ed25519 key set", "", "registry-managed", sha384Value, []keyUse{keyForVerify, keyForDelivery}, 2, "is the Ed25519 key"},
		{"Ed25519 key with signing", "signing", "registry-managed", sha384Value, []keyUse{keyForSign}, 0, ""},
		{"sigstore-keyless", "", "sigstore-keyless", "", nil, 2, "--provider sigstore-keyless"},
		{"sigstore-keyless with attestation", "attestation", "sigstore-keyless", "", nil, 0, ""},
		{"noop with a sha256 value", "", "noop", sha256Value, nil, 1, "materialize.crypto_profile_violation"},
		{"noop with content-pin", "content-pin", "noop", sha256Value, nil, 0, ""},
	} {
		t.Setenv("PODIUM_CRYPTO_EXCEPTIONS", tc.entries)
		stderr.Reset()
		if code := signProfileCheck(&stderr, tc.provider, tc.value, tc.uses...); code != tc.want || !strings.Contains(stderr.String(), tc.message) {
			t.Errorf("%s: exit %d, stderr %q; want %d naming %q", tc.name, code, stderr.String(), tc.want, tc.message)
		}
	}
	t.Setenv("PODIUM_CRYPTO_EXCEPTIONS", "")
	writeCLIKey(t, sign.AlgorithmMLDSA87)
	if code := signProfileCheck(&stderr, "registry-managed", sha384Value, keyForSign, keyForVerify); code != 0 {
		t.Errorf("ML-DSA-87 key: %d", code)
	}
	t.Setenv("PODIUM_SIGN_KEY_PATH", filepath.Join(t.TempDir(), "absent.key"))
	if code := signProfileCheck(&stderr, "registry-managed", sha384Value, keyForSign); code != 0 {
		t.Errorf("a key that does not load: %d", code)
	}
	if providerKeys(sign.Noop{}) != nil {
		t.Error("providerKeys of noop")
	}
	if err := pinRefusal(sha256Value); err == nil {
		t.Error("pinRefusal admitted a sha256 pin under cnsa2")
	}
}
