package sign

import (
	"bytes"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// Algorithm names the signature algorithm of a registry-managed key.
//
// Spec: §4.7.9 (Key formats).
type Algorithm string

// The algorithms a registry-managed key carrier admits.
const (
	// AlgorithmEd25519 is Ed25519 (RFC 8032).
	AlgorithmEd25519 Algorithm = "ed25519"
	// AlgorithmMLDSA87 is ML-DSA-87 (FIPS 204).
	AlgorithmMLDSA87 Algorithm = "ml-dsa-87"
)

// DefaultAlgorithm is the algorithm of a newly generated registry-managed
// key: the key `podium admin signing-key generate` writes without
// --algorithm, and the registry key and audit anchor key a registry generates
// on first run. Existing key files keep their algorithm, and a rotation keeps
// the algorithm of the key it replaces unless told otherwise.
//
// Spec: §4.7.9, §8.6, §13.12 (Signing).
const DefaultAlgorithm = AlgorithmMLDSA87

// The FIPS 204 context strings of registry-managed ML-DSA-87 signatures, one
// per purpose, so a signature made for one purpose verifies for no other. An
// Ed25519 signature carries no context.
//
// Spec: §4.7.9.
const (
	// ContextArtifact covers a stored-row signature and an envelope that
	// podium sign mints or podium verify checks.
	ContextArtifact = "podium/artifact/v1"
	// ContextDelivery covers a §4.7.10 delivery signature.
	ContextDelivery = "podium/delivery/v1"
	// ContextAuditAnchor covers a §8.6 audit anchor.
	ContextAuditAnchor = "podium/audit-anchor/v1"
)

// mldsa87SeedSize is the length of an ML-DSA-87 private value: the FIPS 204
// key-generation seed.
const mldsa87SeedSize = mldsa.PrivateKeySize

// PublicKey is the raw public key of a registry-managed key. The carriers hold
// no algorithm tag, so the algorithm comes from the length: 32 bytes is an
// Ed25519 key and 2592 bytes an ML-DSA-87 key. Construct one with
// ParsePublicKey or PrivateKey.Public, which admit only those lengths.
//
// Spec: §4.7.9 (Key formats).
type PublicKey []byte

// PrivateKey is the private value of a registry-managed key: a 64-byte
// Ed25519 private key or a 32-byte ML-DSA-87 seed. The two lengths differ, so
// the value names its algorithm. Construct one with ParsePrivateKey or
// GenerateKey.
//
// Spec: §4.7.9 (Key formats).
type PrivateKey []byte

// errKeyAlgorithm marks a key value whose length names no admitted algorithm.
// The PublicKey and PrivateKey constructors refuse such a value, so only a
// value built by conversion can reach it.
var errKeyAlgorithm = errors.New("key length names no admitted algorithm")

// Algorithm returns the key's algorithm, or "" for a length no algorithm has.
func (k PublicKey) Algorithm() Algorithm {
	switch len(k) {
	case ed25519.PublicKeySize:
		return AlgorithmEd25519
	case mldsa.MLDSA87PublicKeySize:
		return AlgorithmMLDSA87
	}
	return ""
}

// Equal reports whether k and o are the same key.
func (k PublicKey) Equal(o PublicKey) bool { return bytes.Equal(k, o) }

// KeyID returns the §4.7.9 key_id of k: the lowercase hex encoding of the
// first 8 bytes of the SHA-256 digest of the raw public key.
//
// Spec: §4.7.9.
func (k PublicKey) KeyID() string {
	sum := sha256.Sum256(k)
	return hex.EncodeToString(sum[:8])
}

// verify reports whether sig is k's signature over msg. An ML-DSA-87 key
// verifies only under a non-empty context, so a provider built without a
// purpose fails closed rather than accepting a signature made for any
// purpose. context is ignored for Ed25519.
func (k PublicKey) verify(context string, msg, sig []byte) bool {
	switch k.Algorithm() {
	case AlgorithmEd25519:
		return ed25519.Verify(ed25519.PublicKey(k), msg, sig)
	case AlgorithmMLDSA87:
		if context == "" {
			return false
		}
		// Every 2592-byte string encodes an ML-DSA-87 key, so the decode
		// does not fail once Algorithm has checked the length.
		pub, err := mldsa.NewPublicKey(mldsa.MLDSA87(), k)
		if err != nil {
			return false
		}
		return mldsa.Verify(pub, msg, sig, &mldsa.Options{Context: context}) == nil
	}
	return false
}

// ParsePublicKey returns raw as a PublicKey, refusing a length that names no
// admitted algorithm.
//
// Spec: §4.7.9 (Key formats).
func ParsePublicKey(raw []byte) (PublicKey, error) {
	k := PublicKey(bytes.Clone(raw))
	if k.Algorithm() == "" {
		return nil, fmt.Errorf("public key is %d bytes, want %d (Ed25519) or %d (ML-DSA-87)", len(raw), ed25519.PublicKeySize, mldsa.MLDSA87PublicKeySize)
	}
	if k.Algorithm() == AlgorithmMLDSA87 {
		// Every 2592-byte string encodes an ML-DSA-87 key, so this never
		// fails; it keeps a future decoder that validates more from
		// admitting a key verify would then refuse silently.
		if _, err := mldsa.NewPublicKey(mldsa.MLDSA87(), k); err != nil {
			return nil, fmt.Errorf("decode ML-DSA-87 public key: %w", err)
		}
	}
	return k, nil
}

// PublicKeyFromBase64 decodes a standard-base64 public key, the form the key
// file and PODIUM_SIGNATURE_VERIFY_KEY carry, and admits it by length through
// ParsePublicKey.
//
// Spec: §4.7.9 (Key formats).
func PublicKeyFromBase64(s string) (PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return nil, fmt.Errorf("decode public key: %w", err)
	}
	return ParsePublicKey(raw)
}

// Algorithm returns the key's algorithm, or "" for a length no algorithm has.
func (k PrivateKey) Algorithm() Algorithm {
	switch len(k) {
	case ed25519.PrivateKeySize:
		return AlgorithmEd25519
	case mldsa87SeedSize:
		return AlgorithmMLDSA87
	}
	return ""
}

// Equal reports whether k and o are the same private value. It compares in
// constant time, because a private value is secret.
func (k PrivateKey) Equal(o PrivateKey) bool { return subtle.ConstantTimeCompare(k, o) == 1 }

// Public returns the public half of k, or nil for a value of no admitted
// length. ML-DSA-87 derives it from the seed by FIPS 204 key generation.
func (k PrivateKey) Public() PublicKey {
	switch k.Algorithm() {
	case AlgorithmEd25519:
		return PublicKey(ed25519.PrivateKey(k).Public().(ed25519.PublicKey))
	case AlgorithmMLDSA87:
		// NewPrivateKey fails only for a seed that is not 32 bytes, which
		// Algorithm has already excluded.
		priv, err := mldsa.NewPrivateKey(mldsa.MLDSA87(), k)
		if err != nil {
			return nil
		}
		return PublicKey(priv.PublicKey().Bytes())
	}
	return nil
}

// sign returns k's signature over msg. An ML-DSA-87 key signs only under a
// non-empty context, for the reason verify states.
func (k PrivateKey) sign(context string, msg []byte) ([]byte, error) {
	switch k.Algorithm() {
	case AlgorithmEd25519:
		return ed25519.Sign(ed25519.PrivateKey(k), msg), nil
	case AlgorithmMLDSA87:
		if context == "" {
			return nil, errors.New("sign: an ML-DSA-87 key signs only under a purpose context")
		}
		// NewPrivateKey fails only for a seed that is not 32 bytes, and Sign
		// only for a context over 255 bytes, which the fixed purpose
		// contexts are not.
		priv, err := mldsa.NewPrivateKey(mldsa.MLDSA87(), k)
		if err != nil {
			return nil, fmt.Errorf("sign: decode ML-DSA-87 seed: %w", err)
		}
		return priv.Sign(nil, msg, &mldsa.Options{Context: context})
	}
	return nil, fmt.Errorf("sign: %w", errKeyAlgorithm)
}

// ParsePrivateKey returns raw as a PrivateKey, refusing a length that names
// no admitted algorithm.
//
// Spec: §4.7.9 (Key formats).
func ParsePrivateKey(raw []byte) (PrivateKey, error) {
	k := PrivateKey(bytes.Clone(raw))
	if k.Algorithm() == "" {
		return nil, fmt.Errorf("private key is %d bytes, want %d (Ed25519) or %d (ML-DSA-87 seed)", len(raw), ed25519.PrivateKeySize, mldsa87SeedSize)
	}
	return k, nil
}

// GenerateKey returns a new private key of alg.
//
// Spec: §4.7.9 (Key formats).
func GenerateKey(alg Algorithm) (PrivateKey, error) {
	// Both generators read crypto/rand, which does not return an error on the
	// supported platforms, so their error branches have no test.
	switch alg {
	case AlgorithmEd25519:
		_, priv, err := ed25519.GenerateKey(nil)
		if err != nil {
			return nil, fmt.Errorf("sign: generate Ed25519 key: %w", err)
		}
		return PrivateKey(priv), nil
	case AlgorithmMLDSA87:
		priv, err := mldsa.GenerateKey(mldsa.MLDSA87())
		if err != nil {
			return nil, fmt.Errorf("sign: generate ML-DSA-87 key: %w", err)
		}
		return PrivateKey(priv.Bytes()), nil
	}
	return nil, fmt.Errorf("sign: unknown key algorithm %q", alg)
}
