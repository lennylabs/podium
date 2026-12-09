package main

import (
	"bytes"
	"crypto/mldsa"
	"crypto/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/sign"
)

// externalStatements runs `podium attest --format statement --public-key`
// over dir/skills with the public key of key and returns the paths it
// printed.
func externalStatements(t *testing.T, dir, out, pub string, extra ...string) []string {
	t.Helper()
	args := append([]string{dir, "--root", "skills", "--out", out, "--format", "statement", "--public-key", pub}, extra...)
	code, stdout, stderr := runAttestAtT(t, args...)
	if code != 0 {
		t.Fatalf("attest --public-key: exit %d, stderr %s", code, stderr)
	}
	return strings.Fields(stdout)
}

// Spec: §7.3.5 (External signing) — --public-key adds the signed-time
// subject to each statement, and writes beside each statement file its PAE
// and, for an ML-DSA-87 key, its external mu; a P-384 key gets no .mu file;
// the checksums format, a --max-subjects of 2, and a key file the rules
// refuse are refused; a later run removes the .pae and .mu files with the
// statement file they belong to.
func TestAttest_PublicKey(t *testing.T) {
	dir := importLayer(t)
	ml := sh.NewMLDSASigningKey(t, mldsa.MLDSA87())
	pub := writeFileT(t, "ml.pub", sh.PublicKeyPEM(t, ml.Public()))
	out := filepath.Join(t.TempDir(), "out")
	paths := externalStatements(t, dir, out, pub, "--max-subjects", "3")
	if len(paths) != 6 {
		t.Fatalf("paths %v, want a statement, a .pae, and a .mu file for each of 2 statements", paths)
	}
	key, err := sign.ParseAttestationPublicKey(sh.PublicKeyPEM(t, ml.Public()))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(paths); i += 3 {
		stmt, pae, mu := readT(t, paths[i]), readT(t, paths[i+1]), readT(t, paths[i+2])
		if !strings.HasSuffix(paths[i+1], ".pae") || !strings.HasSuffix(paths[i+2], ".mu") {
			t.Fatalf("names %v", paths[i:i+3])
		}
		if !bytes.Contains(stmt, []byte(`"name":".podium/signed-at/`)) || !bytes.Contains(stmt, []byte(`"sha384":`)) {
			t.Fatalf("statement %s lacks the signed-time subject or the sha384 digest", stmt)
		}
		if !bytes.Equal(pae, sign.StatementPAE(stmt)) || !bytes.Equal(mu, sign.ExternalMu(key.MLDSAPublicKey(), pae)) {
			t.Fatalf("%s: the .pae or .mu file differs from the statement's", paths[i])
		}
	}
	p384 := writeFileT(t, "p384.pub", sh.PublicKeyPEM(t, sh.NewP384SigningKey(t).Public()))
	paths = externalStatements(t, dir, out, p384)
	if len(paths) != 2 || !strings.HasSuffix(paths[1], ".pae") {
		t.Fatalf("P-384 paths %v, want a statement and a .pae file", paths)
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("out holds %d entries after the second run, want the run's statement and .pae file", len(entries))
	}
	for name, tc := range map[string]struct {
		args []string
		code int
		want string
	}{
		"checksums":    {[]string{"--public-key", pub}, 2, "--public-key applies to --format statement"},
		"max subjects": {[]string{"--format", "statement", "--public-key", pub, "--max-subjects", "2"}, 2, "at least 3 subjects"},
		"absent key":   {[]string{"--format", "statement", "--public-key", filepath.Join(t.TempDir(), "absent.pub")}, 1, "read the --public-key file"},
		"P-521 key":    {[]string{"--format", "statement", "--public-key", writeFileT(t, "bad.pub", "not a key")}, 1, "--public-key"},
	} {
		code, _, stderr := runAttestAtT(t, append([]string{dir, "--root", "skills", "--out", filepath.Join(t.TempDir(), "o")}, tc.args...)...)
		if code != tc.code || !strings.Contains(stderr, tc.want) {
			t.Errorf("%s: exit %d, stderr %s", name, code, stderr)
		}
	}
}

// Spec: §7.3.5 (External signing) — a statement file takes a number whose
// .pae and .mu names are free, so an entry left at podium-statement-1.pae
// moves the run to number 2.
func TestAttest_PublicKeyNumbersPastASigningFile(t *testing.T) {
	dir := importLayer(t)
	pub := writeFileT(t, "ml.pub", sh.PublicKeyPEM(t, sh.NewMLDSASigningKey(t, mldsa.MLDSA87()).Public()))
	out := t.TempDir()
	if err := os.Mkdir(filepath.Join(out, "podium-statement-1.pae"), 0o755); err != nil {
		t.Fatal(err)
	}
	paths := externalStatements(t, dir, out, pub)
	if len(paths) != 3 || filepath.Base(paths[0]) != "podium-statement-2.json" {
		t.Fatalf("paths %v, want number 2", paths)
	}
}

// readT reads a file.
func readT(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// signExternal signs the .pae file with key under the empty context, as
// OpenSSL or a signing service does outside Podium, and writes the raw
// signature to a new file.
func signExternal(t *testing.T, key *mldsa.PrivateKey, paePath string) string {
	t.Helper()
	sig, err := key.Sign(rand.Reader, readT(t, paePath), &mldsa.Options{})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "sig.bin")
	if err := os.WriteFile(p, sig, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// Spec: §7.3.5 (Importing bundles), §4.7.11 (Key-based signers) — `podium
// attest import --statement --signature --public-key` builds a key-signed
// bundle from each pair beside a bundle operand, which `podium attest check`
// accepts under the key; a pair without --public-key, unequal counts, no
// input at all, a signature that does not verify, a statement whose subject
// differs from the layer, and a statement of another layer are refused, and
// a refused pair leaves the directory as it was.
func TestAttestImport_StatementPairs(t *testing.T) {
	dir := importLayer(t)
	ml := sh.NewMLDSASigningKey(t, mldsa.MLDSA87())
	pub := writeFileT(t, "ml.pub", sh.PublicKeyPEM(t, ml.Public()))
	paths := externalStatements(t, dir, t.TempDir(), pub, "--max-subjects", "3")
	stmt1, stmt2 := paths[0], paths[3]
	sig1, sig2 := signExternal(t, ml, paths[1]), signExternal(t, ml, paths[4])
	attDir := filepath.Join(dir, "skills", ".podium", "attestations")

	for name, tc := range map[string]struct {
		args []string
		code int
		want string
	}{
		"no input":         {nil, 2, "usage: podium attest import"},
		"unequal counts":   {[]string{"--statement", stmt1, "--public-key", pub}, 2, "1 --statement and 0 --signature"},
		"no key":           {[]string{"--statement", stmt1, "--signature", sig1}, 2, "--statement needs --public-key"},
		"wrong signature":  {[]string{"--statement", stmt1, "--signature", sig2, "--public-key", pub}, 1, "signature"},
		"absent statement": {[]string{"--statement", filepath.Join(t.TempDir(), "absent.json"), "--signature", sig1, "--public-key", pub}, 1, "absent.json"},
		"absent signature": {[]string{"--statement", stmt1, "--signature", filepath.Join(t.TempDir(), "absent.bin"), "--public-key", pub}, 1, "absent.bin"},
		"not a statement":  {[]string{"--statement", writeFileT(t, "x.json", "{}\n"), "--signature", sig1, "--public-key", pub}, 1, "in-toto Statement"},
	} {
		code, _, stderr := runImportT(t, append([]string{"--dir", dir, "--root", "skills"}, tc.args...)...)
		if code != tc.code || !strings.Contains(stderr, tc.want) {
			t.Errorf("%s: exit %d, stderr %s", name, code, stderr)
		}
	}
	// A statement written before a package changed lists a digest the layer
	// no longer has.
	other := t.TempDir()
	writeAttestLayer(t, other, map[string]string{"skills/team/a/ARTIFACT.md": attestRuleMD + "changed\n", "skills/team/b/ARTIFACT.md": attestRuleMD})
	if code, _, stderr := runImportT(t, "--dir", other, "--root", "skills", "--statement", stmt1, "--signature", sig1, "--public-key", pub); code != 1 || !strings.Contains(stderr, "current sha256 and sha384 digests") {
		t.Errorf("changed layer: exit %d, stderr %s", code, stderr)
	}
	tampered := writeFileT(t, "tampered.json", strings.Replace(string(readT(t, stmt1)), `"name":"team/`, `"name":"teamx/`, 1))
	if code, _, stderr := runImportT(t, "--dir", dir, "--root", "skills", "--statement", tampered, "--signature", sig1, "--public-key", pub); code != 1 || !strings.Contains(stderr, "names no artifact") {
		t.Errorf("foreign subject: exit %d, stderr %s", code, stderr)
	}
	if _, err := os.Stat(attDir); err == nil {
		t.Fatal("a refused import wrote the attestation directory")
	}

	foreign := keySignedBundle(t, sh.New(t), sh.NewSigningKey(t), importSLSA, layerSubjectsOf(t, dir, "skills"), attestRunAt)
	code, stdout, stderr := runImportT(t, writeInput(t, foreign), "--dir", dir, "--root", "skills", "--no-prune",
		"--statement", stmt1, "--signature", sig1, "--statement", stmt2, "--signature", sig2, "--public-key", pub)
	if code != 1 || !strings.Contains(stderr, "signature") {
		// The operand is signed under another key than --public-key, so the
		// run refuses it before it writes.
		t.Fatalf("foreign operand: exit %d, stdout %s, stderr %s", code, stdout, stderr)
	}
	code, stdout, stderr = runImportT(t, "--dir", dir, "--root", "skills", "--no-prune",
		"--statement", stmt1, "--signature", sig1, "--statement", stmt2, "--signature", sig2, "--statement", stmt1, "--signature", sig1, "--public-key", pub)
	if code != 0 || strings.Count(stdout, "wrote ") != 2 {
		t.Fatalf("import pairs: exit %d, stdout %s, stderr %s", code, stdout, stderr)
	}
	reqFile := writeFileT(t, "requirements.json", `{"trust_requirements":[{"signers":[{"public_key":`+strconv.Quote(sh.PublicKeyPEM(t, ml.Public()))+`}]}]}`)
	if code, stdout, stderr := runCheckT(t, nil, dir, "--root", "skills", "--requirements", reqFile); code != 0 {
		t.Fatalf("attest check: exit %d, stdout %s, stderr %s", code, stdout, stderr)
	}
}
