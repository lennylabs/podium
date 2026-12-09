package sign_test

import (
	"bytes"
	"crypto/mldsa"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/sign"
)

// fixedMLDSAKey is the ML-DSA-87 key of the seed 0, 1, ..., 31, so the
// pinned values below are reproducible.
func fixedMLDSAKey(t testing.TB) *mldsa.PrivateKey {
	t.Helper()
	seed := make([]byte, mldsa.PrivateKeySize)
	for i := range seed {
		seed[i] = byte(i)
	}
	k, err := mldsa.NewPrivateKey(mldsa.MLDSA87(), seed)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// fixedStatement is a statement file's bytes, with its final line feed.
var fixedStatement = []byte(`{"_type":"https://in-toto.io/Statement/v1","subject":[{"name":".podium/layer","digest":{"sha256":"` +
	"4de0950d3059f16f0c7df63720f52f762e46607015345734e1cf31e3b3f8a10c" + `"}},{"name":".podium/signed-at/1768478400","digest":{"sha256":"` +
	"4de0950d3059f16f0c7df63720f52f762e46607015345734e1cf31e3b3f8a10c" + `"}}],"predicateType":"https://lennylabs.github.io/podium/attestation/subjects/v1","predicate":{}}` + "\n")

// TestStatementPAE pins the DSSE pre-authentication encoding of a statement
// file: the in-toto payload type and the file's bytes, its final line feed
// included.
//
// Spec: §7.3.5 (External signing)
func TestStatementPAE(t *testing.T) {
	t.Parallel()
	got := sign.StatementPAE(fixedStatement)
	want := append([]byte("DSSEv1 28 application/vnd.in-toto+json "+strconv.Itoa(len(fixedStatement))+" "), fixedStatement...)
	if !bytes.Equal(got, want) {
		t.Fatalf("PAE = %q, want %q", got, want)
	}
	if !bytes.Equal(got, sh.PAE(sh.InTotoPayloadType, fixedStatement)) {
		t.Fatal("PAE differs from the harness encoding")
	}
}

// pinnedMu is the external mu of the PAE of fixedStatement under
// fixedMLDSAKey. TestExternalMu_OpenSSL checks the computation against an
// independent implementation where the host provides one.
const pinnedMu = "a198d60ad551cc38c20a43961fa69d7ea345d78d11a690e43cb241c41c71fa6924169e190368feede9513d98f0da3543026913b1cb189f9d98f84bffb8960115"

// TestExternalMu pins the FIPS 204 external mu of a statement's PAE.
//
// Spec: §7.3.5 (External signing)
func TestExternalMu(t *testing.T) {
	t.Parallel()
	k := fixedMLDSAKey(t)
	mu := sign.ExternalMu(k.PublicKey(), sign.StatementPAE(fixedStatement))
	if len(mu) != 64 {
		t.Fatalf("mu is %d bytes", len(mu))
	}
	if got := hex.EncodeToString(mu); got != pinnedMu {
		t.Fatalf("mu = %s, want %s", got, pinnedMu)
	}
}

// openSSLWithMLDSA returns the path of an OpenSSL 3.5 or later binary, or
// skips the test with the reason.
func openSSLWithMLDSA(t *testing.T) string {
	t.Helper()
	bin, err := exec.LookPath("openssl")
	if err != nil {
		t.Skip("no openssl on PATH; the external-mu interoperability check needs OpenSSL 3.5 or later")
	}
	out, err := exec.Command(bin, "version").Output()
	m := regexp.MustCompile(`OpenSSL (\d+)\.(\d+)`).FindSubmatch(out)
	if err != nil || m == nil {
		t.Skipf("openssl version did not report a version: %v", err)
	}
	major, _ := strconv.Atoi(string(m[1]))
	minor, _ := strconv.Atoi(string(m[2]))
	if major < 3 || major == 3 && minor < 5 {
		t.Skipf("%s is older than OpenSSL 3.5, which signs ML-DSA-87", out)
	}
	return bin
}

// TestExternalMu_OpenSSL signs the .mu value in OpenSSL's external-mu mode
// and the .pae bytes with the empty context, and verifies both signatures
// over the PAE under the key, as the external signing flow does.
//
// Spec: §7.3.5 (External signing), §4.7.11 (Key-based signers)
func TestExternalMu_OpenSSL(t *testing.T) {
	t.Parallel()
	bin := openSSLWithMLDSA(t)
	k := fixedMLDSAKey(t)
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "key.pem")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	pae := sign.StatementPAE(fixedStatement)
	paePath, muPath := filepath.Join(dir, "s.pae"), filepath.Join(dir, "s.mu")
	if err := os.WriteFile(paePath, pae, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(muPath, sign.ExternalMu(k.PublicKey(), pae), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]string{
		"pae": {"pkeyutl", "-sign", "-rawin", "-inkey", keyPath, "-in", paePath},
		"mu":  {"pkeyutl", "-sign", "-inkey", keyPath, "-in", muPath, "-pkeyopt", "mu:1"},
	} {
		sig, err := exec.Command(bin, args...).Output()
		if err != nil {
			t.Fatalf("openssl %s: %v", name, err)
		}
		if err := mldsa.Verify(k.PublicKey(), pae, sig, nil); err != nil {
			t.Fatalf("the signature of the %s file does not verify over the PAE: %v", name, err)
		}
	}
}

// TestBuildKeySignedBundle builds the bundle of a statement and a signature
// made outside Podium, which verifies under the key, names the key's
// identifier in its hint, and carries no keyid, certificate, log entry, or
// timestamp. A signature under another key builds a bundle that does not
// verify.
//
// Spec: §7.3.5 (Importing bundles), §4.7.11 (Key-based signers)
func TestBuildKeySignedBundle(t *testing.T) {
	t.Parallel()
	k := fixedMLDSAKey(t)
	key := mustKey(t, sign.AttestationSigner{PublicKey: sh.PublicKeyPEM(t, k.Public())})
	sig, err := k.Sign(nil, sign.StatementPAE(fixedStatement), &mldsa.Options{})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := sign.BuildKeySignedBundle(fixedStatement, sig, key)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	vm := doc["verificationMaterial"].(map[string]any)
	if doc["mediaType"] != sh.BundleMediaTypeV03 || vm["publicKey"].(map[string]any)["hint"] != key.ID() || len(vm) != 1 {
		t.Fatalf("bundle %s", raw)
	}
	if bytes.Contains(raw, []byte("keyid")) {
		t.Fatalf("bundle carries a keyid: %s", raw)
	}
	v, err := sign.VerifyKeySignedAttestation(raw, key)
	if err != nil {
		t.Fatalf("VerifyKeySignedAttestation: %v", err)
	}
	if v.Key != key.ID() || v.AttestedTime.Unix() != 1768478400 {
		t.Fatalf("verified %+v", v)
	}
	again, _ := sign.BuildKeySignedBundle(fixedStatement, sig, key)
	if !bytes.Equal(raw, again) {
		t.Fatal("one statement and signature built two byte sequences")
	}
	other := sh.NewMLDSASigningKey(t, mldsa.MLDSA87())
	sig2, err := other.Sign(nil, sign.StatementPAE(fixedStatement), &mldsa.Options{})
	if err != nil {
		t.Fatal(err)
	}
	raw2, _ := sign.BuildKeySignedBundle(fixedStatement, sig2, key)
	_, err = sign.VerifyKeySignedAttestation(raw2, key)
	wantReason(t, err, sign.ReasonSignature)
}

// TestParseStatement reads a statement file's bytes, its final line feed
// included, and refuses a payload that is no statement.
//
// Spec: §4.7.11 (Bundle format), §7.3.5 (Importing bundles)
func TestParseStatement(t *testing.T) {
	t.Parallel()
	st, err := sign.ParseStatement(fixedStatement)
	if err != nil || len(st.Subjects) != 2 || st.Subjects[1].Name != sign.SignedTimeSubjectPrefix+"1768478400" {
		t.Fatalf("ParseStatement = %+v, %v", st, err)
	}
	_, err = sign.ParseStatement([]byte(`{"_type":"x"}`))
	wantReason(t, err, sign.ReasonPayload)
}
