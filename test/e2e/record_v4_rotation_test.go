package e2e

// End-to-end tests for delivery record version 4 and the rotation of the
// registry key from Ed25519 to ML-DSA-87 (§4.7.9, §4.7.10, §13.4, §13.12),
// through the compiled binaries: podium admin signing-key rotate
// --algorithm ml-dsa-87, a registry that serves version 4 to every request,
// podium-mcp, server-source podium sync, and podium verify verifying the
// ML-DSA-87 delivery signature, a consumer that holds only the Ed25519 key
// refused, sign-stored-rows re-signing the stored rows over their content
// digest, and the startup warning of an Ed25519 signing key.

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/version"
)

// rawLoad fetches the artifact straight from the registry with the
// X-Podium-Delivery-Record header set to recordHeader (none when empty) and
// returns the parsed response.
func rawLoad(t *testing.T, baseURL, id, recordHeader string) version.Served {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, baseURL+"/v1/load_artifact?id="+id, nil)
	if recordHeader != "" {
		req.Header.Set("X-Podium-Delivery-Record", recordHeader)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	served, err := version.ParseLoadResponse(body)
	if err != nil {
		t.Fatalf("parse load response: %v\n%s", err, body)
	}
	return served
}

// Spec: §4.7.9 (rotation), §4.7.10 (Record version negotiation, Delivery
// signature envelope, Record version changes), §13.4, §13.12 (Signing) — the
// rotation of an Ed25519 registry key to ML-DSA-87. The Ed25519 registry
// logs the startup warning and serves version 3. rotate --algorithm
// ml-dsa-87 writes an ML-DSA-87 signing key, keeps the Ed25519 key on a
// verify: line, and prints no Ed25519 warning. The restarted registry logs no
// warning and serves version 4 to a request that names 3, 4, or nothing,
// signed under the new key. podium-mcp, server-source podium sync, and
// podium verify holding the printed set load the artifact; sync records
// delivery_record: 3 in the lock; podium-mcp holding only the Ed25519 key is
// refused with materialize.signature_invalid. sign-stored-rows re-signs the
// row under the ML-DSA-87 key, after which the verify: line goes and a
// consumer holding the ML-DSA-87 key alone still loads.
// Matrix: §6.10 (materialize.signature_invalid)
func TestSigningKeyRotation_ToMLDSA87Journey(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	keyPath := filepath.Join(home, "registry-signing.key")
	env := rotationEnv(home, keyPath)
	reg := rehashRegistry(t)

	gen := generateKeyFile(t, keyPath, "--algorithm", "ed25519")
	oldKey := firstLine(gen.Stdout)
	original := readKeyFile(t, keyPath)
	first := startServerArgs(t, env, "serve", "--standalone", "--layer-path", reg)
	if v := rawLoad(t, first.BaseURL, rehashSkillID, "4").Record.RecordVersion; v != version.DeliveryRecordV3 {
		t.Errorf("the Ed25519 registry served version %d to a request naming 4, want 3", v)
	}
	stopProc(first.cmd)
	if log := first.log(); !strings.Contains(log, "registry signing key "+original.Public.KeyID()+" is an Ed25519 key") {
		t.Errorf("the Ed25519 registry logged no startup warning:\n%s", log)
	}

	rot := signingKeyTool(t, nil, "rotate", "--key-file", keyPath, "--algorithm", "ml-dsa-87")
	if rot.Exit != 0 || strings.Contains(rot.Stderr, "Ed25519") {
		t.Fatalf("rotate --algorithm ml-dsa-87 exited %d\nstderr:\n%s", rot.Exit, rot.Stderr)
	}
	rotated := readKeyFile(t, keyPath)
	if rotated.Private.Algorithm() != sign.AlgorithmMLDSA87 || len(rotated.Verify) != 1 || !rotated.Verify[0].Equal(original.Public) {
		t.Fatalf("rotated key file = %s signing key, verify %d line(s)", rotated.Private.Algorithm(), len(rotated.Verify))
	}
	newKey := base64.StdEncoding.EncodeToString(rotated.Public)
	keySet := firstLine(rot.Stdout)
	if keySet != newKey+","+oldKey {
		t.Fatalf("rotate printed %q, want the ML-DSA-87 key then the Ed25519 key", keySet)
	}
	newID, oldID := rotated.Public.KeyID(), original.Public.KeyID()

	second := startServerArgs(t, env, "serve", "--standalone")
	if log := second.log(); strings.Contains(log, "is an Ed25519 key") {
		t.Errorf("the ML-DSA-87 registry logged the Ed25519 warning:\n%s", log)
	}
	for _, header := range []string{"3", "4", ""} {
		served := rawLoad(t, second.BaseURL, rehashSkillID, header)
		if served.Record.RecordVersion != version.DeliveryRecordV4 || !strings.Contains(served.Signature, `"key_id":"`+newID+`"`) {
			t.Errorf("header %q: served version %d signed %s, want version 4 under %s", header, served.Record.RecordVersion, served.Signature[:min(40, len(served.Signature))], newID)
		}
	}
	if errStr, res := bridgeLoad(t, second.BaseURL, rehashSkillID, "PODIUM_SIGNATURE_VERIFY_KEY="+keySet); errStr != "" {
		t.Fatalf("podium-mcp load under the rotated set = %q\nstderr: %s", errStr, res.Stderr)
	}
	if errStr, res := bridgeLoad(t, second.BaseURL, rehashSkillID, "PODIUM_SIGNATURE_VERIFY_KEY="+oldKey); !strings.HasPrefix(errStr, "materialize.signature_invalid") {
		t.Errorf("podium-mcp load under the Ed25519 key alone = %q, want materialize.signature_invalid\nstderr: %s", errStr, res.Stderr)
	}
	verifyEnv := []string{"HOME=" + t.TempDir(), "PODIUM_SIGNATURE_VERIFY_KEY=" + keySet}
	if res := runPodium(t, "", verifyEnv, "verify", "--registry", second.BaseURL, rehashSkillID); res.Exit != 0 {
		t.Errorf("podium verify exit=%d\nstdout:\n%s\nstderr:\n%s", res.Exit, res.Stdout, res.Stderr)
	}
	if res := runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_SIGNATURE_VERIFY_KEY=" + oldKey}, "verify", "--registry", second.BaseURL, rehashSkillID); res.Exit != 1 || !strings.Contains(res.Stderr, "signature_invalid") {
		t.Errorf("podium verify under the Ed25519 key alone exit=%d stderr=%s, want 1 and signature_invalid", res.Exit, res.Stderr)
	}
	tgt := t.TempDir()
	if res := runPodium(t, "", verifyEnv, "sync", "--registry", second.BaseURL, "--target", tgt, "--harness", "none"); res.Exit != 0 {
		t.Fatalf("podium sync exit=%d\nstdout:\n%s\nstderr:\n%s", res.Exit, res.Stdout, res.Stderr)
	}
	if lock := readFile(t, filepath.Join(tgt, ".podium", "sync.lock")); !strings.Contains(lock, "delivery_record: 3\n") {
		t.Errorf("the lock a sync of version 4 records wrote does not record delivery_record: 3:\n%s", lock)
	}

	dry := signStoredRows(t, env, "--dry-run")
	if dry.Exit != 0 || !strings.Contains(dry.Stdout, "sign=true signed_by="+oldID) {
		t.Fatalf("dry run exit=%d\nstdout:\n%s\nstderr:\n%s", dry.Exit, dry.Stdout, dry.Stderr)
	}
	run := signStoredRows(t, env, "--plan-digest="+planDigestOf(t, dry.Stdout))
	if run.Exit != 0 || !strings.Contains(run.Stdout, verifyKeyLine("rehash", oldID, 0)) {
		t.Fatalf("sign-stored-rows exit=%d\nstdout:\n%s\nstderr:\n%s", run.Exit, run.Stdout, run.Stderr)
	}
	stopProc(second.cmd)

	rotated.Verify = nil
	if err := sign.WriteKeyFile(keyPath, rotated); err != nil {
		t.Fatalf("drop the verify: line: %v", err)
	}
	third := startServerArgs(t, env, "serve", "--standalone")
	if errStr, res := bridgeLoad(t, third.BaseURL, rehashSkillID, "PODIUM_SIGNATURE_VERIFY_KEY="+newKey); errStr != "" {
		t.Fatalf("load after the Ed25519 key was retired = %q\nstderr: %s\nlog:\n%s", errStr, res.Stderr, third.log())
	}
}

// Spec: §4.7.9 (Key formats), §13.12 (Signing) — a key file that
// generate --algorithm ml-dsa-87 writes signs with podium sign, and podium
// verify checks the envelope with the key the file carries: the
// sign-and-verify round trip of the generated key under ML-DSA-87.
func TestStandaloneCLI_SignAndVerifyWithAGeneratedMLDSA87Key(t *testing.T) {
	t.Parallel()
	keyPath := filepath.Join(t.TempDir(), "registry-signing.key")
	if res := signingKeyTool(t, nil, "generate", "--key-file", keyPath, "--algorithm", "ml-dsa-87"); res.Exit != 0 {
		t.Fatalf("generate exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	if kf := readKeyFile(t, keyPath); kf.Private.Algorithm() != sign.AlgorithmMLDSA87 {
		t.Fatalf("generate wrote a %s key", kf.Private.Algorithm())
	}
	env := []string{"HOME=" + t.TempDir(), "PODIUM_SIGN_KEY_PATH=" + keyPath}
	for _, hash := range []string{"sha256:" + strings.Repeat("7", 64), "sha384:" + strings.Repeat("8", 96)} {
		signRes := runPodium(t, "", env, "sign", "--content-hash", hash)
		if signRes.Exit != 0 {
			t.Fatalf("sign %s exit=%d stderr=%s", hash[:7], signRes.Exit, signRes.Stderr)
		}
		verifyRes := runPodium(t, "", env, "verify", "--content-hash", hash, "--signature", strings.TrimSpace(signRes.Stdout))
		if verifyRes.Exit != 0 || !strings.Contains(verifyRes.Stderr, "verify ok") || strings.Contains(verifyRes.Stderr, "warning:") {
			t.Fatalf("verify %s exit=%d stderr=%s, want 0 with verify ok and no warning", hash[:7], verifyRes.Exit, verifyRes.Stderr)
		}
	}
}

// Spec: §4.7.9 — through the binary, under an Ed25519 key written with
// --algorithm ed25519, podium sign --content-hash refuses a sha384: value
// with exit status 1 and no envelope, signs a sha256: value, and podium
// verify --content-hash accepts an Ed25519 envelope over a sha384: value
// that an earlier release made, with a warning on standard error.
func TestStandaloneCLI_ContentHashSHA384UnderAnEd25519Key(t *testing.T) {
	t.Parallel()
	keyPath := filepath.Join(t.TempDir(), "registry-signing.key")
	if res := signingKeyTool(t, nil, "generate", "--key-file", keyPath, "--algorithm", "ed25519"); res.Exit != 0 {
		t.Fatalf("generate exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	env := []string{"HOME=" + t.TempDir(), "PODIUM_SIGN_KEY_PATH=" + keyPath}
	long := "sha384:" + strings.Repeat("8", 96)
	refused := runPodium(t, "", env, "sign", "--content-hash", long)
	if refused.Exit != 1 || strings.TrimSpace(refused.Stdout) != "" || !strings.Contains(refused.Stderr, "ml-dsa-87") {
		t.Fatalf("sign sha384: exit=%d stdout=%q stderr=%q, want 1, no envelope, and the remedy", refused.Exit, refused.Stdout, refused.Stderr)
	}
	short := "sha256:" + strings.Repeat("7", 64)
	if res := runPodium(t, "", env, "sign", "--content-hash", short); res.Exit != 0 {
		t.Fatalf("sign sha256: exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	kf := readKeyFile(t, keyPath)
	earlier, err := sign.RegistryManagedKey{PrivateKey: kf.Private}.Sign(context.Background(), long)
	if err != nil {
		t.Fatal(err)
	}
	verified := runPodium(t, "", env, "verify", "--content-hash", long, "--signature", earlier)
	if verified.Exit != 0 || !strings.Contains(verified.Stderr, "verify ok") || !strings.Contains(verified.Stderr, "warning:") {
		t.Fatalf("verify sha384: exit=%d stderr=%s, want 0 with verify ok and a warning", verified.Exit, verified.Stderr)
	}
}

// Spec: §13.12 (Signing) — the key tool refuses an --algorithm value other
// than ed25519 and ml-dsa-87 with exit status 2 and writes no file.
func TestSigningKeyTool_UnknownAlgorithm(t *testing.T) {
	t.Parallel()
	keyPath := filepath.Join(t.TempDir(), "registry-signing.key")
	res := signingKeyTool(t, nil, "generate", "--key-file", keyPath, "--algorithm", "ecdsa-p384")
	if res.Exit != 2 || !strings.Contains(res.Stderr, "is not ed25519 or ml-dsa-87") {
		t.Fatalf("generate --algorithm ecdsa-p384 exit=%d stderr=%s, want 2", res.Exit, res.Stderr)
	}
	mustNotExist(t, keyPath)
}

// openSSLWithMLDSA reports whether the openssl on PATH is OpenSSL 3.5 or
// later, the first release that implements ML-DSA-87, and whether jq and
// xxd, which the documented commands also run, are installed.
func openSSLWithMLDSA(t *testing.T) bool {
	t.Helper()
	for _, tool := range []string{"jq", "xxd"} {
		if _, err := exec.LookPath(tool); err != nil {
			return false
		}
	}
	res, ok := runExternal(t, "", 30*time.Second, "openssl", "version")
	if !ok || res.Exit != 0 {
		return false
	}
	var major, minor int
	if _, err := fmt.Sscanf(res.Stdout, "OpenSSL %d.%d", &major, &minor); err != nil {
		return false
	}
	return major > 3 || (major == 3 && minor >= 5)
}

// Spec: §4.7.10 (Delivery signature envelope), §4.7.9 (Key formats) — the
// OpenSSL commands that docs/signing-and-attestation/registry/delivery-keys.md
// gives auditors verify the ML-DSA-87 delivery signature of a response that
// an ML-DSA-87 registry served, under the context podium/delivery/v1, and
// fail under another context; the seed-only private key form derives the
// key file's public: line. The test runs the published blocks and skips when
// OpenSSL 3.5 or later, jq, or xxd is absent.
func TestDeliveryKeysDoc_OpenSSLVerifiesAnMLDSA87DeliverySignature(t *testing.T) {
	t.Parallel()
	if !openSSLWithMLDSA(t) {
		t.Skip("OpenSSL 3.5 or later, jq, and xxd are required to run the documented commands")
	}
	const page = "docs/signing-and-attestation/registry/delivery-keys.md"
	home := t.TempDir()
	keyPath := filepath.Join(home, "registry-signing.key")
	if res := signingKeyTool(t, nil, "generate", "--key-file", keyPath, "--algorithm", "ml-dsa-87"); res.Exit != 0 {
		t.Fatalf("generate exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	kf := readKeyFile(t, keyPath)
	srv := startServerArgs(t, rotationEnv(home, keyPath), "serve", "--standalone", "--layer-path", rehashRegistry(t))
	resp, err := http.Get(srv.BaseURL + "/v1/load_artifact?id=" + rehashSkillID)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	files := map[string][]byte{
		"response.json": body,
		"public.b64":    []byte(base64.StdEncoding.EncodeToString(kf.Public)),
		"private.b64":   []byte(base64.StdEncoding.EncodeToString(kf.Private)),
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(work, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	verify := docBashBlock(t, page, "openssl pkeyutl -verify")
	res := runDocBlock(t, nil, "cd "+work+"\n"+verify)
	if res.Exit != 0 || !strings.Contains(res.Stdout+res.Stderr, "Signature Verified Successfully") {
		t.Fatalf("documented verification exit=%d\nstdout:\n%s\nstderr:\n%s", res.Exit, res.Stdout, res.Stderr)
	}
	wrong := strings.Replace(verify, "context-string:podium/delivery/v1", "context-string:podium/artifact/v1", 1)
	if res := runDocBlock(t, nil, "cd "+work+"\n"+wrong); res.Exit == 0 {
		t.Errorf("the delivery signature verified under the artifact context\nstdout:\n%s", res.Stdout)
	}
	if res := runDocBlock(t, nil, "cd "+work+"\n"+docBashBlock(t, page, "openssl pkey -inform DER -in private.der")); res.Exit != 0 {
		t.Errorf("the documented seed check exit=%d\nstdout:\n%s\nstderr:\n%s", res.Exit, res.Stdout, res.Stderr)
	}
}
