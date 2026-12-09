package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha512"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/sign"
)

// testKeys is a pair of release keys with their private halves, written as
// committed key files under dir.
type testKeys struct {
	dir       string
	mldsa     *mldsa.PrivateKey
	p384      *ecdsa.PrivateKey
	mldsaPEM  string
	p384PEM   string
	mldsaDER  []byte
	p384DER   []byte
	mldsaPath string
	p384Path  string
}

func newTestKeys(t *testing.T) *testKeys {
	t.Helper()
	m, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	p, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k := &testKeys{dir: t.TempDir(), mldsa: m, p384: p}
	k.mldsaDER, k.mldsaPEM = pemOf(t, m.Public())
	k.p384DER, k.p384PEM = pemOf(t, &p.PublicKey)
	k.mldsaPath = filepath.Join(k.dir, "podium-release-ml-dsa-87.pem")
	k.p384Path = filepath.Join(k.dir, "podium-release-p384.pem")
	write(t, k.mldsaPath, k.mldsaPEM)
	write(t, k.p384Path, k.p384PEM)
	return k
}

func pemOf(t *testing.T, pub any) ([]byte, string) {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return der, string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// signDir writes SHA384SUMS over dir and both signatures, as the release
// workflow does.
func (k *testKeys) signDir(t *testing.T, dir string) {
	t.Helper()
	if code, out := runCmd("sums", dir); code != 0 {
		t.Fatalf("sums exited %d: %s", code, out)
	}
	sums, err := os.ReadFile(filepath.Join(dir, sumsFile))
	if err != nil {
		t.Fatal(err)
	}
	msig, err := k.mldsa.Sign(nil, sums, &mldsa.Options{})
	if err != nil {
		t.Fatal(err)
	}
	digest := sha512.Sum384(sums)
	psig, err := ecdsa.SignASN1(rand.Reader, k.p384, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, mldsaSigFile), string(msig))
	write(t, filepath.Join(dir, p384SigFile), string(psig))
}

// releaseDir holds two assets.
func releaseDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "podium-linux-amd64"), "binary")
	write(t, filepath.Join(dir, "podium-linux-amd64.tar.gz"), "archive")
	return dir
}

func runCmd(args ...string) (int, string) {
	var out bytes.Buffer
	code := run(args, &out, &out)
	return code, out.String()
}

// Spec: §7.3.5 (Writing the signing workflow) — SHA384SUMS lists each
// asset once, sorted, in the sha384sum format, and leaves out the file and
// its signatures.
func TestSums_ListsEveryAsset(t *testing.T) {
	dir := releaseDir(t)
	write(t, filepath.Join(dir, mldsaSigFile), "old")
	if code, out := runCmd("sums", dir); code != 0 {
		t.Fatalf("sums exited %d: %s", code, out)
	}
	got, _ := os.ReadFile(filepath.Join(dir, sumsFile))
	lines := strings.Split(strings.TrimSuffix(string(got), "\n"), "\n")
	if len(lines) != 2 || !strings.HasSuffix(lines[0], "  podium-linux-amd64") || !strings.HasSuffix(lines[1], "  podium-linux-amd64.tar.gz") {
		t.Fatalf("SHA384SUMS =\n%s", got)
	}
	sum := sha512.Sum384([]byte("binary"))
	if !strings.HasPrefix(lines[0], strings.ToLower(hexOf(sum[:]))) {
		t.Errorf("digest of podium-linux-amd64 = %s", lines[0])
	}
}

func hexOf(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 0, 2*len(b))
	for _, c := range b {
		out = append(out, digits[c>>4], digits[c&15])
	}
	return string(out)
}

// Spec: §7.3.5 (Writing the signing workflow) — an entry that a SHA384SUMS
// line cannot carry, a directory, and an empty release are refused rather
// than left unlisted.
func TestSums_Refusals(t *testing.T) {
	for name, setup := range map[string]func(dir string){
		"space in a name": func(dir string) { write(t, filepath.Join(dir, "a b"), "x") },
		"subdirectory":    func(dir string) { _ = os.Mkdir(filepath.Join(dir, "sub"), 0o755) },
		"no asset":        func(string) {},
		"unreadable asset": func(dir string) {
			write(t, filepath.Join(dir, "podium"), "x")
			_ = os.Chmod(filepath.Join(dir, "podium"), 0)
		},
	} {
		if name == "unreadable asset" && os.Geteuid() == 0 {
			continue
		}
		dir := t.TempDir()
		setup(dir)
		if code, _ := runCmd("sums", dir); code != 1 {
			t.Errorf("%s: sums exited %d, want 1", name, code)
		}
	}
	if code, _ := runCmd("sums"); code != 2 {
		t.Errorf("sums with no directory exited %d, want 2", code)
	}
	if code, _ := runCmd("sums", filepath.Join(t.TempDir(), "missing")); code != 1 {
		t.Errorf("sums of a missing directory exited %d, want 1", code)
	}
}

// Spec: §7.3.5 (Writing the signing workflow) — a release directory signed
// under both keys verifies, and each change a user's check would catch
// fails it: an asset that differs, an unlisted asset, a listed asset that
// is missing, a signature by another key, and a missing signature.
func TestVerify(t *testing.T) {
	k := newTestKeys(t)
	verify := func(dir string) (int, string) {
		return runCmd("verify", "-dir", dir, "-ml-dsa-87-key", k.mldsaPath, "-p384-key", k.p384Path)
	}
	dir := releaseDir(t)
	k.signDir(t, dir)
	if code, out := verify(dir); code != 0 || !strings.Contains(out, "2 assets match") {
		t.Fatalf("verify exited %d: %s", code, out)
	}
	other := newTestKeys(t)
	cases := map[string]func(dir string){
		"changed asset":   func(dir string) { write(t, filepath.Join(dir, "podium-linux-amd64"), "tampered") },
		"unlisted asset":  func(dir string) { write(t, filepath.Join(dir, "extra"), "x") },
		"missing asset":   func(dir string) { _ = os.Remove(filepath.Join(dir, "podium-linux-amd64.tar.gz")) },
		"changed sums":    func(dir string) { appendTo(t, filepath.Join(dir, sumsFile), "\n") },
		"missing ml-dsa":  func(dir string) { _ = os.Remove(filepath.Join(dir, mldsaSigFile)) },
		"missing p384":    func(dir string) { _ = os.Remove(filepath.Join(dir, p384SigFile)) },
		"missing sums":    func(dir string) { _ = os.Remove(filepath.Join(dir, sumsFile)) },
		"other ml-dsa":    func(dir string) { resign(t, dir, other, true) },
		"other p384":      func(dir string) { resign(t, dir, other, false) },
		"duplicate line":  func(dir string) { duplicateLine(t, dir, k) },
		"malformed line":  func(dir string) { rewriteSums(t, dir, k, "not a line\n") },
		"uppercase digit": func(dir string) { rewriteSums(t, dir, k, strings.Repeat("A", 96)+"  podium-linux-amd64\n") },
	}
	for name, change := range cases {
		dir := releaseDir(t)
		k.signDir(t, dir)
		change(dir)
		if code, out := verify(dir); code != 1 {
			t.Errorf("%s: verify exited %d: %s", name, code, out)
		}
	}
	if code, _ := runCmd("verify", "-dir", dir); code != 2 {
		t.Errorf("verify without keys exited %d, want 2", code)
	}
	if code, _ := runCmd("verify", "-dir", dir, "-ml-dsa-87-key", k.p384Path, "-p384-key", k.p384Path); code != 1 {
		t.Errorf("verify with a P-384 key as the ML-DSA-87 key exited %d, want 1", code)
	}
	if code, _ := runCmd("verify", "-dir", dir, "-ml-dsa-87-key", k.mldsaPath, "-p384-key", k.mldsaPath); code != 1 {
		t.Errorf("verify with an ML-DSA-87 key as the P-384 key exited %d, want 1", code)
	}
}

func appendTo(t *testing.T, path, text string) {
	t.Helper()
	b, _ := os.ReadFile(path)
	write(t, path, string(b)+text)
}

// resign replaces one signature with a signature by other's key.
func resign(t *testing.T, dir string, other *testKeys, mldsaSig bool) {
	t.Helper()
	sums, _ := os.ReadFile(filepath.Join(dir, sumsFile))
	if mldsaSig {
		sig, _ := other.mldsa.Sign(nil, sums, &mldsa.Options{})
		write(t, filepath.Join(dir, mldsaSigFile), string(sig))
		return
	}
	digest := sha512.Sum384(sums)
	sig, _ := ecdsa.SignASN1(rand.Reader, other.p384, digest[:])
	write(t, filepath.Join(dir, p384SigFile), string(sig))
}

// rewriteSums writes a SHA384SUMS and signs it, so only its content fails.
func rewriteSums(t *testing.T, dir string, k *testKeys, content string) {
	t.Helper()
	write(t, filepath.Join(dir, sumsFile), content)
	sums := []byte(content)
	msig, _ := k.mldsa.Sign(nil, sums, &mldsa.Options{})
	digest := sha512.Sum384(sums)
	psig, _ := ecdsa.SignASN1(rand.Reader, k.p384, digest[:])
	write(t, filepath.Join(dir, mldsaSigFile), string(msig))
	write(t, filepath.Join(dir, p384SigFile), string(psig))
}

func duplicateLine(t *testing.T, dir string, k *testKeys) {
	t.Helper()
	sums, _ := os.ReadFile(filepath.Join(dir, sumsFile))
	first := strings.SplitAfter(string(sums), "\n")[0]
	rewriteSums(t, dir, k, string(sums)+first)
}

// Spec: §7.3.5 (Writing the signing workflow) — the release refuses to
// sign while a committed key is a placeholder, of the wrong algorithm, or
// different from the key that the key management service holds.
func TestCheckKey(t *testing.T) {
	k := newTestKeys(t)
	derPath := filepath.Join(k.dir, "kms.der")
	write(t, derPath, string(k.mldsaDER))
	if code, out := runCmd("check-key", "-key", k.mldsaPath, "-alg", "ml-dsa-87", "-der", derPath); code != 0 {
		t.Fatalf("check-key exited %d: %s", code, out)
	}
	write(t, filepath.Join(k.dir, "p384.der"), string(k.p384DER))
	if code, out := runCmd("check-key", "-key", k.p384Path, "-alg", "p384", "-der", filepath.Join(k.dir, "p384.der")); code != 0 {
		t.Fatalf("check-key p384 exited %d: %s", code, out)
	}

	placeholder := filepath.Join(k.dir, "placeholder.pem")
	write(t, placeholder, placeholderMarker+": not a Podium release key.\n"+k.mldsaPEM)
	code, out := runCmd("check-key", "-key", placeholder, "-alg", "ml-dsa-87", "-der", derPath)
	if code != 1 || !strings.Contains(out, "placeholder") {
		t.Errorf("a placeholder key passed: exit %d: %s", code, out)
	}
	other := newTestKeys(t)
	write(t, derPath, string(other.mldsaDER))
	if code, out := runCmd("check-key", "-key", k.mldsaPath, "-alg", "ml-dsa-87", "-der", derPath); code != 1 || !strings.Contains(out, "differs") {
		t.Errorf("a different KMS key passed: exit %d: %s", code, out)
	}
	if code, _ := runCmd("check-key", "-key", k.p384Path, "-alg", "ml-dsa-87", "-der", derPath); code != 1 {
		t.Errorf("a P-384 key passed as ML-DSA-87: exit %d", code)
	}
	prose := filepath.Join(k.dir, "prose.pem")
	write(t, prose, "some other text\n"+k.mldsaPEM)
	if code, _ := runCmd("check-key", "-key", prose, "-alg", "ml-dsa-87", "-der", derPath); code != 1 {
		t.Errorf("a key file with other text before its block passed: exit %d", code)
	}
	empty := filepath.Join(k.dir, "empty.pem")
	write(t, empty, "")
	if code, _ := runCmd("check-key", "-key", empty, "-alg", "ml-dsa-87", "-der", derPath); code != 1 {
		t.Errorf("an empty key file passed: exit %d", code)
	}
	if code, _ := runCmd("check-key", "-key", k.mldsaPath, "-alg", "ml-dsa-87", "-der", filepath.Join(k.dir, "missing")); code != 1 {
		t.Errorf("a missing KMS key file passed: exit %d", code)
	}
	if code, _ := runCmd("check-key", "-key", filepath.Join(k.dir, "missing"), "-alg", "ml-dsa-87", "-der", derPath); code != 1 {
		t.Errorf("a missing committed key passed: exit %d", code)
	}
	if code, _ := runCmd("check-key", "-key", k.mldsaPath, "-alg", "ed25519", "-der", derPath); code != 2 {
		t.Errorf("-alg ed25519 exited %d, want 2", code)
	}
	if code, _ := runCmd("check-key", "-key", k.mldsaPath); code != 2 {
		t.Errorf("check-key without -der exited %d, want 2", code)
	}
}

// Spec: §7.3.5 (External signing) — the mu the key management service
// signs is the FIPS 204 external mu of the file under the committed key and
// the empty context.
func TestMu(t *testing.T) {
	k := newTestKeys(t)
	in, out := filepath.Join(k.dir, "in"), filepath.Join(k.dir, "mu")
	write(t, in, "SHA384SUMS content")
	if code, msg := runCmd("mu", "-key", k.mldsaPath, "-in", in, "-out", out); code != 0 {
		t.Fatalf("mu exited %d: %s", code, msg)
	}
	got, _ := os.ReadFile(out)
	pk, _ := sign.ParseAttestationPublicKey(k.mldsaPEM)
	if want := sign.ExternalMu(pk.MLDSAPublicKey(), []byte("SHA384SUMS content")); !bytes.Equal(got, want) || len(got) != 64 {
		t.Errorf("mu = %x, want %x", got, want)
	}
	if code, _ := runCmd("mu", "-key", k.p384Path, "-in", in, "-out", out); code != 1 {
		t.Errorf("mu under a P-384 key exited %d, want 1", code)
	}
	if code, _ := runCmd("mu", "-key", k.mldsaPath, "-in", filepath.Join(k.dir, "missing"), "-out", out); code != 1 {
		t.Errorf("mu of a missing file exited %d, want 1", code)
	}
	if code, _ := runCmd("mu", "-key", k.mldsaPath, "-in", in, "-out", filepath.Join(k.dir, "no", "mu")); code != 1 {
		t.Errorf("mu into a missing directory exited %d, want 1", code)
	}
	if code, _ := runCmd("mu", "-key", k.mldsaPath); code != 2 {
		t.Errorf("mu without -in exited %d, want 2", code)
	}
}

func TestRun_Usage(t *testing.T) {
	if code, out := runCmd(); code != 2 || !strings.Contains(out, "usage:") {
		t.Errorf("no subcommand: exit %d: %s", code, out)
	}
	if code, _ := runCmd("sign"); code != 2 {
		t.Errorf("unknown subcommand exited %d, want 2", code)
	}
}

// Spec: §7.3.5 (Writing the signing workflow) — the committed release keys
// are an ML-DSA-87 key and an ECDSA P-384 key, and the P-384 key that the
// workflow of `podium attest init` carries is the published one.
func TestCommittedReleaseKeys(t *testing.T) {
	root := filepath.Join("..", "..")
	published := filepath.Join(root, "docs", "assets", "release-keys")
	if _, err := readReleaseKey(filepath.Join(published, "podium-release-ml-dsa-87.pem"), algMLDSA87); err != nil {
		t.Error(err)
	}
	if _, err := readReleaseKey(filepath.Join(published, "podium-release-p384.pem"), algP384); err != nil {
		t.Error(err)
	}
	a, _ := os.ReadFile(filepath.Join(published, "podium-release-p384.pem"))
	b, err := os.ReadFile(filepath.Join(root, "pkg", "attest", "ghactions", "release-p384.pem"))
	if err != nil || !bytes.Equal(a, b) {
		t.Errorf("pkg/attest/ghactions/release-p384.pem differs from the published P-384 release key (%v)", err)
	}
}
