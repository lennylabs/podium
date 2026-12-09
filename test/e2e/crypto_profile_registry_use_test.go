package e2e

import (
	"net"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lennylabs/podium/pkg/sign"
)

// countingListener accepts TCP connections, counts them, and closes each,
// and returns the listener address with the count.
func countingListener(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var n atomic.Int64
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			n.Add(1)
			_ = c.Close()
		}
	}()
	return ln.Addr().String(), &n
}

// Spec: §13.12 (Git over SSH, Evaluation: at use) — through the binary, a
// cnsa2 registry without a bare git-transport entry refuses the fetch of a
// layer registered through the API whose source uses SSH: the reingest
// fails with ingest.source_unreachable without waiting for the fetch
// deadline, the remote receives no connection, and the registry logs the
// surface, the host, and the check. The registry process has no SSH agent,
// so the log line is what tells the refusal apart from a fetch that fails
// on its own; TestSnapshot_SSHRefusedUnderCNSA2 pins that a refused fetch
// never dials a remote it otherwise would.
// Matrix: §6.10 (ingest.source_unreachable)
func TestCryptoProfile_CNSA2RefusesAGitFetchOverSSH(t *testing.T) {
	t.Parallel()
	mlKey := t.TempDir() + "/registry.key"
	writeKeyFileAlg(t, mlKey, sign.AlgorithmMLDSA87)
	addr, conns := countingListener(t)
	srv := startServerArgs(t, []string{
		"HOME=" + t.TempDir(),
		"PODIUM_CRYPTO_PROFILE=cnsa2",
		"PODIUM_SIGN_KEY_PATH=" + mlKey,
		"PODIUM_GIT_FETCH_TIMEOUT=2s",
	}, "serve", "--standalone")
	reg := runPodium(t, "", nil, "layer", "register", "--registry", srv.BaseURL,
		"--id", "acme-ssh", "--repo", "ssh://git@"+addr+"/acme/layer.git", "--ref", "main")
	cliWantExit(t, reg, 0, "register the ssh layer")

	res := runPodium(t, "", nil, "layer", "reingest", "--registry", srv.BaseURL, "acme-ssh")
	cliWantExit(t, res, 1, "reingest of an ssh layer under cnsa2")
	cliContains(t, res.Stderr, "ingest.source_unreachable", "reingest refusal")
	if strings.Contains(res.Stderr, "PODIUM_GIT_FETCH_TIMEOUT") {
		t.Errorf("the refusal waited for the fetch deadline:\n%s", res.Stderr)
	}
	if n := conns.Load(); n != 0 {
		t.Errorf("the remote received %d connections, want none", n)
	}
	want := "cnsa2: refused the SSH connection to 127.0.0.1 on the git-transport surface"
	if log := srv.log(); !strings.Contains(log, want) {
		t.Errorf("the registry log lacks %q:\n%s", want, log)
	}
}

// Spec: §13.12 (Signing, Evaluation) — through both binaries, sign-stored-rows
// under cnsa2 evaluates the signing key it reads as a start does: an Ed25519
// key without a signing entry exits 1 with config.crypto_profile_violation,
// and a signing entry admits it.
// Matrix: §6.10 (config.crypto_profile_violation)
func TestCryptoProfile_CNSA2SignStoredRowsRefusesAnEd25519Key(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	keyPath := t.TempDir() + "/registry-signing.key"
	env := append(rotationEnv(home, keyPath), "PODIUM_CRYPTO_PROFILE=cnsa2")
	generateKeyFile(t, keyPath, "--algorithm", "ed25519")
	for _, res := range []cliResult{
		signStoredRows(t, env, "--dry-run"),
		runServerBin(t, env, "sign-stored-rows", "--dry-run"),
	} {
		if res.Exit != 1 || !strings.Contains(res.Stderr, "config.crypto_profile_violation") || !strings.Contains(res.Stderr, "Ed25519 signing key") {
			t.Errorf("exit %d, want 1 with config.crypto_profile_violation naming the Ed25519 key\nstderr:\n%s", res.Exit, res.Stderr)
		}
	}
	excepted := signStoredRows(t, append(env, "PODIUM_CRYPTO_EXCEPTIONS=signing"), "--dry-run")
	if strings.Contains(excepted.Stderr, "config.crypto_profile_violation") {
		t.Errorf("a signing entry did not admit the key\nstderr:\n%s", excepted.Stderr)
	}
}
