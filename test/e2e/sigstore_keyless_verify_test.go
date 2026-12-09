package e2e

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/sign"
)

// keylessFixture is the trust material, envelopes, and counting fake
// Sigstore server one keyless CLI test drives the podium binary against.
type keylessFixture struct {
	files    sigstoreharness.Files
	srvURL   string
	requests *atomic.Int64
}

// newKeylessFixture writes the harness trusted root and envelopes to a
// temporary directory and starts a fake Fulcio, Rekor, and timestamp
// authority that counts every request it receives.
func newKeylessFixture(t *testing.T) keylessFixture {
	t.Helper()
	h := sigstoreharness.New(t)
	var requests atomic.Int64
	srv := h.FakeServer(t, sigstoreharness.WithRequestCounter(&requests))
	return keylessFixture{
		files:    h.WriteFiles(t, t.TempDir()),
		srvURL:   srv.URL,
		requests: &requests,
	}
}

// envelope returns the contents of the named envelope file, which every
// case passes as the --signature value.
func (f keylessFixture) envelope(t *testing.T, name string) string {
	t.Helper()
	body, err := os.ReadFile(f.files.Envelopes[name])
	if err != nil {
		t.Fatalf("read envelope %s: %v", name, err)
	}
	return string(body)
}

// env sets every PODIUM_SIGSTORE_* variable explicitly. mergeEnv does not
// scrub that prefix, so a developer shell carrying the live-smoke variables
// would otherwise leak into the subprocess. The three endpoints point at the
// counting server, because an empty URL takes its public-good default.
// overrides replaces the defaults below by key.
func (f keylessFixture) env(overrides map[string]string) []string {
	vars := map[string]string{
		"PODIUM_SIGSTORE_TRUSTED_ROOT_FILE":   f.files.TrustedRoot,
		"PODIUM_SIGSTORE_TRUST_ROOT_PEM_FILE": "",
		"PODIUM_SIGSTORE_FULCIO_URL":          f.srvURL,
		"PODIUM_SIGSTORE_REKOR_URL":           f.srvURL,
		"PODIUM_SIGSTORE_TSA_URL":             f.srvURL + "/api/v1/timestamp",
		"PODIUM_SIGSTORE_OIDC_TOKEN":          "",
		"PODIUM_SIGSTORE_CERT_IDENTITY":       sigstoreharness.DefaultSAN,
		"PODIUM_SIGSTORE_CERT_OIDC_ISSUER":    sigstoreharness.DefaultIssuer,
		"PODIUM_SIGSTORE_REQUEST_TIMEOUT":     "",
		"PODIUM_SIGNATURE_PROVIDER":           "",
	}
	for k, v := range overrides {
		vars[k] = v
	}
	out := make([]string, 0, len(vars))
	for k, v := range vars {
		out = append(out, k+"="+v)
	}
	return out
}

// Spec: §4.7.9, §6.2 — podium verify --provider sigstore-keyless accepts a
// keyless bundle whose timestamp, log entry, chain, and leaf identity hold
// against the trusted_root.json at PODIUM_SIGSTORE_TRUSTED_ROOT_FILE and
// the identity policy in PODIUM_SIGSTORE_CERT_IDENTITY and
// PODIUM_SIGSTORE_CERT_OIDC_ISSUER, and refuses otherwise, including a
// keyless envelope in the 0.7.0 format. The harness clock is 2026-01-15, so
// every accepted leaf has expired on the wall clock: acceptance shows the
// chain check runs at the verified time. Verification is offline, so the
// counting server sees no request in any case.
func TestPodiumVerify_SigstoreKeyless(t *testing.T) {
	t.Parallel()
	f := newKeylessFixture(t)
	cases := []struct {
		name      string
		envelope  string
		overrides map[string]string
		wantExit  int
		want      []string
	}{
		{
			// The invalid request timeout pins that podium verify does not
			// read PODIUM_SIGSTORE_REQUEST_TIMEOUT: verification is offline.
			name:      "matching identity and issuer",
			envelope:  sigstoreharness.EnvelopeValid,
			overrides: map[string]string{"PODIUM_SIGSTORE_REQUEST_TIMEOUT": "abc"},
			want:      []string{"verify ok"},
		},
		{
			name:      "identity list",
			envelope:  sigstoreharness.EnvelopeValid,
			overrides: map[string]string{"PODIUM_SIGSTORE_CERT_IDENTITY": "bob@acme.com, alice@acme.com"},
			want:      []string{"verify ok"},
		},
		{
			name:     "identity mismatch",
			envelope: sigstoreharness.EnvelopeForeignSAN,
			wantExit: 1,
			want:     []string{"verify failed", "certificate identity mismatch"},
		},
		{
			name:      "identity empty",
			envelope:  sigstoreharness.EnvelopeValid,
			overrides: map[string]string{"PODIUM_SIGSTORE_CERT_IDENTITY": ""},
			wantExit:  1,
			want:      []string{"verify failed", "PODIUM_SIGSTORE_CERT_IDENTITY"},
		},
		{
			name:      "issuer empty",
			envelope:  sigstoreharness.EnvelopeValid,
			overrides: map[string]string{"PODIUM_SIGSTORE_CERT_OIDC_ISSUER": ""},
			wantExit:  1,
			want:      []string{"verify failed", "PODIUM_SIGSTORE_CERT_OIDC_ISSUER"},
		},
		{
			name:     "0.7.0 envelope",
			envelope: sigstoreharness.EnvelopeLegacy,
			wantExit: 1,
			want:     []string{"verify failed", "keyless envelope from 0.7.0 or earlier"},
		},
		{
			name:     "only the removed PEM variable",
			envelope: sigstoreharness.EnvelopeValid,
			overrides: map[string]string{
				"PODIUM_SIGSTORE_TRUSTED_ROOT_FILE":   "",
				"PODIUM_SIGSTORE_TRUST_ROOT_PEM_FILE": f.files.TrustedRoot,
			},
			wantExit: 1,
			want:     []string{"verify failed", "no trust root configured"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := runPodium(t, "", f.env(c.overrides), "verify", "--provider", "sigstore-keyless",
				"--content-hash", f.files.ContentHash, "--signature", f.envelope(t, c.envelope))
			if res.Exit != c.wantExit {
				t.Fatalf("exit = %d, want %d\nstderr: %s", res.Exit, c.wantExit, res.Stderr)
			}
			for _, want := range c.want {
				if !strings.Contains(res.Stderr, want) {
					t.Errorf("stderr %q does not contain %q", res.Stderr, want)
				}
			}
			if n := f.requests.Load(); n != 0 {
				t.Errorf("verify sent %d requests to the Sigstore endpoints, want 0", n)
			}
		})
	}
}

// Spec: §4.7.9, §6.2 — podium sign --provider sigstore-keyless with every
// endpoint set and PODIUM_SIGSTORE_OIDC_TOKEN empty refuses with
// "sigstore-keyless not configured" before any network call.
func TestPodiumSign_SigstoreKeylessWithoutOIDCTokenRefused(t *testing.T) {
	t.Parallel()
	f := newKeylessFixture(t)
	res := runPodium(t, "", f.env(nil), "sign", "--provider", "sigstore-keyless",
		"--content-hash", f.files.ContentHash)
	if res.Exit != 1 {
		t.Fatalf("exit = %d, want 1\nstdout: %s\nstderr: %s", res.Exit, res.Stdout, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "sigstore-keyless not configured") {
		t.Errorf("stderr %q does not contain %q", res.Stderr, "sigstore-keyless not configured")
	}
	if n := f.requests.Load(); n != 0 {
		t.Errorf("sign sent %d requests to the Sigstore endpoints, want 0", n)
	}
}

// keylessArtifactRegistry is a stub registry that serves one record whose
// content hash is the keyless fixture's, sealed and delivery-signed under a
// generated registry-managed key, or signed over another value when forge is
// set. It returns the URL and the base64 public key for
// PODIUM_SIGNATURE_VERIFY_KEY.
func keylessArtifactRegistry(t *testing.T, contentHash string, forge bool) (string, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := testharness.SealDelivery(testharness.NegotiateDelivery(r.Header, map[string]any{
			"id": "finance/pay", "type": "agent", "version": "1.0.0", "content_hash": contentHash,
			"frontmatter": "---\ntype: agent\nversion: 1.0.0\n---\n", "manifest_body": "body\n",
		}, "team"))
		signed := resp["delivery_hash"].(string)
		if forge {
			signed = "sha256:" + strings.Repeat("0", 64)
		}
		sig, err := (sign.RegistryManagedKey{PrivateKey: sign.PrivateKey(priv)}).Sign(r.Context(), signed)
		if err == nil {
			resp["delivery_signature"] = sig
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, base64.StdEncoding.EncodeToString(pub)
}

// Spec: §4.7.9 — podium verify <artifact> --provider sigstore-keyless
// --signature <bundle> verifies the bundle over the record's content hash
// under the Sigstore provider, and the delivery signature under the step 7
// policy with the registry-managed verification key set, so a valid bundle
// beside a valid delivery signature passes, a bundle of another identity
// fails, and a delivery signature that does not verify fails whatever the
// bundle. A failure names its code once.
func TestPodiumVerify_SigstoreKeylessArtifactForm(t *testing.T) {
	t.Parallel()
	f := newKeylessFixture(t)
	for _, c := range []struct {
		name     string
		envelope string
		forge    bool
		wantExit int
		want     string
	}{
		{"valid bundle", sigstoreharness.EnvelopeValid, false, 0, "verify ok"},
		{"bundle of another identity", sigstoreharness.EnvelopeForeignSAN, false, 1, "certificate identity mismatch"},
		{"delivery signature over another value", sigstoreharness.EnvelopeValid, true, 1, "the delivery signature does not verify"},
	} {
		t.Run(c.name, func(t *testing.T) {
			reg, key := keylessArtifactRegistry(t, f.files.ContentHash, c.forge)
			env := append(f.env(nil), "PODIUM_SIGNATURE_VERIFY_KEY="+key, "PODIUM_SIGN_KEY_PATH=")
			res := runPodium(t, "", env, "verify", "--registry", reg, "--provider", "sigstore-keyless",
				"--signature", f.envelope(t, c.envelope), "finance/pay")
			if res.Exit != c.wantExit || !strings.Contains(res.Stderr, c.want) {
				t.Errorf("exit=%d stdout=%s stderr=%s, want %d and %q", res.Exit, res.Stdout, res.Stderr, c.wantExit, c.want)
			}
			if c.wantExit != 0 && (strings.Contains(res.Stdout, "request binding: ok") || strings.Contains(res.Stderr, "verify ok")) {
				t.Errorf("a refused run reported success: stdout=%s stderr=%s", res.Stdout, res.Stderr)
			}
			if strings.Count(res.Stderr, "signature_invalid") > 1 {
				t.Errorf("stderr repeats the code: %s", res.Stderr)
			}
		})
	}
}
