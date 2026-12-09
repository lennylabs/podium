package e2e

import (
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/ssh/agent"

	"github.com/lennylabs/podium/pkg/sign"
)

// holdingListener accepts TCP connections, counts them, and holds each open
// until the test ends, so a fetch that dials it waits for its own deadline.
// It returns the listener address with the count.
func holdingListener(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var n atomic.Int64
	var mu sync.Mutex
	var held []net.Conn
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range held {
			_ = c.Close()
		}
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			n.Add(1)
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		}
	}()
	return ln.Addr().String(), &n
}

// sshClientEnv starts an SSH agent that holds one Ed25519 key and writes an
// empty known_hosts file, and returns the environment that points a Git
// fetch over SSH at them, so a fetch that the profile does not refuse dials
// its remote. A unix socket path is limited to about 100 bytes, so the
// socket goes in a short directory of its own.
func sshClientEnv(t *testing.T) []string {
	t.Helper()
	dir, err := os.MkdirTemp("", "pga")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "agent.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keyring := agent.NewKeyring()
	if err := keyring.Add(agent.AddedKey{PrivateKey: key}); err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				_ = agent.ServeAgent(keyring, c)
				_ = c.Close()
			}()
		}
	}()
	knownHosts := filepath.Join(dir, "known_hosts")
	if err := os.WriteFile(knownHosts, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{"SSH_AUTH_SOCK=" + ln.Addr().String(), "SSH_KNOWN_HOSTS=" + knownHosts}
}

// Spec: §13.12 (Git over SSH, Evaluation: at use) — through the binary, a
// cnsa2 registry without a bare git-transport entry refuses the fetch of a
// layer registered through the API whose source uses SSH: the reingest
// fails with ingest.source_unreachable without waiting for the fetch
// deadline, the remote receives no connection, and the registry logs the
// surface, the host, and the check. The registry process has an SSH agent
// and a known_hosts file, so without the refusal the fetch would dial the
// remote, which holds the connection until the deadline.
// Matrix: §6.10 (ingest.source_unreachable)
func TestCryptoProfile_CNSA2RefusesAGitFetchOverSSH(t *testing.T) {
	t.Parallel()
	mlKey := t.TempDir() + "/registry.key"
	writeKeyFileAlg(t, mlKey, sign.AlgorithmMLDSA87)
	addr, conns := holdingListener(t)
	srv := startServerArgs(t, append([]string{
		"HOME=" + t.TempDir(),
		"PODIUM_CRYPTO_PROFILE=cnsa2",
		"PODIUM_SIGN_KEY_PATH=" + mlKey,
		"PODIUM_GIT_FETCH_TIMEOUT=2s",
	}, sshClientEnv(t)...), "serve", "--standalone")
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
