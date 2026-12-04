// Package webhook implements the webhook signature verification half
// of §7.3.1 ingest. The registry receives webhook deliveries from
// configured Git providers (GitHub, GitLab, Bitbucket via the
// GitProvider SPI) and verifies HMAC signatures before fetching the
// referenced commit. Failed verifications log ingest.webhook_invalid
// and never reach the content store.
package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"strings"
)

// Errors returned by Verify functions.
var (
	// ErrInvalidSignature signals the signature does not match
	// HMAC(body, secret). Maps to ingest.webhook_invalid in §6.10.
	ErrInvalidSignature = errors.New("webhook: invalid_signature")
	// ErrUnsupportedScheme signals an unrecognized signature scheme
	// (e.g., a header missing the expected `sha256=` prefix).
	ErrUnsupportedScheme = errors.New("webhook: unsupported_signature_scheme")
)

// Provider is the interface every Git provider's webhook verifier
// satisfies. Built-ins cover GitHub; GitLab and Bitbucket plug in
// through the same SPI.
type Provider interface {
	// ID returns the provider identifier (e.g., "github").
	ID() string
	// Verify checks that signature is the HMAC of body under secret.
	Verify(body []byte, signature, secret string) error
}

// ConstantWork is implemented by a Provider whose Verify computes exactly one
// HMAC-SHA256 over the whole body on every call, whatever the signature and
// the secret hold, and no other hash of the body. The algorithm is part of the
// contract: the registry's own placeholder hashes are HMAC-SHA256, so a check
// that used another algorithm would take a different time. The registry relies on it to give every inbound delivery the
// same hashing cost (§7.3.1 Inbound webhook refusals): a provider that does not
// declare it is followed by a hash of the registry's own.
type ConstantWork interface {
	ConstantWork()
}

// newBodyMAC builds the keyed hash every built-in provider computes over a
// body. A test swaps it to count the hashes.
var newBodyMAC = func(h func() hash.Hash, key []byte) hash.Hash { return hmac.New(h, key) }

// bodyMAC returns the keyed hash h of body under key.
func bodyMAC(body, key []byte, h func() hash.Hash) []byte {
	m := newBodyMAC(h, key)
	_, _ = m.Write(body)
	return m.Sum(nil)
}

// equalHex reports whether expectedHex decodes to sum, in constant time.
func equalHex(sum []byte, expectedHex string) bool {
	got, err := hex.DecodeString(expectedHex)
	return err == nil && hmac.Equal(sum, got)
}

// verifySHA256 checks a "sha256=<hex>" signature, the form GitHub and
// Bitbucket Cloud both send, against HMAC-SHA256(body, secret) in constant
// time. Any other method, or a value with no method, is ErrUnsupportedScheme.
// The body is hashed before any check, so every call computes exactly one
// HMAC-SHA256 whatever the signature and the secret hold (§7.3.1 Inbound
// webhook refusals).
func verifySHA256(body []byte, signature, secret string) error {
	scheme, digest, split := strings.Cut(signature, "=")
	sum := bodyMAC(body, []byte(secret), sha256.New)
	if signature == "" || secret == "" {
		return ErrInvalidSignature
	}
	if !split || scheme != "sha256" {
		return ErrUnsupportedScheme
	}
	if !equalHex(sum, digest) {
		return ErrInvalidSignature
	}
	return nil
}

// GitHub verifies GitHub-style webhook signatures. The signature is
// passed in the X-Hub-Signature-256 header in the form "sha256=<hex>".
// The legacy X-Hub-Signature "sha1=<hex>" form is not accepted.
type GitHub struct{}

// ID returns "github".
func (GitHub) ID() string { return "github" }

// ConstantWork declares that Verify hashes the body exactly once.
func (GitHub) ConstantWork() {}

// Verify expects signature in the form "sha256=<hex>", which GitHub sends
// in X-Hub-Signature-256 on every delivery. The legacy "sha1=<hex>" form is
// refused as an unsupported scheme, so the check always hashes with
// HMAC-SHA256, as the registry's placeholder hashes do (§7.3.1 Inbound
// webhook refusals). The body is hashed once before any check, so a missing
// secret or a malformed signature costs the same hashing as a wrong one.
func (GitHub) Verify(body []byte, signature, secret string) error {
	return verifySHA256(body, signature, secret)
}

// GitLab verifies GitLab webhook signatures. GitLab uses a shared
// secret token sent in the X-Gitlab-Token header — equality is the
// validation, not HMAC. The Verify function still takes a body
// argument for interface symmetry; it is unused.
type GitLab struct{}

// ID returns "gitlab".
func (GitLab) ID() string { return "gitlab" }

// ConstantWork declares that Verify hashes the body exactly once.
func (GitLab) ConstantWork() {}

// Verify compares signature to secret in constant time. It also hashes the
// body once and discards the result, so a GitLab layer's check costs the same
// hashing as an HMAC provider's (§7.3.1 Inbound webhook refusals).
func (GitLab) Verify(body []byte, signature, secret string) error {
	_ = bodyMAC(body, []byte(secret), sha256.New)
	if signature == "" || secret == "" {
		return ErrInvalidSignature
	}
	if !hmac.Equal([]byte(signature), []byte(secret)) {
		return ErrInvalidSignature
	}
	return nil
}

// Bitbucket verifies Bitbucket webhook signatures. Bitbucket Cloud, Server,
// and Data Center sign the raw body with HMAC-SHA256 under the webhook secret
// and send the result in the X-Hub-Signature header as "sha256=<hex>", the
// WebSub method=signature form. Server and Data Center let an operator pick
// another HMAC algorithm, whose method this provider refuses.
type Bitbucket struct{}

// ID returns "bitbucket".
func (Bitbucket) ID() string { return "bitbucket" }

// ConstantWork declares that Verify hashes the body exactly once.
func (Bitbucket) ConstantWork() {}

// Verify expects signature in the form "sha256=<hex>". Bitbucket documents
// the method as one that can change, so a value with another method, or with
// none, is refused as an unsupported scheme rather than checked under a hash
// the registry does not compute (§7.3.1 Inbound webhook refusals). The body is
// hashed once before any check, so a missing secret or a malformed signature
// costs the same hashing as a wrong one.
func (Bitbucket) Verify(body []byte, signature, secret string) error {
	return verifySHA256(body, signature, secret)
}

// Sign produces a signature for body under secret using the named
// provider. Used by tests to round-trip and by integrators that mint
// outbound webhooks.
func Sign(providerID string, body []byte, secret string) (string, error) {
	switch providerID {
	case "github", "bitbucket":
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write(body)
		return "sha256=" + hex.EncodeToString(mac.Sum(nil)), nil
	case "gitlab":
		return secret, nil
	}
	return "", ErrUnsupportedScheme
}
