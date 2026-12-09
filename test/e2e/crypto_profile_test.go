package e2e

// The §13.12 cryptography profile through the shipped binaries: the
// refusal of a profile value the settings do not admit in every process,
// the cnsa2 startup refusal that names every violation at once, the
// posture table the registry and the MCP server log under every profile,
// and `podium version`.

import (
	"encoding/base64"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness/cmdharness"
	"github.com/lennylabs/podium/pkg/sign"
)

// writeKeyFileAlg writes a registry-format key file of alg at path and
// returns its signing key.
func writeKeyFileAlg(t *testing.T, path string, alg sign.Algorithm) sign.PrivateKey {
	t.Helper()
	priv, err := sign.GenerateKey(alg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := sign.WriteKeyFile(path, sign.KeyFile{Private: priv, Public: priv.Public()}); err != nil {
		t.Fatal(err)
	}
	return priv
}

// Spec: §13.12 (Cryptography profile) — an empty PODIUM_CRYPTO_PROFILE is
// refused rather than read as unset by podium serve, podium-server,
// podium-mcp, and a podium command, and an unknown exception surface is
// refused by each, with config.invalid naming the variable.
func TestCryptoProfile_InvalidValuesRefuseEveryProcess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ env, want string }{
		{"PODIUM_CRYPTO_PROFILE=", "PODIUM_CRYPTO_PROFILE"},
		{"PODIUM_CRYPTO_EXCEPTIONS=identty", "PODIUM_CRYPTO_EXCEPTIONS"},
	} {
		out := gwExpectStartupFailure(t, "config.invalid", tc.env)
		if !strings.Contains(out, tc.want) || strings.Contains(out, "listening on") {
			t.Errorf("podium serve with %s:\n%s", tc.env, out)
		}
		res := runBin(t, cmdharness.Bin(t, "podium-server"), "", []string{tc.env, "HOME=" + t.TempDir()}, nil, 20*time.Second)
		if res.Exit == 0 || !strings.Contains(res.Stderr+res.Stdout, "config.invalid") || !strings.Contains(res.Stderr+res.Stdout, tc.want) {
			t.Errorf("podium-server with %s: exit %d\n%s%s", tc.env, res.Exit, res.Stdout, res.Stderr)
		}
		res = runBin(t, cmdharness.Bin(t, "podium-mcp"), "", []string{tc.env, "PODIUM_REGISTRY=http://127.0.0.1:1", "PODIUM_VERIFY_SIGNATURES=never"}, nil, 20*time.Second)
		if res.Exit != 2 || !strings.Contains(res.Stderr, "config.invalid") || !strings.Contains(res.Stderr, tc.want) {
			t.Errorf("podium-mcp with %s: exit %d\n%s", tc.env, res.Exit, res.Stderr)
		}
		res = runBin(t, cmdharness.Bin(t, "podium"), "", []string{tc.env}, nil, 20*time.Second, "sync", "--dry-run")
		if res.Exit != 2 || !strings.Contains(res.Stderr, "config.invalid") || !strings.Contains(res.Stderr, tc.want) {
			t.Errorf("podium sync with %s: exit %d\n%s", tc.env, res.Exit, res.Stderr)
		}
	}
}

// Spec: §13.12 (Cryptography profile) — podium version reports the profile
// and the entries, and an invalid value without failing.
func TestCryptoProfile_VersionReportsTheProfile(t *testing.T) {
	t.Parallel()
	bin := cmdharness.Bin(t, "podium")
	res := runBin(t, bin, "", []string{"PODIUM_CRYPTO_PROFILE=cnsa2", "PODIUM_CRYPTO_EXCEPTIONS=registry-client, objectstore"}, nil, 20*time.Second, "version")
	if res.Exit != 0 || !strings.Contains(res.Stdout, "cryptography: profile cnsa2, exceptions registry-client,objectstore") {
		t.Errorf("podium version under cnsa2: exit %d\n%s%s", res.Exit, res.Stdout, res.Stderr)
	}
	res = runBin(t, bin, "", []string{"PODIUM_CRYPTO_PROFILE="}, nil, 20*time.Second, "version")
	if res.Exit != 0 || !strings.Contains(res.Stdout, "cryptography: invalid (config.invalid") {
		t.Errorf("podium version with an empty profile: exit %d\n%s%s", res.Exit, res.Stdout, res.Stderr)
	}
	res = runBin(t, bin, "", nil, nil, 20*time.Second, "version")
	if res.Exit != 0 || !strings.Contains(res.Stdout, "cryptography: profile default, exceptions none") {
		t.Errorf("podium version unset: exit %d\n%s", res.Exit, res.Stdout)
	}
}

// Spec: §13.12 (Evaluation), §6.10 (config.crypto_profile_violation) —
// under cnsa2 a registry with an Ed25519 signing key and an Ed25519 anchor
// key refuses to start with one refusal that names both, before it binds
// its listener or writes its store; the signing entry admits both, and the
// start then logs the posture with the excepted state.
func TestCryptoProfile_CNSA2StartupRefusalNamesEveryViolation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	home := t.TempDir()
	signKey := filepath.Join(dir, "registry.key")
	anchorKey := filepath.Join(dir, "audit.key")
	signer := writeKeyFileAlg(t, signKey, sign.AlgorithmEd25519)
	writeKeyFileAlg(t, anchorKey, sign.AlgorithmEd25519)
	env := []string{
		"HOME=" + home,
		"PODIUM_CRYPTO_PROFILE=cnsa2",
		"PODIUM_SIGN_KEY_PATH=" + signKey,
		"PODIUM_AUDIT_SIGNING_KEY_PATH=" + anchorKey,
		"PODIUM_AUDIT_LOG_PATH=" + filepath.Join(dir, "audit.log"),
		anchorIntervalOn,
	}
	reg := writeRegistry(t, map[string]string{"seed/ARTIFACT.md": agentArtifact("seed")})
	res := runBin(t, cmdharness.Bin(t, "podium"), "", env, nil, 20*time.Second, "serve", "--standalone", "--layer-path", reg)
	out := res.Stdout + res.Stderr
	if res.Exit == 0 {
		t.Fatalf("a cnsa2 start with Ed25519 keys exited 0:\n%s", out)
	}
	for _, want := range []string{
		"config.crypto_profile_violation",
		"holds an Ed25519 signing key (entry: signing)",
		"holds an Ed25519 anchor key (entry: signing)",
		"PODIUM_CRYPTO_EXCEPTIONS",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("refusal lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "listening on") {
		t.Errorf("the refused start bound a listener:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(home, ".podium", "standalone", "podium.db")); !os.IsNotExist(err) {
		t.Errorf("the refused start wrote the store: %v", err)
	}
	srv := startServerArgs(t, append(env, "PODIUM_CRYPTO_EXCEPTIONS=signing"), "serve", "--standalone", "--layer-path", reg)
	log := srv.log()
	for _, want := range []string{
		"posture: cryptography profile cnsa2, exceptions signing",
		"posture: signing: excepted, signing key Ed25519 " + signer.Public().KeyID(),
		"posture: WARNING: signing: registry signing key " + signer.Public().KeyID() + " is an Ed25519 key",
		"posture: inbound: outside Podium",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("start log lacks %q:\n%s", want, log)
		}
	}
}

// Spec: §13.12 (Posture) — under default the registry logs the posture
// table with a warning for an Ed25519 signing key and refuses nothing.
func TestCryptoProfile_DefaultPostureWarnsAndStarts(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	signer := writeEd25519StandaloneKey(t, home)
	kf, err := sign.ReadKeyFile(signer)
	if err != nil {
		t.Fatal(err)
	}
	srv := startServerArgs(t, []string{"HOME=" + home}, "serve", "--standalone", "--layer-path", writeRegistry(t, map[string]string{"seed/ARTIFACT.md": agentArtifact("seed")}))
	log := srv.log()
	for _, want := range []string{
		"posture: cryptography profile default, exceptions none",
		"posture: signing: signing key Ed25519 " + kf.Public.KeyID(),
		"posture: WARNING: signing: registry signing key " + kf.Public.KeyID() + " is an Ed25519 key",
		"posture: audit chain: audit-event.v2, SHA-384 links; no anchor signer",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("start log lacks %q:\n%s", want, log)
		}
	}
}

// Spec: §6.2 (Posture), §13.12 (Evaluation) — podium-mcp under cnsa2
// refuses an Ed25519 key in its verification key set unless signing is
// excepted, and under default it warns while the set holds an Ed25519 key
// beside an ML-DSA-87 key.
func TestCryptoProfile_MCPKeySet(t *testing.T) {
	t.Parallel()
	ml, err := sign.GenerateKey(sign.AlgorithmMLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	ed, err := sign.GenerateKey(sign.AlgorithmEd25519)
	if err != nil {
		t.Fatal(err)
	}
	keys := base64.StdEncoding.EncodeToString(ml.Public()) + "," + base64.StdEncoding.EncodeToString(ed.Public())
	bin := cmdharness.Bin(t, "podium-mcp")
	base := []string{"PODIUM_REGISTRY=http://127.0.0.1:1", "PODIUM_VERIFY_SIGNATURES=always", "PODIUM_SIGNATURE_VERIFY_KEY=" + keys}
	res := runBin(t, bin, "", append(base, "PODIUM_CRYPTO_PROFILE=cnsa2"), nil, 20*time.Second)
	if res.Exit != 2 || !strings.Contains(res.Stderr, "config.crypto_profile_violation") || !strings.Contains(res.Stderr, "holds the Ed25519 key "+ed.Public().KeyID()) {
		t.Errorf("podium-mcp under cnsa2: exit %d\n%s", res.Exit, res.Stderr)
	}
	res = runBin(t, bin, "", append(base, "PODIUM_CRYPTO_PROFILE=cnsa2", "PODIUM_CRYPTO_EXCEPTIONS=signing"), nil, 20*time.Second)
	if res.Exit != 0 || !strings.Contains(res.Stderr, "posture: signing: excepted, verification key set") {
		t.Errorf("podium-mcp with signing excepted: exit %d\n%s", res.Exit, res.Stderr)
	}
	res = runBin(t, bin, "", base, nil, 20*time.Second)
	if res.Exit != 0 || !strings.Contains(res.Stderr, "posture: WARNING: signing: the verification key set holds an Ed25519 key beside an ML-DSA-87 key") || !strings.Contains(res.Stderr, "posture: registry-client: registry http://127.0.0.1:1; no TLS") {
		t.Errorf("podium-mcp under default: exit %d\n%s", res.Exit, res.Stderr)
	}
}

// auditTLSDestination starts a TLS server that counts the audit records it
// receives, writes its certificate to a CA file, and returns the server, the
// file, and the count.
func auditTLSDestination(t *testing.T) (*httptest.Server, string, *atomic.Int64) {
	t.Helper()
	var posts atomic.Int64
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		posts.Add(1)
	}))
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return srv, ca, &posts
}

// Spec: §13.12 (TLS under cnsa2, Evaluation) — through the shipped binary,
// a cnsa2 registry refuses the TLS session of an HTTP audit destination that
// a Go server answers, which selects AES-128-GCM, and logs the refusal with
// its surface, host, and check; an audit-export bare entry and the default
// profile deliver to the same destination.
func TestCryptoProfile_CNSA2RefusesAnAuditDestination(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"seed/ARTIFACT.md": agentArtifact("seed")})
	for _, tc := range []struct {
		name    string
		env     []string
		refused bool
	}{
		{"cnsa2", []string{"PODIUM_CRYPTO_PROFILE=cnsa2"}, true},
		{"audit-export excepted", []string{"PODIUM_CRYPTO_PROFILE=cnsa2", "PODIUM_CRYPTO_EXCEPTIONS=audit-export"}, false},
		{"default", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dest, ca, posts := auditTLSDestination(t)
			dir := t.TempDir()
			env := append([]string{
				"HOME=" + t.TempDir(),
				"PODIUM_AUDIT_TLS_CA_FILE=" + ca,
				"PODIUM_AUDIT_LOG_PATH=" + filepath.Join(dir, "audit.log") + "," + dest.URL + "/ingest",
			}, tc.env...)
			srv := startServerArgs(t, env, "serve", "--standalone", "--layer-path", reg)
			resp, err := httpClient.Get(srv.BaseURL + "/v1/search_artifacts?query=seed")
			if err == nil {
				_ = resp.Body.Close()
			}
			if tc.refused {
				want := "on the audit-export surface: the negotiated cipher suite is TLS_AES_128_GCM_SHA256"
				log, ok := waitForLog(t, srv, want, 15*time.Second)
				if !ok || !strings.Contains(log, "cnsa2: refused the TLS session with ") {
					t.Fatalf("no refusal line:\n%s", log)
				}
				if posts.Load() != 0 {
					t.Fatalf("the refused destination received %d records", posts.Load())
				}
				return
			}
			deadline := time.Now().Add(15 * time.Second)
			for posts.Load() == 0 && time.Now().Before(deadline) {
				time.Sleep(100 * time.Millisecond)
			}
			if posts.Load() == 0 || strings.Contains(srv.log(), "cnsa2: refused") {
				t.Fatalf("no delivery (%d) or a refusal:\n%s", posts.Load(), srv.log())
			}
		})
	}
}
