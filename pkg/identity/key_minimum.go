package identity

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rsa"
	"errors"
	"fmt"
)

// MinRSAKeyBits is the smallest RSA modulus, in bits, the registry accepts
// for an identity-provider or runtime key (§6.3.3 Identity key minimum).
const MinRSAKeyBits = 2048

// ErrKeyBelowMinimum reports an identity key of the right type that breaks
// the identity key minimum: an RSA key below MinRSAKeyBits, an ECDSA key
// whose curve does not match its algorithm, or an ML-DSA key of another
// parameter set. A key of the wrong type for its algorithm, or an unknown
// algorithm, wraps ErrUnsupportedKey instead. A runtime keys file entry that
// wraps either refuses the start with config.runtime_keys_unavailable
// (§6.3.2).
var ErrKeyBelowMinimum = errors.New("identity: key below the identity key minimum")

// runtimeAlgorithms is the closed list of algorithms a §6.3.2 runtime record
// may name, written exactly so.
var runtimeAlgorithms = map[string]bool{
	"RS256": true, "RS384": true, "RS512": true,
	"ES256": true, "ES384": true, "ES512": true,
	"EdDSA": true, AlgMLDSA87: true,
}

// CheckKeyMinimum reports whether key may verify tokens of the JWS algorithm
// alg under the identity key minimum. It returns an error wrapping
// ErrKeyBelowMinimum or ErrUnsupportedKey that names the reason, or nil.
//
// Spec: §6.3.2 (Runtime key algorithms), §6.3.3 (Identity key minimum)
func CheckKeyMinimum(alg string, key any) error {
	switch alg {
	case "RS256", "RS384", "RS512":
		k, ok := key.(*rsa.PublicKey)
		if !ok {
			return fmt.Errorf("%w: %s: want RSA, got %s", ErrUnsupportedKey, alg, keyTypeName(key))
		}
		if bits := k.N.BitLen(); bits < MinRSAKeyBits {
			return fmt.Errorf("%w: RSA key is %d bits, want at least %d", ErrKeyBelowMinimum, bits, MinRSAKeyBits)
		}
		return nil
	case "ES256", "ES384", "ES512":
		k, ok := key.(*ecdsa.PublicKey)
		if !ok {
			return fmt.Errorf("%w: %s: want ECDSA, got %s", ErrUnsupportedKey, alg, keyTypeName(key))
		}
		if want := curveAlgorithm(k.Curve); want != alg {
			return fmt.Errorf("%w: %s needs a %s key, got a %s key", ErrKeyBelowMinimum, alg, curveForAlgorithm(alg), curveName(k.Curve))
		}
		return nil
	case "EdDSA":
		if _, ok := key.(ed25519.PublicKey); !ok {
			return fmt.Errorf("%w: EdDSA: want Ed25519, got %s", ErrUnsupportedKey, keyTypeName(key))
		}
		return nil
	case AlgMLDSA87:
		k, ok := key.(*mldsa.PublicKey)
		if !ok {
			return fmt.Errorf("%w: ML-DSA-87: want ML-DSA, got %s", ErrUnsupportedKey, keyTypeName(key))
		}
		if k.Parameters() != mldsa.MLDSA87() {
			return fmt.Errorf("%w: ML-DSA-87 needs an ML-DSA-87 key, got %s", ErrKeyBelowMinimum, keyTypeName(key))
		}
		return nil
	}
	return fmt.Errorf("%w: unknown algorithm %q", ErrUnsupportedKey, alg)
}

// curveAlgorithm returns the only JWS algorithm a key on curve may verify, or
// "" for a curve with no JWS algorithm. golang-jwt checks only the length of
// an ECDSA signature, so without this binding an ES384 token signed by a
// P-256 key, its signature padded to 96 bytes, would verify.
//
// Spec: §6.3.3 (Identity key minimum)
func curveAlgorithm(curve elliptic.Curve) string {
	switch curve {
	case elliptic.P256():
		return "ES256"
	case elliptic.P384():
		return "ES384"
	case elliptic.P521():
		return "ES512"
	}
	return ""
}

// curveForAlgorithm names the curve an ES* algorithm binds to.
func curveForAlgorithm(alg string) string {
	switch alg {
	case "ES256":
		return "P-256"
	case "ES384":
		return "P-384"
	default:
		return "P-521"
	}
}

// curveName names curve for a message.
func curveName(curve elliptic.Curve) string {
	if curve == nil || curve.Params() == nil {
		return "unknown-curve"
	}
	return curve.Params().Name
}

// keyTypeName names a key's type for a message.
func keyTypeName(key any) string {
	switch k := key.(type) {
	case *rsa.PublicKey:
		return "an RSA key"
	case *ecdsa.PublicKey:
		return "an ECDSA key"
	case ed25519.PublicKey:
		return "an Ed25519 key"
	case *mldsa.PublicKey:
		return "an " + k.Parameters().String() + " key"
	default:
		return fmt.Sprintf("%T", key)
	}
}

// checkTokenKeyBinding reports whether a token whose alg header is alg may
// be verified under key. It applies the bindings that the signing method's
// own type check leaves open: an ECDSA key verifies only its curve's
// algorithm. An RSA key verifies every RS* algorithm, and the method type
// checks keep RSA, Ed25519, and ML-DSA keys to their own algorithm families.
//
// Spec: §6.3.3 (Identity key minimum)
func checkTokenKeyBinding(alg string, key any) error {
	k, ok := key.(*ecdsa.PublicKey)
	if !ok {
		return nil
	}
	if want := curveAlgorithm(k.Curve); want != alg {
		return fmt.Errorf("token alg %q does not match the %s key, which verifies only %s", alg, curveName(k.Curve), want)
	}
	return nil
}

// KeyClass classifies an identity key and its JWS algorithm against the CNSA
// suites. The cnsa2 profile uses it to decide which identity keys it admits.
type KeyClass int

const (
	// KeyClassNone is an algorithm and key that meet neither CNSA suite.
	KeyClassNone KeyClass = iota
	// KeyClassCNSA1 is ES384 over P-384, or RS384 or RS512 over RSA of at
	// least 3072 bits.
	KeyClassCNSA1
	// KeyClassCNSA2 is ML-DSA-87.
	KeyClassCNSA2
)

// minCNSA1RSABits is the smallest RSA modulus CNSA 1.0 admits.
const minCNSA1RSABits = 3072

// ClassifyJWSKey returns the CNSA class of a JWS algorithm and the key that
// verifies it. A pair that breaks CheckKeyMinimum is KeyClassNone. RS256 is
// KeyClassNone whatever the key size, because CNSA 1.0 requires SHA-384 or
// stronger.
func ClassifyJWSKey(alg string, key any) KeyClass {
	if CheckKeyMinimum(alg, key) != nil {
		return KeyClassNone
	}
	switch alg {
	case AlgMLDSA87:
		return KeyClassCNSA2
	case "ES384":
		return KeyClassCNSA1
	case "RS384", "RS512":
		if key.(*rsa.PublicKey).N.BitLen() >= minCNSA1RSABits {
			return KeyClassCNSA1
		}
	}
	return KeyClassNone
}
