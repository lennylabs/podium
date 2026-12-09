package e2e

// End-to-end tests for docs/deployment/operations/observability.md (D-audit-anchor).
//
// The §8.6 anchor key is an Ed25519 key or an ML-DSA-87 key (§4.7.9 Key
// formats). These tests drive the compiled binaries: the documented anchor key
// replacement writes an ML-DSA-87 key file at a new path with `podium admin
// signing-key generate`, the registry anchors the chain head under it with the
// podium/audit-anchor/v1 context, the documented OpenSSL commands verify the
// anchor, a generated anchor key is ML-DSA-87, an Ed25519 anchor key written
// with --algorithm ed25519 anchors with no context, and the shared-key refusal
// compares ML-DSA-87 keys.

import (
	"context"
	"encoding/base64"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/sign"
)

const observabilityPage = "docs/deployment/operations/observability.md"

// anchorJourney starts a standalone registry that anchors every second with
// the anchor key at keyPath (generated when absent), runs one search so the
// chain is not empty, waits for an audit.anchored record, and returns the
// audit log path and that record.
func anchorJourney(t *testing.T, keyPath string) (string, anchoredEvent) {
	t.Helper()
	home := t.TempDir()
	auditPath := filepath.Join(home, "audit.log")
	srv := startServerArgs(t, []string{
		"HOME=" + home,
		"PODIUM_AUDIT_LOG_PATH=" + auditPath,
		"PODIUM_AUDIT_SIGNING_KEY_PATH=" + keyPath,
		"PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS=1",
	}, anchorStartArgs(t)...)
	getJSON(t, srv.BaseURL+"/v1/search_artifacts?query="+url.QueryEscape("seed"), nil)
	if !brPollContains(auditPath, `"type":"audit.anchored"`, 15*time.Second) {
		t.Fatalf("audit log never recorded an audit.anchored event\nlog:\n%s", brReadOrEmpty(auditPath))
	}
	return auditPath, auditLastAnchored(t, auditPath)
}

// Spec: §8.6 (Local chain-head anchoring), §13.12 (PODIUM_AUDIT_SIGNING_KEY_PATH),
// §4.7.9 (Key formats), §11 (Record version 4 tests) — an anchor key written with `podium admin signing-key
// generate --algorithm ml-dsa-87` at a new path is accepted at start, and the
// registry anchors the chain head under the podium/audit-anchor/v1 context.
// The registry starts on a new store, so its chain is audit schema version 2
// and the head has 96 digits, anchored as sha384:<head> (§8.6 Audit schema
// version): the anchor verifies under the key's public
// half with that context, and not under the artifact or delivery context or
// over another head. The documented OpenSSL commands verify the same anchor
// and refuse it under another context string.
func TestAuditAnchor_MLDSA87KeyAnchorsTheChain(t *testing.T) {
	t.Parallel()
	keyPath := filepath.Join(t.TempDir(), "audit-mldsa.key")
	res := signingKeyTool(t, nil, "generate", "--algorithm", "ml-dsa-87", "--key-file", keyPath)
	if res.Exit != 0 {
		t.Fatalf("generate exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	kf := readKeyFile(t, keyPath)
	if kf.Private.Algorithm() != sign.AlgorithmMLDSA87 {
		t.Fatalf("generated anchor key is %s, want ml-dsa-87", kf.Private.Algorithm())
	}
	if first := strings.SplitN(res.Stdout, "\n", 2)[0]; first != base64.StdEncoding.EncodeToString(kf.Public) {
		t.Errorf("generate did not print the new public key first:\n%s", res.Stdout)
	}
	before, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}

	auditPath, anchored := anchorJourney(t, keyPath)
	if len(anchored.Target) != 96 {
		t.Fatalf("anchored head %q is not the 96-digit head of a version 2 chain", anchored.Target)
	}
	value := anchoredValue(anchored.Target)
	verifier := sign.RegistryManagedKey{PublicKey: kf.Public, Context: sign.ContextAuditAnchor}
	if err := verifier.Verify(context.Background(), value, anchored.Envelope); err != nil {
		t.Errorf("anchor does not verify under the ML-DSA-87 anchor key: %v", err)
	}
	if err := verifier.Verify(context.Background(), anchoredValue(flipLastHexNibble(anchored.Target)), anchored.Envelope); err == nil {
		t.Error("anchor verified over another chain head")
	}
	for _, other := range []string{sign.ContextArtifact, sign.ContextDelivery} {
		if err := (sign.RegistryManagedKey{PublicKey: kf.Public, Context: other}).Verify(context.Background(), value, anchored.Envelope); err == nil {
			t.Errorf("anchor verified under the %s context", other)
		}
	}
	if after, err := os.ReadFile(keyPath); err != nil || string(after) != string(before) {
		t.Errorf("the registry changed the anchor key file (err %v)", err)
	}

	t.Run("documented OpenSSL commands", func(t *testing.T) {
		if !openSSLWithMLDSA(t) {
			t.Skip("OpenSSL 3.5 or later, jq, and xxd are required to run the documented commands")
		}
		work := anchorDocWorkDir(t, auditPath, kf.Public)
		verify := docBashBlock(t, observabilityPage, "context-string:podium/audit-anchor/v1")
		res := runDocBlock(t, nil, "cd "+work+"\n"+verify)
		if res.Exit != 0 || !strings.Contains(res.Stdout+res.Stderr, "Signature Verified Successfully") {
			t.Fatalf("documented verification exit=%d\nstdout:\n%s\nstderr:\n%s", res.Exit, res.Stdout, res.Stderr)
		}
		wrong := strings.Replace(verify, "context-string:podium/audit-anchor/v1", "context-string:podium/artifact/v1", 1)
		if res := runDocBlock(t, nil, "cd "+work+"\n"+wrong); res.Exit == 0 {
			t.Errorf("the anchor verified under the artifact context\nstdout:\n%s", res.Stdout)
		}
	})
}

// anchoredValue is the digest an anchor of head signs: sha256:<head> for the
// 64-digit head of a version 1 chain and sha384:<head> for the 96-digit head
// of a version 2 chain.
//
// Spec: §8.6 (Local chain-head anchoring, Audit schema version)
func anchoredValue(head string) string {
	if len(head) == 96 {
		return "sha384:" + head
	}
	return "sha256:" + head
}

// anchorDocWorkDir returns a directory holding what the documented OpenSSL
// commands read: a copy of the audit file as audit.log and the anchor public
// key's base64 text as public.b64.
func anchorDocWorkDir(t *testing.T, auditPath string, pub sign.PublicKey) string {
	t.Helper()
	work := t.TempDir()
	log, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"audit.log":  log,
		"public.b64": []byte(base64.StdEncoding.EncodeToString(pub)),
	} {
		if err := os.WriteFile(filepath.Join(work, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return work
}

// Spec: §13.12 (PODIUM_AUDIT_SIGNING_KEY_PATH), §8.6, §11 (Record version 4
// tests) — when anchoring runs and
// the anchor key file is absent, the registry generates an ML-DSA-87 key file,
// and its anchors verify under that key with the podium/audit-anchor/v1
// context and under no other context.
func TestAuditAnchor_GeneratedKeyIsMLDSA87(t *testing.T) {
	t.Parallel()
	keyPath := filepath.Join(t.TempDir(), "audit.key")
	_, anchored := anchorJourney(t, keyPath)
	kf := readKeyFile(t, keyPath)
	if kf.Private.Algorithm() != sign.AlgorithmMLDSA87 {
		t.Fatalf("generated anchor key is %s, want ml-dsa-87", kf.Private.Algorithm())
	}
	value := anchoredValue(anchored.Target)
	if err := (sign.RegistryManagedKey{PublicKey: kf.Public, Context: sign.ContextAuditAnchor}).Verify(context.Background(), value, anchored.Envelope); err != nil {
		t.Errorf("anchor does not verify under the generated ML-DSA-87 key: %v", err)
	}
	if err := (sign.RegistryManagedKey{PublicKey: kf.Public, Context: sign.ContextArtifact}).Verify(context.Background(), value, anchored.Envelope); err == nil {
		t.Error("anchor verified under the artifact context")
	}
}

// Spec: §13.12 (PODIUM_AUDIT_SIGNING_KEY_PATH), §8.6 — an anchor key written
// with `podium admin signing-key generate --algorithm ed25519` before anchoring
// first runs is used as it is, and its anchors verify under that key with no
// context. The documented OpenSSL commands for an Ed25519 anchor key verify
// the same anchor.
func TestAuditAnchor_Ed25519KeyAnchorsTheChain(t *testing.T) {
	t.Parallel()
	keyPath := filepath.Join(t.TempDir(), "audit.key")
	if res := signingKeyTool(t, nil, "generate", "--algorithm", "ed25519", "--key-file", keyPath); res.Exit != 0 {
		t.Fatalf("generate --algorithm ed25519 exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	auditPath, anchored := anchorJourney(t, keyPath)
	kf := readKeyFile(t, keyPath)
	if kf.Private.Algorithm() != sign.AlgorithmEd25519 {
		t.Fatalf("anchor key is %s, want ed25519", kf.Private.Algorithm())
	}
	if err := (sign.RegistryManagedKey{PublicKey: kf.Public}).Verify(context.Background(), anchoredValue(anchored.Target), anchored.Envelope); err != nil {
		t.Errorf("anchor does not verify under the Ed25519 key: %v", err)
	}

	t.Run("documented OpenSSL commands", func(t *testing.T) {
		if !openSSLWithMLDSA(t) {
			t.Skip("OpenSSL 3.5 or later, jq, and xxd are required to run the documented commands")
		}
		work := anchorDocWorkDir(t, auditPath, kf.Public)
		// The Ed25519 block reuses anchored.json, message.bin, and
		// signature.bin, which the first block writes. The rest of that block
		// reads an ML-DSA-87 key, so only its grep and jq lines run here.
		var prep strings.Builder
		for _, line := range strings.Split(docBashBlock(t, observabilityPage, "context-string:podium/audit-anchor/v1"), "\n") {
			if strings.HasPrefix(line, "grep ") || strings.HasPrefix(line, "jq ") {
				prep.WriteString(line + "\n")
			}
		}
		if strings.Count(prep.String(), "\n") != 3 {
			t.Fatalf("the documented block no longer has its grep line and two jq lines:\n%s", prep.String())
		}
		ed := docBashBlock(t, observabilityPage, "302a300506032b6570032100")
		res := runDocBlock(t, nil, "cd "+work+"\n"+prep.String()+ed)
		if res.Exit != 0 || !strings.Contains(res.Stdout+res.Stderr, "Signature Verified Successfully") {
			t.Fatalf("documented Ed25519 verification exit=%d\nstdout:\n%s\nstderr:\n%s", res.Exit, res.Stdout, res.Stderr)
		}
	})
}

// Spec: §8.6, §13.12 (PODIUM_AUDIT_SIGNING_KEY_PATH) — with registry signing
// on, an ML-DSA-87 anchor key equal to the ML-DSA-87 registry signing key
// refuses startup, whatever the keys' algorithm, naming the key_id and both
// paths, and no anchor is recorded.
// Matrix: §6.10 (config.audit_anchor_key_shared)
func TestAuditAnchor_SharedMLDSA87KeyRefusesStart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	seed, err := sign.GenerateKey(sign.AlgorithmMLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	kf := sign.KeyFile{Private: seed, Public: seed.Public()}
	regPath := filepath.Join(dir, "registry-signing.key")
	anchorPath := filepath.Join(dir, "audit.key")
	anchorWriteKey(t, regPath, kf)
	anchorWriteKey(t, anchorPath, kf)
	auditPath := filepath.Join(dir, "audit.log")
	out := anchorExpectRefusal(t, "config.audit_anchor_key_shared",
		"PODIUM_SIGN=registry-key",
		"PODIUM_SIGN_KEY_PATH="+regPath,
		"PODIUM_AUDIT_SIGNING_KEY_PATH="+anchorPath,
		"PODIUM_AUDIT_LOG_PATH="+auditPath,
		anchorIntervalOn,
	)
	for _, want := range []string{kf.Public.KeyID(), regPath, anchorPath} {
		if !strings.Contains(out, want) {
			t.Errorf("refusal does not name %s:\n%s", want, out)
		}
	}
	if strings.Contains(out, base64.StdEncoding.EncodeToString(seed)) {
		t.Errorf("refusal output carries the seed:\n%s", out)
	}
	anchorAssertNoAnchorEvent(t, auditPath)
}
