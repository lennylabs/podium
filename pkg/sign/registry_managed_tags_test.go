package sign_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/sign"
)

// tagTestKey returns a fresh registry-managed key.
func tagTestKey(t *testing.T) sign.RegistryManagedKey {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	return sign.RegistryManagedKey{PrivateKey: sign.PrivateKey(priv)}
}

// rawEnvelope signs msg directly with the key and returns the §4.7.9 envelope,
// so a verifier test can present a signature over the digits of a value the
// signer itself refuses to sign.
func rawEnvelope(t *testing.T, k sign.RegistryManagedKey, msg []byte) string {
	t.Helper()
	b, err := json.Marshal(map[string]string{
		"key_id":    k.PrivateKey.Public().KeyID(),
		"signature": base64.StdEncoding.EncodeToString(ed25519.Sign(ed25519.PrivateKey(k.PrivateKey), msg)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Spec: §4.7.9 — the registry-managed signer and verifier sign and verify a
// sha256: value over its 32 decoded bytes and a sha384: value over its 48
// decoded bytes.
func TestRegistryManagedKey_SignsTheDecodedDigestOfEachTag(t *testing.T) {
	t.Parallel()
	k := tagTestKey(t)
	s256 := sha256.Sum256([]byte("body"))
	s384 := sha512.Sum384([]byte("body"))
	for _, c := range []struct {
		value string
		msg   []byte
	}{
		{"sha256:" + hex.EncodeToString(s256[:]), s256[:]},
		{"sha384:" + hex.EncodeToString(s384[:]), s384[:]},
	} {
		env, err := k.Sign(context.Background(), c.value)
		if err != nil {
			t.Fatalf("Sign(%s): %v", c.value, err)
		}
		if err := k.Verify(context.Background(), c.value, env); err != nil {
			t.Errorf("Verify(%s): %v", c.value, err)
		}
		if err := k.Verify(context.Background(), c.value, rawEnvelope(t, k, c.msg)); err != nil {
			t.Errorf("Verify(%s) of a signature over the decoded digest: %v", c.value, err)
		}
	}
}

// refusedAttestedValues are values the registry-managed signer and verifier
// refuse: an unknown tag, uppercase digits, a digit count that does not match
// the tag, and values that are not tagged hex at all. Each maps to the bytes
// a permissive decoder would have signed, so the verifier test presents a
// signature that verifies over them.
func refusedAttestedValues() map[string][]byte {
	s256 := sha256.Sum256([]byte("body"))
	s384 := sha512.Sum384([]byte("body"))
	h256, h384 := hex.EncodeToString(s256[:]), hex.EncodeToString(s384[:])
	return map[string][]byte{
		"md5:" + h256[:32]:                s256[:16],
		"sha3-256:" + h256:                s256[:],
		"sha512:" + h384:                  s384[:],
		"sha256:" + strings.ToUpper(h256): s256[:],
		"SHA256:" + h256:                  s256[:],
		"sha384:" + strings.ToUpper(h384): s384[:],
		"sha256:" + h384:                  s384[:],
		"sha384:" + h256:                  s256[:],
		"sha256:" + h256[:62]:             s256[:31],
		"sha256:" + h256 + "00":           append(append([]byte(nil), s256[:]...), 0),
		"sha256:" + h256[:63] + "g":       s256[:],
		h256:                              s256[:],
		"":                                nil,
		"sha256:":                         nil,
		" sha256:" + h256:                 s256[:],
		"sha256:" + h256[:32] + " " + h256[32:63]: s256[:],
	}
}

// Spec: §4.7.9 — the signer refuses every value other than sha256: with 64
// lowercase hexadecimal digits and sha384: with 96, and signs nothing.
func TestRegistryManagedKey_SignRefusesOtherValues(t *testing.T) {
	t.Parallel()
	k := tagTestKey(t)
	for value := range refusedAttestedValues() {
		if env, err := k.Sign(context.Background(), value); err == nil {
			t.Errorf("Sign(%q) = %q, want a refusal", value, env)
		}
	}
}

// Spec: §4.7.9 — the verifier refuses every other value with
// materialize.signature_invalid before it checks a signature, so a signature
// over a sha256: value's digits does not verify for the sha3-256: value with
// the same digits.
// Matrix: §6.10 (materialize.signature_invalid)
func TestRegistryManagedKey_VerifyRefusesOtherValues(t *testing.T) {
	t.Parallel()
	k := tagTestKey(t)
	for value, msg := range refusedAttestedValues() {
		err := k.Verify(context.Background(), value, rawEnvelope(t, k, msg))
		if !errors.Is(err, sign.ErrSignatureInvalid) {
			t.Errorf("Verify(%q) = %v, want ErrSignatureInvalid", value, err)
		}
	}
	s256 := sha256.Sum256([]byte("body"))
	h256 := hex.EncodeToString(s256[:])
	env, err := k.Sign(context.Background(), "sha256:"+h256)
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Verify(context.Background(), "sha3-256:"+h256, env); !errors.Is(err, sign.ErrSignatureInvalid) {
		t.Errorf("a sha256: signature verified for sha3-256: with the same digits: %v", err)
	}
}
