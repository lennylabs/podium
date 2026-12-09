package e2e

// End-to-end coverage of the §6.3.2 runtime key algorithms rule through the
// real binaries: `podium admin runtime register` refuses a key below the
// identity key minimum and writes an ML-DSA-87 record, a registry refuses to
// start on a record below the minimum, and a registry that trusts an
// ML-DSA-87 record admits a token the runtime signs with ML-DSA-87.

import (
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"

	"github.com/lennylabs/podium/pkg/identity"
)

// writePublicPEM writes pub as a PKIX PEM file and returns its path.
func writePublicPEM(t *testing.T, pub any) string {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatalf("marshal public key: %v", err)
	}
	path := filepath.Join(t.TempDir(), "runtime-pub.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write pem: %v", err)
	}
	return path
}

// Spec: §6.3.2 (Runtime key algorithms) — `podium admin runtime register`
// refuses an RSA key below 2048 bits with the reason and the recommended
// algorithms, leaves the keys file unwritten, and names the recommended
// runtime algorithms in its help.
func TestAdminRuntimeRegister_RefusesKeyBelowMinimum(t *testing.T) {
	t.Parallel()
	weak, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	keysPath := filepath.Join(t.TempDir(), "runtime-keys.json")
	res := runPodium(t, t.TempDir(), []string{"HOME=" + t.TempDir()},
		"admin", "runtime", "register",
		"--keys-file", keysPath,
		"--issuer", injIssuer,
		"--algorithm", "RS256",
		"--public-key-file", writePublicPEM(t, &weak.PublicKey))
	if res.Exit != 1 {
		t.Fatalf("exit = %d, want 1\nstdout: %s\nstderr: %s", res.Exit, res.Stdout, res.Stderr)
	}
	for _, want := range []string{"RSA key is 1024 bits, want at least 2048", "ES384", "ML-DSA-87"} {
		if !strings.Contains(res.Stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, res.Stderr)
		}
	}
	if _, err := os.Stat(keysPath); !os.IsNotExist(err) {
		t.Errorf("keys file exists after a refused register (stat err %v)", err)
	}

	help := runPodium(t, t.TempDir(), []string{"HOME=" + t.TempDir()}, "admin", "runtime", "register", "-h")
	out := help.Stdout + help.Stderr
	if !strings.Contains(out, "ES384, RS256 with RSA of at least 2048 bits, and ML-DSA-87 are recommended") {
		t.Errorf("help does not name the recommended algorithms:\n%s", out)
	}
}

// Spec: §6.3.2 (Runtime key algorithms), §13.12 (PODIUM_RUNTIME_KEYS_PATH) —
// a keys file whose record holds an RSA key below 2048 bits refuses the start
// under every identity provider, and the message names the record's issuer
// and the remedy.
// Matrix: §6.10 (config.runtime_keys_unavailable)
func TestStandaloneServer_RuntimeKeyBelowMinimumFailsStartup(t *testing.T) {
	t.Parallel()
	weak, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	pubPEM, err := os.ReadFile(writePublicPEM(t, &weak.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal([]map[string]string{{"issuer": "legacy-runtime", "algorithm": "RS256", "public_key_pem": string(pubPEM)}})
	keys := filepath.Join(t.TempDir(), "keys.json")
	if err := os.WriteFile(keys, body, 0o600); err != nil {
		t.Fatal(err)
	}
	out := smallteamRawExecFail(t,
		[]string{"HOME=" + t.TempDir(), "PODIUM_RUNTIME_KEYS_PATH=" + keys},
		"serve", "--standalone")
	for _, want := range []string{"config.runtime_keys_unavailable", `"legacy-runtime"`, "1024 bits", "or remove the record"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// Spec: §6.3.2 (Runtime key algorithms) — `podium admin runtime register`
// writes an ML-DSA-87 record, the registry boots from it, and a token the
// runtime signs with ML-DSA-87 is admitted while an RS256 token under the
// same issuer is rejected with auth.untrusted_runtime.
func TestAdminRuntimeRegister_MLDSA87SeedsABootableKeysFile(t *testing.T) {
	t.Parallel()
	pq, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	keysPath := filepath.Join(t.TempDir(), "runtime-keys.json")
	res := runPodium(t, t.TempDir(), []string{"HOME=" + t.TempDir()},
		"admin", "runtime", "register",
		"--keys-file", keysPath,
		"--issuer", injIssuer,
		"--algorithm", "ML-DSA-87",
		"--public-key-file", writePublicPEM(t, pq.PublicKey()))
	if res.Exit != 0 {
		t.Fatalf("admin runtime register exit = %d\nstdout: %s\nstderr: %s", res.Exit, res.Stdout, res.Stderr)
	}

	srv := startServerArgs(t, []string{
		"HOME=" + t.TempDir(),
		"PODIUM_IDENTITY_PROVIDER=injected-session-token",
		"PODIUM_OAUTH_AUDIENCE=" + injAudience,
		"PODIUM_RUNTIME_KEYS_PATH=" + keysPath,
		"PODIUM_DEFAULT_LAYER_VISIBILITY=public",
	}, "serve", "--standalone", "--layer-path", apiReg(t))

	signed, err := jwt.NewWithClaims(identity.SigningMethodMLDSA87, injClaims("alice")).SignedString(pq)
	if err != nil {
		t.Fatalf("sign ML-DSA-87 token: %v", err)
	}
	if status, body := injGet(t, srv.BaseURL+"/v1/search_artifacts?query=variance", signed); status != http.StatusOK {
		t.Fatalf("ML-DSA-87 token status = %d, want 200\nbody: %s", status, body)
	}
	rsaPriv, _ := injKeyPair(t)
	status, body := injGet(t, srv.BaseURL+"/v1/search_artifacts?query=variance", injSignJWT(t, rsaPriv, injClaims("alice")))
	if status != http.StatusUnauthorized || !strings.Contains(string(body), "auth.untrusted_runtime") {
		t.Errorf("RS256 token for the ML-DSA-87 record = %d %s, want 401 auth.untrusted_runtime", status, body)
	}
}

// Spec: §6.3.2 (Runtime key algorithms) — the remedy the start refusal names
// works: `podium admin runtime register --keys-file` replaces a record of
// the same issuer that breaks the runtime key rule, and the file then loads.
// A record of another issuer that breaks the rule still refuses the command
// and leaves the file unchanged.
func TestAdminRuntimeRegister_ReplacesARecordBelowMinimum(t *testing.T) {
	t.Parallel()
	weakPEM := func() string {
		weak, err := rsa.GenerateKey(rand.Reader, 1024)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(writePublicPEM(t, &weak.PublicKey))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	writeKeys := func(records ...map[string]string) string {
		body, _ := json.Marshal(records)
		path := filepath.Join(t.TempDir(), "keys.json")
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	pq, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	register := func(keysPath string) cliResult {
		return runPodium(t, t.TempDir(), []string{"HOME=" + t.TempDir()},
			"admin", "runtime", "register", "--keys-file", keysPath, "--issuer", "legacy-runtime",
			"--algorithm", "ML-DSA-87", "--public-key-file", writePublicPEM(t, pq.PublicKey()))
	}

	keys := writeKeys(map[string]string{"issuer": "legacy-runtime", "algorithm": "RS256", "public_key_pem": weakPEM()})
	if res := register(keys); res.Exit != 0 {
		t.Fatalf("register over a record below the minimum: exit %d\nstderr: %s", res.Exit, res.Stderr)
	}
	reg, err := identity.LoadFilePersistedRuntimeKeyRegistry(keys)
	if err != nil {
		t.Fatalf("the rewritten keys file does not load: %v", err)
	}
	if all := reg.All(); len(all) != 1 || all[0].Issuer != "legacy-runtime" || all[0].Algorithm != "ML-DSA-87" {
		t.Fatalf("records after register = %+v", all)
	}

	other := writeKeys(
		map[string]string{"issuer": "legacy-runtime", "algorithm": "RS256", "public_key_pem": weakPEM()},
		map[string]string{"issuer": "other-runtime", "algorithm": "RS256", "public_key_pem": weakPEM()},
	)
	before, _ := os.ReadFile(other)
	res := register(other)
	if res.Exit != 1 || !strings.Contains(res.Stderr, `"other-runtime"`) || !strings.Contains(res.Stderr, "1024 bits") {
		t.Errorf("register beside another issuer's record below the minimum: exit %d\nstderr: %s", res.Exit, res.Stderr)
	}
	if after, _ := os.ReadFile(other); string(after) != string(before) {
		t.Error("a refused register rewrote the keys file")
	}
}
