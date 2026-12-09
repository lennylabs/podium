package e2e

// The §13.12 cryptography profile at use through the shipped binaries: the
// registry's refusal of a sha256: content pin, the consumer refusals of such
// a pin and of a sha256: value given to podium sign and podium verify, the
// refusal of an Ed25519 key by podium sign, and the startup refusal of a
// policy signer by podium-mcp and podium sync.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness/cmdharness"
	"github.com/lennylabs/podium/pkg/sign"
)

// Matrix: §6.10 (materialize.crypto_profile_violation)
// Spec: §4.7.6, §4.7.9, §13.12 (Evaluation) — a cnsa2 registry answers a
// sha256: content pin with 400 materialize.crypto_profile_violation
// (content-pin) and serves a sha384: pin; podium artifact show refuses a
// sha256: pin before it sends the request; podium sign and podium verify
// refuse a sha256: --content-hash value without content-pin and exit 1; and
// podium sign refuses an Ed25519 key with config.crypto_profile_violation and
// exits 2.
func TestCryptoProfile_CNSA2UseRefusals(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mlKey := filepath.Join(dir, "registry.key")
	writeKeyFileAlg(t, mlKey, sign.AlgorithmMLDSA87)
	env := []string{"HOME=" + t.TempDir(), "PODIUM_CRYPTO_PROFILE=cnsa2", "PODIUM_SIGN_KEY_PATH=" + mlKey}
	reg := writeRegistry(t, map[string]string{"seed/ARTIFACT.md": agentArtifact("seed")})
	srv := startServerArgs(t, env, "serve", "--standalone", "--layer-path", reg)

	get := func(query string) (int, map[string]any) {
		resp, err := http.Get(srv.BaseURL + "/v1/load_artifact?" + query)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		return resp.StatusCode, m
	}
	status, served := get("id=seed")
	hash, _ := served["content_hash"].(string)
	digest, _ := served["content_digest"].(string)
	if status != http.StatusOK || !strings.HasPrefix(hash, "sha256:") || !strings.HasPrefix(digest, "sha384:") {
		t.Fatalf("load = %d %v", status, served)
	}
	status, refusal := get("id=seed&version=" + url.QueryEscape(hash))
	details, _ := refusal["details"].(map[string]any)
	if status != http.StatusBadRequest || refusal["code"] != "materialize.crypto_profile_violation" || details["surface"] != "content-pin" {
		t.Errorf("sha256 pin = %d %v", status, refusal)
	}
	if status, m := get("id=seed&version=" + url.QueryEscape(digest)); status != http.StatusOK {
		t.Errorf("sha384 pin = %d %v", status, m)
	}

	podium := cmdharness.Bin(t, "podium")
	run := func(extra []string, args ...string) cliResult {
		return runBin(t, podium, "", append(append([]string{}, env...), extra...), nil, 20*time.Second, args...)
	}
	// The registry URL points at nothing, so a request would fail with
	// another message.
	res := run(nil, "artifact", "show", "--registry", "http://127.0.0.1:1", "--version", hash, "seed")
	if res.Exit != 1 || !strings.Contains(res.Stderr, "materialize.crypto_profile_violation: the cnsa2 profile refuses the sha256: content pin") {
		t.Errorf("artifact show: exit %d\n%s", res.Exit, res.Stderr)
	}
	res = run(nil, "sign", "--content-hash", hash)
	if res.Exit != 1 || !strings.Contains(res.Stderr, "materialize.crypto_profile_violation") || !strings.Contains(res.Stderr, "content-pin") {
		t.Errorf("sign sha256: exit %d\n%s", res.Exit, res.Stderr)
	}
	res = run(nil, "verify", "--content-hash", hash, "--signature", "x")
	if res.Exit != 1 || !strings.Contains(res.Stderr, "materialize.crypto_profile_violation") {
		t.Errorf("verify sha256: exit %d\n%s", res.Exit, res.Stderr)
	}
	res = run(nil, "sign", "--content-hash", digest)
	if res.Exit != 0 || strings.TrimSpace(res.Stdout) == "" {
		t.Errorf("sign sha384: exit %d\n%s", res.Exit, res.Stderr)
	}
	res = run([]string{"PODIUM_CRYPTO_EXCEPTIONS=content-pin"}, "sign", "--content-hash", hash)
	if res.Exit != 0 {
		t.Errorf("sign sha256 with content-pin: exit %d\n%s", res.Exit, res.Stderr)
	}
	edKey := filepath.Join(dir, "ed.key")
	edPriv := writeKeyFileAlg(t, edKey, sign.AlgorithmEd25519)
	res = run([]string{"PODIUM_SIGN_KEY_PATH=" + edKey}, "sign", "--content-hash", digest)
	if res.Exit != 2 || !strings.Contains(res.Stderr, "config.crypto_profile_violation") || !strings.Contains(res.Stderr, edPriv.Public().KeyID()) {
		t.Errorf("sign under Ed25519: exit %d\n%s", res.Exit, res.Stderr)
	}
}

// writeP256PolicyHome writes a user sync.yaml under home that names a policy
// file with one rule whose signer is a P-256 key-based signer.
func writeP256PolicyHome(t *testing.T, home string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	pub, _ := json.Marshal(string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})))
	policy := `{"version":1,"rules":[{"ids":["finance/**"],"mode":"require","requirements":[{"signers":[{"public_key":` + string(pub) + `}]}]}]}`
	if err := os.MkdirAll(filepath.Join(home, ".podium"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"policy.json": policy,
		"sync.yaml":   "defaults:\n  attestation:\n    policy_file: policy.json\n",
	} {
		if err := os.WriteFile(filepath.Join(home, ".podium", name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// Spec: §4.7.11 (Cryptography profile), §13.12 (Evaluation) — under cnsa2 a
// P-256 key-based signer of the consumer's own policy file refuses the start
// of podium-mcp and a podium sync invocation with
// config.crypto_profile_violation, and a bare attestation entry admits it.
func TestCryptoProfile_CNSA2RefusesAPolicySigner(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	writeP256PolicyHome(t, home)
	base := []string{"HOME=" + home, "PODIUM_REGISTRY=http://127.0.0.1:1", "PODIUM_CRYPTO_PROFILE=cnsa2", "PODIUM_VERIFY_SIGNATURES=never"}
	mcp := cmdharness.Bin(t, "podium-mcp")
	res := runBin(t, mcp, home, base, nil, 20*time.Second)
	if res.Exit != 2 || !strings.Contains(res.Stderr, "config.crypto_profile_violation") || !strings.Contains(res.Stderr, "ECDSA P-256 key-based signer") {
		t.Errorf("podium-mcp: exit %d\n%s", res.Exit, res.Stderr)
	}
	res = runBin(t, mcp, home, append(base, "PODIUM_CRYPTO_EXCEPTIONS=attestation"), nil, 20*time.Second)
	if res.Exit != 0 || !strings.Contains(res.Stderr, "posture: attestation: excepted, 1 policy signers") || !strings.Contains(res.Stderr, "ECDSA P-256 key") {
		t.Errorf("podium-mcp with attestation excepted: exit %d\n%s", res.Exit, res.Stderr)
	}
	target := t.TempDir()
	res = runBin(t, cmdharness.Bin(t, "podium"), home, base, nil, 20*time.Second, "sync", "--registry", "http://127.0.0.1:1", "--harness", "claude-code", "--target", target)
	if res.Exit == 0 || !strings.Contains(res.Stderr, "config.crypto_profile_violation") || !strings.Contains(res.Stderr, "ECDSA P-256 key-based signer") {
		t.Errorf("podium sync: exit %d\n%s", res.Exit, res.Stderr)
	}
}

// Spec: §4.7.9, §13.12 (Evaluation) — under cnsa2 podium verify refuses the
// version 3 record of a registry that signs under Ed25519 with
// materialize.crypto_profile_violation, before it checks the signature, and
// verifies it with the signing entry.
func TestCryptoProfile_CNSA2VerifyRefusesVersion3(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	edKey := filepath.Join(dir, "registry.key")
	ed := writeKeyFileAlg(t, edKey, sign.AlgorithmEd25519)
	ml, err := sign.GenerateKey(sign.AlgorithmMLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	reg := writeRegistry(t, map[string]string{"seed/ARTIFACT.md": agentArtifact("seed")})
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_SIGN_KEY_PATH=" + edKey}, "serve", "--standalone", "--layer-path", reg)
	podium := cmdharness.Bin(t, "podium")
	verify := func(keys string, extra ...string) cliResult {
		env := append([]string{"HOME=" + t.TempDir(), "PODIUM_CRYPTO_PROFILE=cnsa2", "PODIUM_SIGNATURE_VERIFY_KEY=" + keys}, extra...)
		return runBin(t, podium, "", env, nil, 30*time.Second, "verify", "--registry", srv.BaseURL, "seed")
	}
	res := verify(base64Key(ml.Public()))
	if res.Exit != 1 || !strings.Contains(res.Stderr, "verify failed: materialize.crypto_profile_violation: the cnsa2 profile refuses delivery record version 3") {
		t.Errorf("cnsa2: exit %d\n%s\n%s", res.Exit, res.Stdout, res.Stderr)
	}
	res = verify(base64Key(ed.Public()), "PODIUM_CRYPTO_EXCEPTIONS=signing")
	if res.Exit != 0 || !strings.Contains(res.Stderr, "verify ok") {
		t.Errorf("signing entry: exit %d\n%s\n%s", res.Exit, res.Stdout, res.Stderr)
	}
}

// base64Key encodes a registry-managed public key as PODIUM_SIGNATURE_VERIFY_KEY
// takes it.
func base64Key(k sign.PublicKey) string { return base64.StdEncoding.EncodeToString(k) }
