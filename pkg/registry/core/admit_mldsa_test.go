package core_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/lennylabs/podium/pkg/objectstore"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
	"github.com/lennylabs/podium/pkg/version"
)

// mldsaRow is a sealed row with one inline resource and one object-held
// resource, left unsigned, and the content digest of its bytes.
func (f *admFixture) mldsaRow(t *testing.T, id string) (store.ManifestRecord, string) {
	t.Helper()
	big := bytes.Repeat([]byte("m"), objectstore.InlineCutoff+16)
	small := []byte("small inline bytes")
	rec := storetest.Seal(t, store.ManifestRecord{
		TenantID: admTenant, ArtifactID: id, Version: "1.0.0", Layer: "l",
		Type: "agent", Frontmatter: admManifest("1.0.0", "sensitivity: medium\n"),
		Resources: []store.ResourceRef{
			{Path: "a.txt", Inline: small},
			{Path: "big.bin", ContentHash: f.object(t, big)},
		},
	}, f.objects, nil)
	_, digest := version.CanonicalDigests(rec.Frontmatter, rec.SkillRaw, map[string][]byte{"a.txt": small, "big.bin": big})
	return rec, digest
}

// Spec: §13.4 — stored-row admission, check (2); §4.7.9 — an ML-DSA-87
// stored-row signature covers the content digest of the bytes check (1) read.
// A row signed so is admitted under a registry whose verify: line holds the
// ML-DSA-87 key; an ML-DSA-87 signature over the content hash, and one over
// the digest of bytes that were changed afterwards, are refused as invalid.
func TestAdmit_MLDSA87StoredRowsFollowTheKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ml, err := sign.GenerateKey(sign.AlgorithmMLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	mlSigner := sign.RegistryManagedKey{PrivateKey: ml, Context: sign.ContextArtifact}
	envelope := func(value string) string {
		env, err := mlSigner.Sign(ctx, value)
		if err != nil {
			t.Fatal(err)
		}
		return env
	}
	registryKey := func(f *admFixture) sign.RegistryManagedKey {
		k := f.key
		k.Trusted = []sign.PublicKey{ml.Public()}
		k.Context = sign.ContextArtifact
		return k
	}

	t.Run("over the content digest", func(t *testing.T) {
		t.Parallel()
		f := newAdmFixture(t)
		rec, digest := f.mldsaRow(t, "ops/ml")
		rec.Signature = envelope(digest)
		f.put(t, rec)
		res, err := admLoad(f.registry(registryKey(f)), "ops/ml")
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		if res.ContentDigest != digest {
			t.Errorf("served content digest = %s, want %s", res.ContentDigest, digest)
		}
	})

	t.Run("over the content hash", func(t *testing.T) {
		t.Parallel()
		f := newAdmFixture(t)
		rec, _ := f.mldsaRow(t, "ops/ml")
		rec.Signature = envelope(rec.ContentHash)
		f.put(t, rec)
		_, err := admLoad(f.registry(registryKey(f)), "ops/ml")
		wantRefused(t, err, core.ErrStoredSignatureInvalid, "ops/ml")
	})

	t.Run("bytes changed after signing", func(t *testing.T) {
		t.Parallel()
		f := newAdmFixture(t)
		rec, digest := f.mldsaRow(t, "ops/ml")
		sig := envelope(digest)
		rec.Frontmatter = admManifest("1.0.0", "sensitivity: low\n")
		rec = storetest.Seal(t, rec, f.objects, nil)
		rec.Signature = sig
		f.put(t, rec)
		_, err := admLoad(f.registry(registryKey(f)), "ops/ml")
		wantRefused(t, err, core.ErrStoredSignatureInvalid, "ops/ml")
	})

	// A signer without the stored-row check verifies over the content hash
	// through the §9.1 interface; the noop provider refuses every envelope.
	t.Run("a provider without the stored-row check", func(t *testing.T) {
		t.Parallel()
		f := newAdmFixture(t)
		f.put(t, f.admRow(t, "ops/ed"))
		_, err := admLoad(f.registry(sign.Noop{}), "ops/ed")
		wantRefused(t, err, core.ErrStoredSignatureInvalid, "ops/ed")
	})

	t.Run("an Ed25519 row beside it is still admitted", func(t *testing.T) {
		t.Parallel()
		f := newAdmFixture(t)
		f.put(t, f.admRow(t, "ops/ed"))
		if _, err := admLoad(f.registry(registryKey(f)), "ops/ed"); err != nil {
			t.Fatalf("load: %v", err)
		}
	})
}
