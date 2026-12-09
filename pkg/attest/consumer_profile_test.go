package attest_test

import (
	"crypto"
	"crypto/mldsa"
	"encoding/json"
	"strings"
	"testing"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/version"
)

// profileSettings parses a cnsa2 profile with the given exception entries.
func profileSettings(t *testing.T, entries string) cryptoprofile.Settings {
	t.Helper()
	s, err := cryptoprofile.Parse("cnsa2", true, entries)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// wantProfileFailure asserts err is the attestation check failure that the
// profile caused: materialize.crypto_profile_violation with the surface
// attestation.
func wantProfileFailure(t *testing.T, err error, detail string) {
	t.Helper()
	f, ok := attest.FailureOf(err)
	if !ok || f.Code != cryptoprofile.CodeMaterializeViolation || f.Details()["surface"] != "attestation" || !strings.Contains(err.Error(), detail) {
		t.Fatalf("err = %v, want a crypto_profile_violation (attestation) naming %q", err, detail)
	}
}

// Spec: §4.7.11 (Cryptography profile) — under cnsa2 a consumer accepts a
// bundle of an ML-DSA-87 key-based signer whose subjects carry sha384, and
// refuses with materialize.crypto_profile_violation (surface attestation) a
// bundle whose subject lacks sha384, a bundle of a P-384 signer without
// attestation:cnsa1, and a bundle of a certificate signer without a bare
// attestation entry; a bare entry admits each, and under warn the failure is
// a warning.
func TestChecker_CryptoProfile(t *testing.T) {
	t.Parallel()
	f := newConsumerFixture(t)
	d2 := signerDigest2(t, map[string][]byte{"ARTIFACT.md": []byte(agentPlainMD)})
	f.served.Record.RecordVersion = version.DeliveryRecordV3
	keyRule := func(key crypto.Signer, mode string) string {
		pem, _ := json.Marshal(sh.PublicKeyPEM(t, key.Public()))
		return `{"ids":["finance/**"],"mode":"` + mode + `","requirements":[{"signers":[{"public_key":` + string(pem) + `}]}]}`
	}
	keyBundle := func(key crypto.Signer, sha384 string) []byte {
		sub := sh.Subject{Name: "finance/pay@2.0.0", SHA256: strings.TrimPrefix(f.digest, "sha256:"), SHA384: strings.TrimPrefix(sha384, "sha384:")}
		b := f.h.DSSEBundle(sh.Statement(t, slsaType, sub), sh.WithSigningKey(key))
		f.src.bundles[attest.AttestationDigest(b)] = b
		return b
	}
	check := func(c *attest.Checker, s cryptoprofile.Settings, b []byte) (attest.Result, error) {
		c.Profile = s
		f.setReferences(t, b)
		return f.verify(c, "finance/pay", "")
	}
	ml := sh.NewMLDSASigningKey(t, mldsa.MLDSA87())
	p384 := sh.NewP384SigningKey(t)
	strict := profileSettings(t, "")

	// An ML-DSA-87 signer with sha384 subjects needs no entry.
	if _, err := check(f.checker(t, keyRule(ml, "require")), strict, keyBundle(ml, d2)); err != nil {
		t.Fatalf("ML-DSA-87 with sha384: %v", err)
	}
	// Without sha384 the profile keeps the bundle from meeting the rule.
	_, err := check(f.checker(t, keyRule(ml, "require")), strict, keyBundle(ml, ""))
	wantProfileFailure(t, err, "without a sha384 digest")
	// A bare entry admits it.
	if _, err := check(f.checker(t, keyRule(ml, "require")), profileSettings(t, "attestation"), keyBundle(ml, "")); err != nil {
		t.Fatalf("bare entry: %v", err)
	}
	// A P-384 signer needs attestation:cnsa1.
	_, err = check(f.checker(t, keyRule(p384, "require")), strict, keyBundle(p384, d2))
	wantProfileFailure(t, err, "refuses the ECDSA P-384")
	if _, err := check(f.checker(t, keyRule(p384, "require")), profileSettings(t, "attestation:cnsa1"), keyBundle(p384, d2)); err != nil {
		t.Fatalf("attestation:cnsa1: %v", err)
	}
	// A certificate signer needs a bare entry.
	_, err = check(f.checker(t, requireRule("require", "finance/**")), strict, f.bundle)
	wantProfileFailure(t, err, "refuses the certificate signer")
	if _, err := check(f.checker(t, requireRule("require", "finance/**")), profileSettings(t, "attestation"), f.bundle); err != nil {
		t.Fatalf("certificate signer with a bare entry: %v", err)
	}
	// Under warn the failure is a warning that carries the code.
	res, err := check(f.checker(t, keyRule(ml, "warn")), strict, keyBundle(ml, ""))
	if err != nil || len(res.Warnings) != 1 || res.Warnings[0].Code != cryptoprofile.CodeMaterializeViolation {
		t.Fatalf("warn: result %+v, err %v", res, err)
	}
	// The default profile admits every one of them.
	if _, err := check(f.checker(t, keyRule(ml, "require")), cryptoprofile.Settings{}, keyBundle(ml, "")); err != nil {
		t.Fatalf("default profile: %v", err)
	}
}

// Spec: §4.7.11 (Cryptography profile), §13.12 (Evaluation) — the signers a
// consumer's policy files name are listed with their file, and under cnsa2
// each one the profile refuses is a startup violation of the attestation
// surface.
func TestPolicy_ProfileViolations(t *testing.T) {
	t.Parallel()
	f := newConsumerFixture(t)
	ml := sh.NewMLDSASigningKey(t, mldsa.MLDSA87())
	pem, _ := json.Marshal(sh.PublicKeyPEM(t, ml.Public()))
	keyRule := `{"ids":["finance/**"],"mode":"none","requirements":[{"signers":[{"public_key":` + string(pem) + `}]}]}`
	p := f.checker(t, requireRule("require", "finance/**"), keyRule).Policy
	signers := p.Signers()
	if len(signers) != 2 || signers[0].Path == "" || signers[0].Signer.Issuer == "" || signers[1].Signer.PublicKey == "" {
		t.Fatalf("Signers = %+v", signers)
	}
	v := p.ProfileViolations(profileSettings(t, ""))
	if len(v) != 1 || v[0].Surface != cryptoprofile.Attestation || v[0].Entry != "attestation" || !strings.Contains(v[0].Detail, "certificate signer") || !strings.HasPrefix(v[0].Setting, "the policy file ") {
		t.Fatalf("violations = %+v", v)
	}
	if v := p.ProfileViolations(profileSettings(t, "attestation")); len(v) != 0 {
		t.Fatalf("bare entry violations = %+v", v)
	}
	var nilPolicy *attest.Policy
	if nilPolicy.Signers() != nil || len(nilPolicy.ProfileViolations(profileSettings(t, ""))) != 0 {
		t.Fatal("a nil policy names signers")
	}
}
