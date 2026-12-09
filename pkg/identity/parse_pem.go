package identity

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
)

// ErrUnsupportedKey is returned when ParsePublicKeyPEM is asked
// to validate a key whose type doesn't match algorithm.
var ErrUnsupportedKey = errors.New("identity: unsupported public key type")

// ParsePublicKeyPEM decodes a PKIX public key PEM block and confirms it
// meets the identity key minimum for algorithm. algorithm is one of the JWS
// names a §6.3.2 runtime record may carry, written exactly so: RS256, RS384,
// and RS512 take an RSA key of at least 2048 bits; ES256, ES384, and ES512
// take a P-256, P-384, or P-521 key; EdDSA takes an Ed25519 key; ML-DSA-87
// takes an ML-DSA-87 key in the RFC 9881 PKIX form. The matched key is
// returned with the strict type the JWT verifier wants. A key that breaks the
// minimum yields an error wrapping ErrKeyBelowMinimum.
//
// Spec: §6.3.2 (Runtime key algorithms)
func ParsePublicKeyPEM(pemData, algorithm string) (any, error) {
	if !runtimeAlgorithms[algorithm] {
		return nil, fmt.Errorf("%w: unknown algorithm %q; use one of RS256, RS384, RS512, ES256, ES384, ES512, EdDSA, or ML-DSA-87", ErrUnsupportedKey, algorithm)
	}
	block, _ := pem.Decode([]byte(pemData))
	if block == nil {
		return nil, fmt.Errorf("identity: no PEM block found")
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		// Fall back to RSA-only PKCS#1 PEMs the operator may paste.
		rsaPub, err2 := x509.ParsePKCS1PublicKey(block.Bytes)
		if err2 != nil {
			return nil, fmt.Errorf("identity: parse PKIX key: %w", err)
		}
		pub = rsaPub
	}
	if err := CheckKeyMinimum(algorithm, pub); err != nil {
		return nil, err
	}
	return pub, nil
}
