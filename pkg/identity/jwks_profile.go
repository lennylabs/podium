package identity

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rsa"
	"fmt"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
)

// WithCryptoProfile sets the cryptography profile the verifier applies to
// the issuer's key set (§6.3.3, §13.12). Under cnsa2 a key the profile
// refuses on the identity surface is skipped as a key of an unused type is,
// and a token whose algorithm the profile refuses fails. Without the option
// the verifier runs under the default profile.
func WithCryptoProfile(s cryptoprofile.Settings) OIDCOption {
	return func(v *OIDCVerifier) { v.profile = s }
}

// ProfileClass maps a KeyClass to the class the cryptography profile
// admits by.
func (c KeyClass) ProfileClass() cryptoprofile.Class {
	switch c {
	case KeyClassCNSA2:
		return cryptoprofile.ClassCNSA2
	case KeyClassCNSA1:
		return cryptoprofile.ClassCNSA1
	}
	return cryptoprofile.ClassOther
}

// jwksKeyClass is the strongest class among the algorithms a JWKS key
// verifies: an ML-DSA-87 key is CNSA 2.0, a P-384 key under ES384 and an
// RSA key of at least 3072 bits under RS384 and RS512 are CNSA 1.0, and
// every other key meets neither suite.
func jwksKeyClass(key any) KeyClass {
	switch k := key.(type) {
	case *mldsa.PublicKey:
		return KeyClassCNSA2
	case *ecdsa.PublicKey:
		return ClassifyJWSKey(curveAlgorithm(k.Curve), k)
	case *rsa.PublicKey:
		return ClassifyJWSKey("RS512", k)
	}
	return KeyClassNone
}

// weakKeyWarning is the warning the verifier logs the first time it fetches
// an EC key on P-256 or an OKP key on Ed25519, under every profile, and ""
// for any other key.
//
// Spec: §6.3.3 (Identity key minimum), §13.12 (Posture)
func weakKeyWarning(key any) string {
	switch k := key.(type) {
	case *ecdsa.PublicKey:
		if k.Curve == elliptic.P256() {
			return "is an EC key on P-256 (ES256), a 256-bit elliptic curve; publish a P-384 or ML-DSA-87 key"
		}
	case ed25519.PublicKey:
		return "is an OKP key on Ed25519 (EdDSA); publish a P-384 or ML-DSA-87 key"
	}
	return ""
}

// profileSkipReason is the reason the cnsa2 profile skips key, or "" when
// the settings admit it.
//
// Spec: §6.3.3 (Identity key minimum), §13.12 (Exception levels)
func profileSkipReason(s cryptoprofile.Settings, key any) string {
	if s.Admits(cryptoprofile.Identity, jwksKeyClass(key).ProfileClass()) {
		return ""
	}
	return fmt.Sprintf("the cnsa2 profile refuses the %s on the identity surface", describeJWKSKey(key))
}

// tokenProfileRefusal refuses a token whose algorithm and key the profile
// refuses, such as RS256 under a 3072-bit RSA key admitted at
// identity:cnsa1 for RS384 and RS512.
func tokenProfileRefusal(s cryptoprofile.Settings, alg string, key any) error {
	if s.Admits(cryptoprofile.Identity, ClassifyJWSKey(alg, key).ProfileClass()) {
		return nil
	}
	return fmt.Errorf("the cnsa2 profile refuses a %s token on the identity surface", alg)
}

// describeJWKSKey names the type of a JWKS key the profile skips in a log
// line; an ML-DSA-87 key is never skipped.
func describeJWKSKey(key any) string {
	switch k := key.(type) {
	case *ecdsa.PublicKey:
		return "EC key on " + curveName(k.Curve)
	case *rsa.PublicKey:
		return fmt.Sprintf("%d-bit RSA key", k.N.BitLen())
	case ed25519.PublicKey:
		return "OKP key on Ed25519"
	}
	return fmt.Sprintf("%T key", key)
}
