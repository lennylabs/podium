package sigstoreharness

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"strconv"
	"testing"
	"time"
)

// SignedAtPrefix is the §4.7.11 prefix of the signed-time subject of a
// key-signed statement.
const SignedAtPrefix = ".podium/signed-at/"

// WithSigningKey signs the envelope with key and writes a public key hint
// in place of the leaf certificate, which is the §4.7.11 key-signed bundle
// that `cosign attest-blob --key` writes. key is an ECDSA P-256 or P-384
// key, or an ML-DSA private key. The other options still apply, so a test
// can add a timestamp or a log entry to a key-signed bundle.
func WithSigningKey(key crypto.Signer) BundleOpt {
	return func(c *bundleConfig) { c.signingKey, c.noCert = key, true }
}

// WithSigningHash makes an ECDSA signing key sign the digest of hash in
// place of the digest its curve takes, such as a P-384 signature over a
// SHA-256 digest, which §4.7.11 refuses.
func WithSigningHash(hash crypto.Hash) BundleOpt { return func(c *bundleConfig) { c.signHash = hash } }

// WithRawECDSASignature writes an ECDSA signature as the fixed-width
// concatenation r||s (IEEE P1363) in place of its DER encoding, which
// §4.7.11 refuses.
func WithRawECDSASignature() BundleOpt { return func(c *bundleConfig) { c.rawSig = true } }

// rawECDSASignature converts the DER ECDSA signature der under a key of
// curve into r||s, each padded to the curve's byte length.
func rawECDSASignature(der []byte, curve elliptic.Curve) ([]byte, error) {
	var v struct{ R, S *big.Int }
	if _, err := asn1.Unmarshal(der, &v); err != nil {
		return nil, fmt.Errorf("decode the DER signature: %w", err)
	}
	n := (curve.Params().BitSize + 7) / 8
	out := make([]byte, 2*n)
	v.R.FillBytes(out[:n])
	v.S.FillBytes(out[n:])
	return out, nil
}

// WithSigningContext makes an ML-DSA signing key sign under context, which
// §4.7.11 refuses for any context but the empty one.
func WithSigningContext(context string) BundleOpt {
	return func(c *bundleConfig) { c.signContext = context }
}

// WithKeyID sets the keyid member of the envelope's signature, which lies
// outside the signed bytes.
func WithKeyID(id string) BundleOpt { return func(c *bundleConfig) { c.keyID = id } }

// WithKeyHint sets the public key hint of a bundle without a certificate,
// which lies outside the signed bytes.
func WithKeyHint(hint string) BundleOpt { return func(c *bundleConfig) { c.hint = hint } }

// NewSigningKey returns a fresh ECDSA P-256 key, an algorithm a §4.7.11
// key-based signer takes.
func NewSigningKey(tb testing.TB) *ecdsa.PrivateKey {
	tb.Helper()
	key, err := newECKey()
	must(tb, err)
	return key
}

// NewP384SigningKey returns a fresh ECDSA P-384 key, which a §4.7.11
// key-based signer takes with SHA-384.
func NewP384SigningKey(tb testing.TB) *ecdsa.PrivateKey {
	tb.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	must(tb, err)
	return key
}

// NewMLDSASigningKey returns a fresh ML-DSA key of params. A §4.7.11
// key-based signer takes ML-DSA-87 alone, so a test passes another
// parameter set to pin its refusal.
func NewMLDSASigningKey(tb testing.TB, params mldsa.Parameters) *mldsa.PrivateKey {
	tb.Helper()
	key, err := mldsa.GenerateKey(params)
	must(tb, err)
	return key
}

// PublicKeyPEM returns pub as one PEM block of type PUBLIC KEY, as
// `cosign generate-key-pair` writes it to cosign.pub: the §4.7.11
// public_key of a key-based signer.
func PublicKeyPEM(tb testing.TB, pub crypto.PublicKey) string {
	tb.Helper()
	der, err := x509.MarshalPKIXPublicKey(pub)
	must(tb, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

// KeyIdentifier returns the §4.7.11 identifier of a key-based signer:
// sha256: and the hexadecimal SHA-256 digest of its DER
// SubjectPublicKeyInfo encoding.
func KeyIdentifier(tb testing.TB, pub crypto.PublicKey) string {
	tb.Helper()
	der, err := x509.MarshalPKIXPublicKey(pub)
	must(tb, err)
	sum := sha256.Sum256(der)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// SignedTimeSubject returns the signed-time subject of t whose digest is
// the layer digest layerHex, as `podium attest --signed-time` writes it.
func SignedTimeSubject(t time.Time, layerHex string) Subject {
	return Subject{Name: SignedAtPrefix + strconv.FormatInt(t.Unix(), 10), SHA256: layerHex}
}
