package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The tests in this file run scripts/release-sign.sh against a stub AWS
// CLI that signs with local keys through OpenSSL, the way the KMS keys
// sign: the ML-DSA-87 key in its EXTERNAL_MU mode and the P-384 key over a
// SHA-384 digest. OpenSSL 3.5 or later signs an external mu, so the tests
// skip where the openssl on the path is older, as on the Ubuntu runners.

// stubAWS answers `kms get-public-key` and `kms sign` from the keys under
// $STUB_KEYS, refuses a message type and algorithm pair the script must not
// send, and logs each call with the federation settings it saw.
const stubAWS = `#!/usr/bin/env bash
set -euo pipefail
{ echo "aws $*"; echo "role=${AWS_ROLE_ARN:-} token=$(cat "${AWS_WEB_IDENTITY_TOKEN_FILE:-/dev/null}") region=$AWS_RETRY_MODE"; } >> "$AWS_LOG"
args=()
while [ $# -gt 0 ]; do
  case "$1" in
    --cli-connect-timeout|--cli-read-timeout|--region) shift 2 ;;
    *) args+=("$1"); shift ;;
  esac
done
set -- "${args[@]}"
[ "$1" = kms ] || exit 64
op="$2"; shift 2
key="" msg="" type="" alg=""
while [ $# -gt 0 ]; do
  case "$1" in
    --key-id) key="$2"; shift 2 ;;
    --message) msg="${2#fileb://}"; shift 2 ;;
    --message-type) type="$2"; shift 2 ;;
    --signing-algorithm) alg="$2"; shift 2 ;;
    *) shift ;;
  esac
done
case "$op" in
  get-public-key)
    openssl pkey -in "$STUB_KEYS/$key.key" -pubout -outform DER | base64 | tr -d '\n' ;;
  sign)
    case "$type/$alg" in
      EXTERNAL_MU/ML_DSA_SHAKE_256)
        [ "$(wc -c < "$msg" | tr -d ' ')" = 64 ] || exit 65
        openssl pkeyutl -sign -inkey "$STUB_KEYS/$key.key" -in "$msg" -pkeyopt mu:1 | base64 | tr -d '\n' ;;
      DIGEST/ECDSA_SHA_384)
        [ "$(wc -c < "$msg" | tr -d ' ')" = 48 ] || exit 65
        openssl pkeyutl -sign -inkey "$STUB_KEYS/$key.key" -in "$msg" | base64 | tr -d '\n' ;;
      *) exit 66 ;;
    esac ;;
  *) exit 64 ;;
esac
`

// stubCurl prints the JSON body of the Actions OIDC token endpoint.
const stubCurl = `#!/usr/bin/env bash
printf '{"value":"oidc-token-for-test"}'
`

type signFixture struct {
	t    *testing.T
	base string
	keys string // stub KMS private keys
	pub  string // committed public keys
	dist string
	log  string
	env  []string
}

func newSignFixture(t *testing.T) *signFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the release scripts run under bash on a Linux runner")
	}
	if exec.Command("openssl", "genpkey", "-algorithm", "ML-DSA-87", "-out", os.DevNull).Run() != nil {
		t.Skip("the openssl on the path does not provide ML-DSA-87 (OpenSSL 3.5 or later)")
	}
	base := t.TempDir()
	f := &signFixture{t: t, base: base, keys: filepath.Join(base, "kms"), pub: filepath.Join(base, "pub"),
		dist: filepath.Join(base, "dist"), log: filepath.Join(base, "aws.log")}
	bin := filepath.Join(base, "bin")
	for _, d := range []string{f.keys, f.pub, f.dist, bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(bin, "aws"), stubAWS)
	write(t, filepath.Join(bin, "curl"), stubCurl)
	for _, s := range []string{"aws", "curl"} {
		if err := os.Chmod(filepath.Join(bin, s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.openssl("genpkey", "-algorithm", "ML-DSA-87", "-out", filepath.Join(f.keys, "mldsa.key"))
	f.openssl("genpkey", "-algorithm", "ML-DSA-87", "-out", filepath.Join(f.keys, "other.key"))
	f.openssl("genpkey", "-algorithm", "EC", "-pkeyopt", "ec_paramgen_curve:P-384", "-out", filepath.Join(f.keys, "p384.key"))
	f.openssl("pkey", "-in", filepath.Join(f.keys, "mldsa.key"), "-pubout", "-out", filepath.Join(f.pub, "podium-release-ml-dsa-87.pem"))
	f.openssl("pkey", "-in", filepath.Join(f.keys, "p384.key"), "-pubout", "-out", filepath.Join(f.pub, "podium-release-p384.pem"))
	write(t, filepath.Join(f.dist, "podium-linux-amd64"), "binary")
	write(t, filepath.Join(f.dist, "podium-server-image.txt"), "ghcr.io/lennylabs/podium-server@sha256:"+strings.Repeat("ab", 32)+"\n")
	f.env = []string{
		"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"STUB_KEYS=" + f.keys, "AWS_LOG=" + f.log, "RELEASE_KEYS_DIR=" + f.pub,
		"RELEASE_SIGNING_AWS_ROLE_ARN=arn:aws:iam::111122223333:role/podium-release",
		"RELEASE_SIGNING_AWS_REGION=us-east-1",
		"RELEASE_SIGNING_ML_DSA_KEY_ID=mldsa",
		"RELEASE_SIGNING_P384_KEY_ID=p384",
	}
	return f
}

func (f *signFixture) openssl(args ...string) {
	f.t.Helper()
	if out, err := exec.Command("openssl", args...).CombinedOutput(); err != nil {
		f.t.Fatalf("openssl %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// script runs scripts/release-sign.sh with the fixture's settings, extra
// replacing any setting of the same name.
func (f *signFixture) script(extra []string, args ...string) (int, string) {
	f.t.Helper()
	cmd := exec.Command("bash", append([]string{filepath.Join("..", "..", "scripts", "release-sign.sh")}, args...)...)
	env := []string{}
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "RELEASE_") || strings.HasPrefix(name, "ACTIONS_") || strings.HasPrefix(name, "AWS_") || name == "PATH" {
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = append(append(env, f.env...), extra...)
	out, err := cmd.CombinedOutput()
	if exit, ok := err.(*exec.ExitError); ok {
		return exit.ExitCode(), string(out)
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return 0, string(out)
}

// Spec: §7.3.5 (Writing the signing workflow) — the release signs
// SHA384SUMS with an ML-DSA-87 signature under the empty context and an
// ECDSA P-384 signature over its SHA-384 digest, from keys a key management
// service holds; the signatures verify with stock OpenSSL commands against
// the committed public keys, and the file lists every asset.
func TestReleaseSignScript_SignsAndVerifies(t *testing.T) {
	f := newSignFixture(t)
	code, out := f.script(nil, "sign", f.dist)
	if code != 0 {
		t.Fatalf("sign exited %d:\n%s", code, out)
	}
	sums := filepath.Join(f.dist, "SHA384SUMS")
	f.openssl("pkeyutl", "-verify", "-pubin", "-inkey", filepath.Join(f.pub, "podium-release-ml-dsa-87.pem"),
		"-rawin", "-in", sums, "-sigfile", filepath.Join(f.dist, "SHA384SUMS.ml-dsa-87.sig"))
	f.openssl("dgst", "-sha384", "-verify", filepath.Join(f.pub, "podium-release-p384.pem"),
		"-signature", filepath.Join(f.dist, "SHA384SUMS.p384.sig"), sums)
	listed, _ := os.ReadFile(sums)
	if !strings.Contains(string(listed), "  podium-linux-amd64\n") || !strings.Contains(string(listed), "  podium-server-image.txt\n") {
		t.Errorf("SHA384SUMS =\n%s", listed)
	}
	log, _ := os.ReadFile(f.log)
	for _, want := range []string{"--message-type EXTERNAL_MU --signing-algorithm ML_DSA_SHAKE_256", "--message-type DIGEST --signing-algorithm ECDSA_SHA_384", "--cli-read-timeout 60", "region=standard"} {
		if !strings.Contains(string(log), want) {
			t.Errorf("no call with %q:\n%s", want, log)
		}
	}
}

// Spec: §7.3.5 (Writing the signing workflow) — the release fails closed:
// a missing setting, a placeholder committed key, and a KMS key that
// differs from the committed one each stop it before anything is signed.
func TestReleaseSignScript_FailsClosed(t *testing.T) {
	f := newSignFixture(t)
	code, out := f.script([]string{"RELEASE_SIGNING_P384_KEY_ID="}, "check-keys")
	if code != 1 || !strings.Contains(out, "RELEASE_SIGNING_P384_KEY_ID") {
		t.Errorf("a missing setting passed: exit %d:\n%s", code, out)
	}
	if code, out := f.script([]string{"RELEASE_SIGNING_ML_DSA_KEY_ID=other"}, "sign", f.dist); code != 1 || !strings.Contains(out, "differs") {
		t.Errorf("a different KMS key passed: exit %d:\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(f.dist, "SHA384SUMS")); err == nil {
		t.Error("SHA384SUMS was written although the key check failed")
	}
	// The fixture's own keys marked as placeholders, so the check does not
	// depend on the committed keys, which the release keys replace.
	placeholders := filepath.Join(f.base, "placeholder-keys")
	if err := os.MkdirAll(placeholders, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"podium-release-ml-dsa-87.pem", "podium-release-p384.pem"} {
		key, err := os.ReadFile(filepath.Join(f.pub, name))
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(placeholders, name), placeholderMarker+": not a Podium release key.\n"+string(key))
	}
	if code, out := f.script([]string{"RELEASE_KEYS_DIR=" + placeholders}, "check-keys"); code != 1 || !strings.Contains(out, "placeholder") {
		t.Errorf("placeholder keys passed: exit %d:\n%s", code, out)
	}
	if code, _ := f.script(nil, "sign"); code != 1 {
		t.Errorf("sign without a directory exited %d, want 1", code)
	}
	if code, _ := f.script(nil, "sign", filepath.Join(f.base, "missing")); code != 1 {
		t.Errorf("sign of a missing directory exited %d, want 1", code)
	}
	if code, _ := f.script(nil); code != 2 {
		t.Errorf("no subcommand exited %d, want 2", code)
	}
}

// Spec: §7.3.5 (Writing the signing workflow) — on GitHub Actions the
// script hands the job's OIDC token to the AWS CLI with the role to assume.
func TestReleaseSignScript_Federates(t *testing.T) {
	f := newSignFixture(t)
	code, out := f.script([]string{
		"ACTIONS_ID_TOKEN_REQUEST_URL=https://token.example/?x=1", "ACTIONS_ID_TOKEN_REQUEST_TOKEN=request-token",
		"RUNNER_TEMP=" + f.base, "GITHUB_RUN_ID=42",
	}, "check-keys")
	if code != 0 {
		t.Fatalf("check-keys exited %d:\n%s", code, out)
	}
	log, _ := os.ReadFile(f.log)
	if !strings.Contains(string(log), "role=arn:aws:iam::111122223333:role/podium-release token=oidc-token-for-test") {
		t.Errorf("the AWS CLI did not receive the role and the OIDC token:\n%s", log)
	}
}
