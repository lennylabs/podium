package webhook_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/layer/webhook"
)

// Spec: §7.3.1 — GitHub webhooks signed with HMAC-SHA256 verify under
// the matching secret.
// Matrix: §6.10 (ingest.webhook_invalid)
func TestGitHub_VerifiesValidSha256(t *testing.T) {
	t.Parallel()
	body := []byte(`{"ref":"refs/heads/main"}`)
	secret := "a-secret"
	sig, err := webhook.Sign("github", body, secret)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if err := (webhook.GitHub{}).Verify(body, sig, secret); err != nil {
		t.Errorf("Verify: %v", err)
	}
}

// Spec: §7.3.1 — wrong secret yields ErrInvalidSignature.
func TestGitHub_RejectsWrongSecret(t *testing.T) {
	t.Parallel()
	body := []byte(`{"ref":"refs/heads/main"}`)
	sig, _ := webhook.Sign("github", body, "right")
	err := (webhook.GitHub{}).Verify(body, sig, "wrong")
	if !errors.Is(err, webhook.ErrInvalidSignature) {
		t.Errorf("got %v, want ErrInvalidSignature", err)
	}
}

// Spec: §7.3.1 — body tampering invalidates the signature.
func TestGitHub_RejectsTamperedBody(t *testing.T) {
	t.Parallel()
	original := []byte(`{"ref":"refs/heads/main"}`)
	tampered := []byte(`{"ref":"refs/heads/evil"}`)
	sig, _ := webhook.Sign("github", original, "a-secret")
	err := (webhook.GitHub{}).Verify(tampered, sig, "a-secret")
	if !errors.Is(err, webhook.ErrInvalidSignature) {
		t.Errorf("got %v, want ErrInvalidSignature", err)
	}
}

// Spec: §7.3.1 (Inbound webhook refusals) — the github provider accepts only
// the sha256 signature, so a correct legacy sha1 signature is refused.
func TestGitHub_RefusesSha1(t *testing.T) {
	t.Parallel()
	body := []byte("hello")
	secret := "a-secret"
	sig := "sha1=" + computeHMACSHA1(body, secret)
	if err := (webhook.GitHub{}).Verify(body, sig, secret); err == nil {
		t.Error("Verify accepted a correct sha1 signature")
	}
}

// Spec: §7.3.1 — unsupported scheme rejected.
func TestGitHub_UnsupportedScheme(t *testing.T) {
	t.Parallel()
	err := (webhook.GitHub{}).Verify([]byte("body"), "md5=abcd", "secret")
	if !errors.Is(err, webhook.ErrUnsupportedScheme) {
		t.Errorf("got %v, want ErrUnsupportedScheme", err)
	}
}

// Spec: §7.3.1 — GitLab uses token equality.
func TestGitLab_TokenEquality(t *testing.T) {
	t.Parallel()
	if err := (webhook.GitLab{}).Verify(nil, "secret-token", "secret-token"); err != nil {
		t.Errorf("Verify: %v", err)
	}
	err := (webhook.GitLab{}).Verify(nil, "wrong", "secret-token")
	if !errors.Is(err, webhook.ErrInvalidSignature) {
		t.Errorf("got %v, want ErrInvalidSignature", err)
	}
}

// Spec: §7.3.1 — Bitbucket signs with HMAC-SHA256 and sends "sha256=<hex>".
func TestBitbucket_VerifiesValid(t *testing.T) {
	t.Parallel()
	body := []byte(`{"ref":"refs/heads/main"}`)
	secret := "a-secret"
	sig, _ := webhook.Sign("bitbucket", body, secret)
	if !strings.HasPrefix(sig, "sha256=") {
		t.Errorf("Sign(bitbucket) = %q, want the sha256= form Bitbucket sends", sig)
	}
	if err := (webhook.Bitbucket{}).Verify(body, sig, secret); err != nil {
		t.Errorf("Verify: %v", err)
	}
}

// Spec: §7.3.1 — a delivery signed in the format Bitbucket Cloud sends in
// X-Hub-Signature verifies. The vector is the one Bitbucket's webhook
// documentation publishes, so the check does not round-trip through Sign.
func TestBitbucket_VerifiesDocumentedSignature(t *testing.T) {
	t.Parallel()
	const (
		secret = "It's a Secret to Everybody"
		header = "sha256=a4771c39fbe90f317c7824e83ddef3caae9cb3d976c214ace1f2937e133263c9"
	)
	body := []byte("Hello World!")
	if err := (webhook.Bitbucket{}).Verify(body, header, secret); err != nil {
		t.Errorf("Verify(documented Bitbucket signature): %v", err)
	}
	if err := (webhook.Bitbucket{}).Verify([]byte("Hello World?"), header, secret); !errors.Is(err, webhook.ErrInvalidSignature) {
		t.Errorf("Verify(tampered body) = %v, want ErrInvalidSignature", err)
	}
}

// Spec: §7.3.1 (Inbound webhook refusals) — the bitbucket provider checks
// HMAC-SHA256 alone, so a signature with no method or with another method is
// refused as an unsupported scheme, even when its digest is correct.
func TestBitbucket_RefusesOtherSchemes(t *testing.T) {
	t.Parallel()
	body := []byte("Hello World!")
	const secret = "It's a Secret to Everybody"
	const digest = "a4771c39fbe90f317c7824e83ddef3caae9cb3d976c214ace1f2937e133263c9"
	for _, sig := range []string{
		digest,
		"sha1=" + computeHMACSHA1(body, secret),
		"sha512=" + digest,
		"SHA256=" + digest,
	} {
		if err := (webhook.Bitbucket{}).Verify(body, sig, secret); !errors.Is(err, webhook.ErrUnsupportedScheme) {
			t.Errorf("Verify(%q) = %v, want ErrUnsupportedScheme", sig, err)
		}
	}
}

// computeHMACSHA1 is a tiny test helper; the production code only
// signs with sha256.
func computeHMACSHA1(body []byte, secret string) string {
	// Local replication of HMAC-SHA1 so the test does not depend on
	// the production code's private functions.
	mac := hmacSHA1(secret, body)
	return mac
}
