package e2e

// End-to-end tests for docs/signing-and-attestation/authors/other-environments.md
// (P-384 and ML-DSA-87 author keys): `podium attest --format statement
// --public-key` writes the .pae and .mu files, a signature made outside
// Podium over each becomes a bundle through `podium attest import
// --statement --signature`, and a registry verifies the layer under the
// key-based signer; a P-384 bundle signed as `cosign attest-blob --key`
// signs it is imported and verified the same way.

import (
	"bytes"
	"crypto"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
)

// registerAndServe registers layer under a key-based signer of pub, runs a
// reingest, and returns the served signer identity and outcome of
// finance/ap/pay-invoice.
func registerAndServe(t *testing.T, layer, pub string) (identity, outcome string) {
	t.Helper()
	home := t.TempDir()
	srv := startServerArgs(t, []string{"HOME=" + home, "PODIUM_INGEST_OFFLINE=true"}, "serve", "--standalone")
	env := brEnv(srv.BaseURL)
	cliWantExit(t, runPodium(t, "", env, "layer", "register", "--id", "team", "--local", layer, "--trust", "require", "--trust-public-key", pub), 0, "register --trust-public-key")
	cliWantExit(t, runPodium(t, "", env, "layer", "reingest", "team"), 0, "reingest")
	res := runPodium(t, "", env, "artifact", "show", "finance/ap/pay-invoice", "--json")
	cliWantExit(t, res, 0, "artifact show --json")
	var shown struct {
		Attestations []struct {
			Signer struct{ Identity string } `json:"signer"`
		} `json:"attestations"`
		AttestationOutcome struct {
			Outcome string `json:"outcome"`
		} `json:"attestation_outcome"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &shown); err != nil || len(shown.Attestations) == 0 {
		t.Fatalf("artifact show --json: %v\n%s", err, res.Stdout)
	}
	return shown.Attestations[0].Signer.Identity, shown.AttestationOutcome.Outcome
}

// signMuWithOpenSSL signs the .mu file at muPath with key in OpenSSL's
// external-mu mode and returns the signature file, or "" when the host has
// no OpenSSL that signs ML-DSA-87.
func signMuWithOpenSSL(t *testing.T, key *mldsa.PrivateKey, muPath string) string {
	t.Helper()
	bin, err := exec.LookPath("openssl")
	if err != nil {
		return ""
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyPath := writeFileE2E(t, "mldsa.pem", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	sigPath := filepath.Join(t.TempDir(), "mu.sig")
	if out, err := exec.Command(bin, "pkeyutl", "-sign", "-inkey", keyPath, "-in", muPath, "-pkeyopt", "mu:1", "-out", sigPath).CombinedOutput(); err != nil {
		t.Logf("openssl does not sign ML-DSA-87 in external-mu mode, the .mu path is not exercised: %v: %s", err, out)
		return ""
	}
	return sigPath
}

// Spec: §7.3.5 (External signing, Importing bundles), §4.7.11 (Key-based
// signers) — the ML-DSA-87 external signing flow through the binaries: the
// statement step writes the .json, .pae, and .mu files, a signature of the
// .pae file (and, where OpenSSL 3.5 or later is present, of the .mu file in
// external-mu mode) becomes a bundle through import, `podium attest check`
// accepts it under the key, and a registry serves the layer as verified
// under the key's identifier.
func TestExternalSigning_MLDSA87(t *testing.T) {
	t.Parallel()
	key := sh.NewMLDSASigningKey(t, mldsa.MLDSA87())
	layer := writeRegistry(t, map[string]string{"finance/ap/pay-invoice/ARTIFACT.md": agentArtifact("pay")})
	pub := writeFileE2E(t, "mldsa.pub", []byte(sh.PublicKeyPEM(t, key.Public())))
	out := t.TempDir()
	res := runPodium(t, "", nil, "attest", layer, "--format", "statement", "--public-key", pub, "--out", out)
	cliWantExit(t, res, 0, "attest --public-key")
	paths := strings.Fields(res.Stdout)
	if len(paths) != 3 || !strings.HasSuffix(paths[1], ".pae") || !strings.HasSuffix(paths[2], ".mu") {
		t.Fatalf("paths %v", paths)
	}
	pae, err := os.ReadFile(paths[1])
	if err != nil {
		t.Fatal(err)
	}
	sig, err := key.Sign(rand.Reader, pae, &mldsa.Options{})
	if err != nil {
		t.Fatal(err)
	}
	sigPath := writeFileE2E(t, "pae.sig", sig)
	if muSig := signMuWithOpenSSL(t, key, paths[2]); muSig != "" {
		sigPath = muSig
	}
	res = runPodium(t, "", nil, "attest", "import", "--dir", layer, "--statement", paths[0], "--signature", sigPath)
	cliWantExit(t, res, 2, "import without --public-key")
	res = runPodium(t, "", nil, "attest", "import", "--dir", layer, "--statement", paths[0], "--signature", sigPath, "--public-key", pub)
	cliWantExit(t, res, 0, "import --statement")
	reqs, _ := json.Marshal(map[string]any{"trust_requirements": []any{map[string]any{"signers": []any{map[string]any{"public_key": sh.PublicKeyPEM(t, key.Public())}}}}})
	cliWantExit(t, runPodium(t, "", nil, "attest", "check", layer, "--requirements", writeFileE2E(t, "reqs.json", reqs)), 0, "attest check")
	identity, outcome := registerAndServe(t, layer, pub)
	if identity != sh.KeyIdentifier(t, key.Public()) || outcome != "verified" {
		t.Fatalf("served identity %q outcome %q", identity, outcome)
	}
}

// Spec: §4.7.11 (Key-based signers), §7.3.5 — a bundle signed with an ECDSA
// P-384 key over SHA-384, as `cosign attest-blob --key` signs with a P-384
// key, is imported with --public-key and served as verified; one signed
// over SHA-256 is refused by the import.
func TestExternalSigning_P384(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	key := sh.NewP384SigningKey(t)
	layer := writeRegistry(t, map[string]string{"finance/ap/pay-invoice/ARTIFACT.md": agentArtifact("pay")})
	pub := writeFileE2E(t, "p384.pub", []byte(sh.PublicKeyPEM(t, key.Public())))
	out := t.TempDir()
	res := runPodium(t, "", nil, "attest", layer, "--format", "statement", "--signed-time", "--out", out)
	cliWantExit(t, res, 0, "attest --signed-time")
	stmt, err := os.ReadFile(strings.TrimSpace(res.Stdout))
	if err != nil {
		t.Fatal(err)
	}
	bad := writeFileE2E(t, "bad.json", h.DSSEBundle(bytes.TrimSpace(stmt), sh.WithSigningKey(key), sh.WithSigningHash(crypto.SHA256)))
	res = runPodium(t, "", nil, "attest", "import", bad, "--dir", layer, "--public-key", pub)
	cliWantExit(t, res, 1, "import of a P-384 signature over SHA-256")
	good := writeFileE2E(t, "good.json", h.DSSEBundle(bytes.TrimSpace(stmt), sh.WithSigningKey(key)))
	cliWantExit(t, runPodium(t, "", nil, "attest", "import", good, "--dir", layer, "--public-key", pub), 0, "import of a P-384 bundle")
	identity, outcome := registerAndServe(t, layer, pub)
	if identity != sh.KeyIdentifier(t, key.Public()) || outcome != "verified" {
		t.Fatalf("served identity %q outcome %q", identity, outcome)
	}
}
