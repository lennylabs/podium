package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/version"
)

// Spec: §4.7.9 — podium verify <artifact> --signature checks the envelope over
// the message a stored-row signature of each key covers: an ML-DSA-87 envelope
// over the record's content digest verifies, one over its content hash does
// not, and a provider without the stored-row check verifies over the content
// hash.
func TestVerifyEnvelope_FollowsTheKey(t *testing.T) {
	ctx := context.Background()
	seed, err := sign.GenerateKey(sign.AlgorithmMLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	rec := version.DeliveryRecord{ContentHash: "sha256:" + strings.Repeat("1", 64), ContentDigest: "sha384:" + strings.Repeat("2", 96)}
	signer := sign.RegistryManagedKey{PrivateKey: seed, Context: sign.ContextArtifact}
	verifier := sign.RegistryManagedKey{Trusted: []sign.PublicKey{seed.Public()}, Context: sign.ContextArtifact}
	overDigest, _ := signer.Sign(ctx, rec.ContentDigest)
	overHash, _ := signer.Sign(ctx, rec.ContentHash)
	if err := verifyEnvelope(ctx, verifier, rec, overDigest); err != nil {
		t.Errorf("envelope over the content digest = %v", err)
	}
	if err := verifyEnvelope(ctx, verifier, rec, overHash); !errors.Is(err, sign.ErrSignatureInvalid) {
		t.Errorf("envelope over the content hash = %v, want ErrSignatureInvalid", err)
	}
	if err := verifyEnvelope(ctx, sign.Noop{}, rec, overDigest); err == nil {
		t.Error("the noop provider accepted an envelope")
	}
}
