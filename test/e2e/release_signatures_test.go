package e2e

// End-to-end tests for docs/deployment/operations/verifying-releases.md (D-release-signatures).
// They run the page's verification commands, line by line, against a
// release directory that the test signs the way the release workflow
// does: SHA384SUMS over the assets, an ML-DSA-87 signature over its bytes
// with the empty context, and a DER ECDSA P-384 signature over its SHA-384
// digest, under test keys written with the published key file names. The
// download command reaches github.com, so the test does not run it. The
// ML-DSA-87 line needs OpenSSL 3.5 or later and is skipped on an older
// openssl, such as the one on the Ubuntu runners.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha512"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// releaseDocBlock returns the lines of the n-th bash block under the
// verifying-releases page's heading.
func releaseDocBlock(t *testing.T, heading string, n int) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot(t), "docs", "deployment", "operations", "verifying-releases.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, after, ok := strings.Cut(string(b), "\n"+heading+"\n")
	if !ok {
		t.Fatalf("the page has no heading %q", heading)
	}
	after, _, _ = strings.Cut(after, "\n## ")
	blocks := strings.Split(after, "```bash\n")
	if len(blocks) <= n {
		t.Fatalf("the section %q has no bash block %d", heading, n)
	}
	block, _, _ := strings.Cut(blocks[n], "```\n")
	return strings.Split(strings.TrimSpace(block), "\n")
}

// signedRelease writes a release directory with one binary and the
// signature files, and the two public keys under their published names.
func signedRelease(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, b []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	p, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for name, pub := range map[string]any{"podium-release-ml-dsa-87.pem": m.Public(), "podium-release-p384.pem": &p.PublicKey} {
		der, err := x509.MarshalPKIXPublicKey(pub)
		if err != nil {
			t.Fatal(err)
		}
		write(name, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	}
	binary := []byte("podium binary")
	sum := sha512.Sum384(binary)
	write("podium-linux-amd64", binary)
	sums := []byte(hex.EncodeToString(sum[:]) + "  podium-linux-amd64\n" + strings.Repeat("0", 96) + "  podium-darwin-arm64\n")
	write("SHA384SUMS", sums)
	msig, err := m.Sign(nil, sums, &mldsa.Options{})
	if err != nil {
		t.Fatal(err)
	}
	digest := sha512.Sum384(sums)
	psig, err := ecdsa.SignASN1(rand.Reader, p, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	write("SHA384SUMS.ml-dsa-87.sig", msig)
	write("SHA384SUMS.p384.sig", psig)
	return dir
}

func runReleaseLine(t *testing.T, dir, line string) (int, string) {
	t.Helper()
	cmd := exec.Command("bash", "-c", line)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if exit, ok := err.(*exec.ExitError); ok {
		return exit.ExitCode(), string(out)
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0, string(out)
}

// Spec: §7.3.5 (Writing the signing workflow) — the commands the page
// gives verify the ML-DSA-87 signature with the empty context, the DER
// ECDSA P-384 signature over the SHA-384 digest, and each downloaded file
// against SHA384SUMS, and they fail for a file that is not the published
// one and for a signature over another file.
func TestReleaseSignatures_DocumentedCommandsVerify(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the documented commands run in a POSIX shell")
	}
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl is not installed")
	}
	lines := releaseDocBlock(t, "## Verify a download", 2)
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "openssl pkeyutl -verify") || !strings.HasPrefix(lines[1], "openssl dgst -sha384 -verify") || !strings.HasPrefix(lines[2], "sha384sum ") {
		t.Fatalf("the verification block changed:\n%s", strings.Join(lines, "\n"))
	}
	if _, err := exec.LookPath("sha384sum"); err != nil {
		t.Skip("sha384sum is not installed")
	}
	mldsaSupported := exec.Command("openssl", "genpkey", "-algorithm", "ML-DSA-87", "-out", os.DevNull).Run() == nil
	dir := signedRelease(t)
	want := []string{"Signature Verified Successfully", "Verified OK", "podium-linux-amd64: OK"}
	for i, line := range lines {
		if i == 0 && !mldsaSupported {
			t.Log("skipping the ML-DSA-87 line: the openssl on the path is older than 3.5")
			continue
		}
		code, out := runReleaseLine(t, dir, line)
		if code != 0 || !strings.Contains(out, want[i]) {
			t.Errorf("%s: exit %d:\n%s", line, code, out)
		}
	}

	if err := os.WriteFile(filepath.Join(dir, "podium-linux-amd64"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := runReleaseLine(t, dir, lines[2]); code == 0 || !strings.Contains(out, "FAILED") {
		t.Errorf("a changed binary passed the check: exit %d:\n%s", code, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "SHA384SUMS"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i, line := range lines[:2] {
		if i == 0 && !mldsaSupported {
			continue
		}
		if code, out := runReleaseLine(t, dir, line); code == 0 {
			t.Errorf("a signature over another file verified: %s:\n%s", line, out)
		}
	}
}
