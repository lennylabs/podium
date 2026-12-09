package sign_test

import (
	"crypto/mldsa"
	"strings"
	"testing"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/sign"
)

// TestAttestationSigner_ProfileRefusal pins the §4.7.11 cryptography profile
// rule for each kind of signer: under cnsa2 a certificate signer and a P-256
// key-based signer need a bare attestation entry, a P-384 key-based signer
// an entry of either level, and an ML-DSA-87 key-based signer none; unless
// attestation has a bare entry, a bundle of an ML-DSA-87 or P-384 signer
// meets nothing while a subject lacks a sha384 member.
//
// Spec: §4.7.11 (Cryptography profile), §13.12 (Exception levels)
func TestAttestationSigner_ProfileRefusal(t *testing.T) {
	t.Parallel()
	def, _ := cryptoprofile.Parse("default", true, "")
	strict, _ := cryptoprofile.Parse("cnsa2", true, "")
	cnsa1, _ := cryptoprofile.Parse("cnsa2", true, "attestation:cnsa1")
	bare, _ := cryptoprofile.Parse("cnsa2", true, "attestation")
	cert := sign.AttestationSigner{Issuer: "https://token.actions.githubusercontent.com", Identity: "https://github.com/acme/skills/.github/workflows/attest.yml@refs/heads/main"}
	p256 := sign.AttestationSigner{PublicKey: sh.PublicKeyPEM(t, sh.NewSigningKey(t).Public())}
	p384 := sign.AttestationSigner{PublicKey: sh.PublicKeyPEM(t, sh.NewP384SigningKey(t).Public())}
	ml := sign.AttestationSigner{PublicKey: sh.PublicKeyPEM(t, sh.NewMLDSASigningKey(t, mldsa.MLDSA87()).Public())}
	broken := sign.AttestationSigner{PublicKey: "not a key"}
	with384 := sign.AttestationStatement{Subjects: []sign.AttestationSubject{{Name: "a", Digest: map[string]string{"sha256": "00", "sha384": "11"}}}}
	without := sign.AttestationStatement{Subjects: []sign.AttestationSubject{{Name: "a", Digest: map[string]string{"sha256": "00", "sha384": "11"}}, {Name: "b", Digest: map[string]string{"sha256": "22"}}}}
	for _, c := range []struct {
		signer sign.AttestationSigner
		class  cryptoprofile.Class
		name   string
	}{
		{cert, cryptoprofile.ClassOther, `the certificate signer "https://github.com/acme/skills`},
		{p256, cryptoprofile.ClassOther, "the ECDSA P-256 key-based signer sha256:"},
		{p384, cryptoprofile.ClassCNSA1, "the ECDSA P-384 key-based signer sha256:"},
		{ml, cryptoprofile.ClassCNSA2, "the ML-DSA-87 key-based signer sha256:"},
		{broken, cryptoprofile.ClassOther, "a key-based signer whose key does not parse"},
	} {
		if got := c.signer.ProfileClass(); got != c.class {
			t.Errorf("%s: class %v, want %v", c.name, got, c.class)
		}
		if got := c.signer.ProfileName(); !strings.HasPrefix(got, c.name) {
			t.Errorf("ProfileName = %q, want prefix %q", got, c.name)
		}
	}
	cases := []struct {
		name   string
		set    cryptoprofile.Settings
		signer sign.AttestationSigner
		st     sign.AttestationStatement
		want   string
	}{
		{"default admits a certificate signer", def, cert, without, ""},
		{"cnsa2 refuses a certificate signer", strict, cert, with384, "refuses the certificate signer"},
		{"cnsa1 refuses a P-256 signer", cnsa1, p256, with384, "refuses the ECDSA P-256"},
		{"bare admits a P-256 signer without sha384", bare, p256, without, ""},
		{"bare admits a certificate signer", bare, cert, without, ""},
		{"cnsa2 refuses a P-384 signer", strict, p384, with384, "refuses the ECDSA P-384"},
		{"cnsa1 admits a P-384 signer with sha384", cnsa1, p384, with384, ""},
		{"cnsa1 refuses a P-384 subject without sha384", cnsa1, p384, without, "without a sha384 digest"},
		{"cnsa2 admits an ML-DSA-87 signer with sha384", strict, ml, with384, ""},
		{"cnsa2 refuses an ML-DSA-87 subject without sha384", strict, ml, without, "without a sha384 digest"},
		{"bare admits an ML-DSA-87 subject without sha384", bare, ml, without, ""},
	}
	for _, tc := range cases {
		got := sign.ProfileRefusal(tc.set, tc.signer, tc.st)
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: ProfileRefusal = %q, want %q", tc.name, got, tc.want)
		}
	}
}
