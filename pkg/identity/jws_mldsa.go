package identity

import (
	"crypto/mldsa"
	"errors"

	"github.com/golang-jwt/jwt/v5"
)

// AlgMLDSA87 is the JWS algorithm name of ML-DSA-87 (RFC 9964).
const AlgMLDSA87 = "ML-DSA-87"

// signingMethodMLDSA87 implements jwt.SigningMethod for ML-DSA-87. The
// signature is the FIPS 204 signature over the JWS signing input with the
// empty context string, which RFC 9964 requires for JOSE.
//
// Spec: §6.3.2, §6.3.3
type signingMethodMLDSA87 struct{}

// SigningMethodMLDSA87 is the ML-DSA-87 JWS signing method. golang-jwt has no
// ML-DSA method of its own, so this package registers it under AlgMLDSA87;
// the parser looks a method up by the token's alg header.
var SigningMethodMLDSA87 jwt.SigningMethod = signingMethodMLDSA87{}

func init() {
	jwt.RegisterSigningMethod(AlgMLDSA87, func() jwt.SigningMethod { return SigningMethodMLDSA87 })
}

// errMLDSAVerification reports an ML-DSA-87 JWS signature that does not
// verify.
var errMLDSAVerification = errors.New("ML-DSA-87 signature is invalid")

// Alg returns the JWS algorithm name.
func (signingMethodMLDSA87) Alg() string { return AlgMLDSA87 }

// Verify checks sig over signingString under an ML-DSA-87 public key. A key
// of another parameter set is refused, because the algorithm names one
// parameter set (RFC 9964).
func (signingMethodMLDSA87) Verify(signingString string, sig []byte, key any) error {
	pub, ok := key.(*mldsa.PublicKey)
	if !ok {
		return jwt.ErrInvalidKeyType
	}
	if pub.Parameters() != mldsa.MLDSA87() {
		return jwt.ErrInvalidKeyType
	}
	if err := mldsa.Verify(pub, []byte(signingString), sig, nil); err != nil {
		return errMLDSAVerification
	}
	return nil
}

// Sign signs signingString under an ML-DSA-87 private key with the empty
// context. Podium verifies identity tokens and does not issue them; tests and
// tools/minttoken use Sign to mint tokens a runtime would.
func (signingMethodMLDSA87) Sign(signingString string, key any) ([]byte, error) {
	priv, ok := key.(*mldsa.PrivateKey)
	if !ok {
		return nil, jwt.ErrInvalidKeyType
	}
	if priv.PublicKey().Parameters() != mldsa.MLDSA87() {
		return nil, jwt.ErrInvalidKeyType
	}
	return priv.Sign(nil, []byte(signingString), nil)
}
