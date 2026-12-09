package cryptoprofile

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
)

// Class is the CNSA suite an algorithm meets.
type Class int

// The classes, from the weakest.
const (
	// ClassOther meets neither suite, such as Ed25519, ECDSA P-256, an RSA
	// key under SHA-256, or an SSH key exchange.
	ClassOther Class = iota
	// ClassCNSA1 meets CNSA 1.0 alone, such as ECDSA P-384.
	ClassCNSA1
	// ClassCNSA2 meets CNSA 2.0, which is ML-DSA-87.
	ClassCNSA2
)

// String names the class for a log line.
func (c Class) String() string {
	switch c {
	case ClassCNSA2:
		return "CNSA 2.0"
	case ClassCNSA1:
		return "CNSA 1.0"
	}
	return "neither CNSA suite"
}

// Admits reports whether the settings admit an algorithm of class c on
// surface. Under default every class is admitted. Under cnsa2 a CNSA 2.0
// algorithm is admitted everywhere, a CNSA 1.0 algorithm needs an entry of
// either level, and any other algorithm needs a bare entry.
//
// Spec: §13.12 (Exception levels)
func (s Settings) Admits(surface Surface, c Class) bool {
	if !s.CNSA2() {
		return true
	}
	switch c {
	case ClassCNSA2:
		return true
	case ClassCNSA1:
		return s.Level(surface) >= CNSA1Entry
	}
	return s.Level(surface) == BareEntry
}

// PublicKeyClass returns the class of a TLS certificate key under the
// client-certificate rule: an ML-DSA-87 key is CNSA 2.0, an ECDSA P-384 key
// is CNSA 1.0, and every other key, RSA included, needs a bare entry.
//
// Spec: §13.12 (Client certificates)
func PublicKeyClass(pub any) Class {
	switch k := pub.(type) {
	case *mldsa.PublicKey:
		if k.Parameters() == mldsa.MLDSA87() {
			return ClassCNSA2
		}
	case *ecdsa.PublicKey:
		if k.Curve == elliptic.P384() {
			return ClassCNSA1
		}
	}
	return ClassOther
}

// Curve256 reports whether pub is a key on a 256-bit elliptic curve, ECDSA
// P-256 or Ed25519, which the posture table warns about under every profile.
//
// Spec: §13.12 (Posture)
func Curve256(pub any) bool {
	switch k := pub.(type) {
	case ed25519.PublicKey:
		return true
	case *ecdsa.PublicKey:
		return k.Curve == elliptic.P256()
	}
	return false
}

// DescribePublicKey names the algorithm of a key for a posture row or a
// violation message.
func DescribePublicKey(pub any) string {
	switch k := pub.(type) {
	case *mldsa.PublicKey:
		return k.Parameters().String()
	case *ecdsa.PublicKey:
		return "ECDSA " + k.Curve.Params().Name
	case ed25519.PublicKey:
		return "Ed25519"
	case *rsa.PublicKey:
		return fmt.Sprintf("RSA-%d", k.N.BitLen())
	}
	return fmt.Sprintf("%T", pub)
}

// errNoCertificate marks PEM data that holds no CERTIFICATE block.
var errNoCertificate = errors.New("no CERTIFICATE block")

// CertificatePublicKey returns the public key of the first certificate in
// PEM data, the form a TLS client certificate file takes.
func CertificatePublicKey(pemData []byte) (any, error) {
	for {
		var block *pem.Block
		block, pemData = pem.Decode(pemData)
		if block == nil {
			return nil, errNoCertificate
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse certificate: %w", err)
		}
		return cert.PublicKey, nil
	}
}
