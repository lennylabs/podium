package sign_test

import (
	"crypto"
	"crypto/mldsa"
	"strings"
	"testing"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/sign"
)

// TestKeySignedAlgorithms_Accepted verifies a key-signed bundle under each
// algorithm a key-based signer takes, ECDSA P-384 over SHA-384 and
// ML-DSA-87 under the empty context beside P-256, and pins each key's
// algorithm, CNSA class, and identifier.
//
// Spec: §4.7.11 (Key-based signers)
func TestKeySignedAlgorithms_Accepted(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	for _, c := range []struct {
		name  string
		key   crypto.Signer
		alg   sign.AttestationKeyAlgorithm
		class sign.CNSAClass
		label string
	}{
		{"P-256", sh.NewSigningKey(t), sign.AttestationKeyP256, sign.CNSANone, "ECDSA P-256"},
		{"P-384", sh.NewP384SigningKey(t), sign.AttestationKeyP384, sign.CNSA10, "ECDSA P-384"},
		{"ML-DSA-87", sh.NewMLDSASigningKey(t, mldsa.MLDSA87()), sign.AttestationKeyMLDSA87, sign.CNSA20, "ML-DSA-87"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := sign.AttestationSigner{PublicKey: sh.PublicKeyPEM(t, c.key.Public())}
			k := mustKey(t, s)
			if k.Algorithm() != c.alg || k.CNSAClass() != c.class || k.Algorithm().String() != c.label {
				t.Fatalf("algorithm %v (%s), class %v; want %v (%s), %v", k.Algorithm(), k.Algorithm(), k.CNSAClass(), c.alg, c.label, c.class)
			}
			if k.ID() != sh.KeyIdentifier(t, c.key.Public()) {
				t.Fatalf("ID = %s, want %s", k.ID(), sh.KeyIdentifier(t, c.key.Public()))
			}
			if (k.MLDSAPublicKey() != nil) != (c.alg == sign.AttestationKeyMLDSA87) {
				t.Fatalf("MLDSAPublicKey = %v for %s", k.MLDSAPublicKey(), c.name)
			}
			v, err := sign.VerifyKeySignedAttestation(h.DSSEBundle(keyStatement(t), sh.WithSigningKey(c.key)), k)
			if err != nil {
				t.Fatalf("VerifyKeySignedAttestation: %v", err)
			}
			if err := v.AcceptsSigner(s); err != nil || !v.AttestedTime.Equal(signedAt) {
				t.Fatalf("AcceptsSigner = %v, attested time %s", err, v.AttestedTime)
			}
		})
	}
	if got := sign.AttestationKeyAlgorithm(0).String(); got != "unknown" {
		t.Fatalf("zero algorithm = %q", got)
	}
}

// TestKeySignedAlgorithms_Refusals refuses a P-384 signature over a SHA-256
// digest, a P-256 signature over a SHA-384 digest, an ML-DSA-87 signature
// under a non-empty context, a signature of one algorithm checked under a
// key of another, and an ECDSA signature written as raw r||s in place of
// DER, each with the reason signature.
//
// Spec: §4.7.11 (Key-based signers)
func TestKeySignedAlgorithms_Refusals(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	p256, p384 := sh.NewSigningKey(t), sh.NewP384SigningKey(t)
	ml := sh.NewMLDSASigningKey(t, mldsa.MLDSA87())
	for _, c := range []struct {
		name   string
		signer crypto.Signer
		opts   []sh.BundleOpt
		under  crypto.PublicKey
	}{
		{"P-384 over SHA-256", p384, []sh.BundleOpt{sh.WithSigningHash(crypto.SHA256)}, p384.Public()},
		{"P-256 over SHA-384", p256, []sh.BundleOpt{sh.WithSigningHash(crypto.SHA384)}, p256.Public()},
		{"ML-DSA-87 under an artifact context", ml, []sh.BundleOpt{sh.WithSigningContext("podium/artifact/v1")}, ml.Public()},
		{"ML-DSA-87 signature under a P-384 key", ml, nil, p384.Public()},
		{"P-384 signature under an ML-DSA-87 key", p384, nil, ml.Public()},
		{"P-256 signature under a P-384 key", p256, nil, p384.Public()},
		{"P-256 signature as raw r||s", p256, []sh.BundleOpt{sh.WithRawECDSASignature()}, p256.Public()},
		{"P-384 signature as raw r||s", p384, []sh.BundleOpt{sh.WithRawECDSASignature()}, p384.Public()},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			opts := append([]sh.BundleOpt{sh.WithSigningKey(c.signer)}, c.opts...)
			raw := h.DSSEBundle(keyStatement(t), opts...)
			key := mustKey(t, sign.AttestationSigner{PublicKey: sh.PublicKeyPEM(t, c.under)})
			_, err := sign.VerifyKeySignedAttestation(raw, key)
			wantReason(t, err, sign.ReasonSignature)
		})
	}
}

// TestParseAttestationPublicKey_NamesTheAcceptedAlgorithms pins the refusal
// text of a key of another parameter set, which names the accepted keys.
//
// Spec: §4.7.11 (Key-based signers)
func TestParseAttestationPublicKey_NamesTheAcceptedAlgorithms(t *testing.T) {
	t.Parallel()
	_, err := sign.ParseAttestationPublicKey(sh.PublicKeyPEM(t, sh.NewMLDSASigningKey(t, mldsa.MLDSA65()).Public()))
	if err == nil || !strings.Contains(err.Error(), "ML-DSA-65") || !strings.Contains(err.Error(), "ECDSA P-256, ECDSA P-384, or ML-DSA-87") {
		t.Fatalf("refusal %v", err)
	}
}

// TestVerifyKeySigned_NoKey refuses a key that no parse produced.
//
// Spec: §4.7.11 (Key-based signers)
func TestVerifyKeySigned_NoKey(t *testing.T) {
	t.Parallel()
	if _, err := sign.VerifyKeySignedAttestation([]byte("{}"), sign.AttestationPublicKey{}); err == nil {
		t.Fatal("a zero key verified")
	}
}
