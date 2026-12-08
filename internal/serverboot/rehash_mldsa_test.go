package serverboot

import (
	"context"
	"testing"

	"github.com/lennylabs/podium/pkg/objectstore"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/version"
)

// mldsaRotation returns an Ed25519 signing key whose verification key set
// also holds an ML-DSA-87 key, and a signer for that ML-DSA-87 key.
func mldsaRotation(t *testing.T) (current, ml sign.RegistryManagedKey) {
	t.Helper()
	seed, err := sign.GenerateKey(sign.AlgorithmMLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	ml = sign.RegistryManagedKey{PrivateKey: seed, PublicKey: seed.Public(), Context: sign.ContextArtifact}
	current = testSigner(t)
	current.Trusted = []sign.PublicKey{seed.Public()}
	current.Context = sign.ContextArtifact
	return current, ml
}

// Spec: §13.4, §4.7.9 — the planner checks an ML-DSA-87 stored-row envelope
// over the content digest once the row's bytes are read: a row so signed
// counts under the ML-DSA-87 key and is re-signed, and the per-key count
// stays with that key when the write loses its compare-and-swap.
func TestRehashStoredHashes_VerifiesAnMLDSA87RowOverItsDigest(t *testing.T) {
	current, ml := mldsaRotation(t)
	backing := store.NewMemory()
	s := rowSeed{tenant: "acme", id: "alpha", version: "1.0.0", framed: true, signWith: ml, signDigest: true,
		resource: &seedResource{path: "notes.md", body: []byte("external notes"), external: true}}
	objs := objectstore.NewMemory()
	seedRow(t, backing, objs, s)
	wrapper := &countingStore{Store: backing, rehashErr: store.ErrImmutableViolation}
	d := deps(wrapper, objs)
	d.Signer = current

	counts, held, err := rehashStoredHashes(context.Background(), d, true)
	if err != nil {
		t.Fatalf("rehashStoredHashes: %v", err)
	}
	if held || counts.signatureUnverified != 0 || counts.conflicts != 1 {
		t.Errorf("held = %v, signature_unverified = %d, conflicts = %d; want false, 0, 1", held, counts.signatureUnverified, counts.conflicts)
	}
	if n := counts.stillSigned[ml.CurrentKeyID()]; n != 1 {
		t.Errorf("still signed under the ML-DSA-87 key = %d, want 1", n)
	}

	d.Store = backing
	if counts, _, err = rehashStoredHashes(context.Background(), d, false); err != nil || counts.rewritten != 1 {
		t.Fatalf("second pass = rewritten %d, %v; want the row re-signed", counts.rewritten, err)
	}
	rec := readRow(t, backing, s)
	if id, err := current.VerifiedStoredKeyID(context.Background(), rec.ContentHash, "", rec.Signature); err != nil || id != current.CurrentKeyID() {
		t.Errorf("re-signed row verified by %q (%v), want the signing key", id, err)
	}
}

// Spec: §13.4, §4.7.9 — an ML-DSA-87 envelope over the content hash, the
// weaker digest, verifies under no key and the row is left as it is; a row
// whose body cannot be read counts under no ML-DSA-87 key.
func TestRehashStoredHashes_MLDSA87RowsTheKeyDoesNotCover(t *testing.T) {
	current, ml := mldsaRotation(t)
	st := store.NewMemory()
	overHash := rowSeed{tenant: "acme", id: "alpha", version: "1.0.0", framed: true, signWith: ml}
	unread := rowSeed{tenant: "acme", id: "beta", version: "1.0.0", framed: true, signWith: ml, signDigest: true,
		resource: &seedResource{path: "notes.md", body: []byte("withheld"), external: true, withhold: true}}
	objs := objectstore.NewMemory()
	seedRow(t, st, objs, overHash)
	seedRow(t, st, objs, unread)
	d := deps(st, objs)
	d.Signer = current

	counts, _, err := rehashStoredHashes(context.Background(), d, false)
	if err != nil {
		t.Fatalf("rehashStoredHashes: %v", err)
	}
	// With no read returning a body, the wrong-root guard reports the absent
	// object as unavailable rather than missing; either way it is unread.
	if unread := counts.bodyMissing + counts.bodyUnavailable; counts.signatureUnverified != 1 || unread != 1 || counts.rewritten != 0 {
		t.Errorf("signature_unverified = %d, unread bodies = %d, rewritten = %d; want 1, 1, 0", counts.signatureUnverified, unread, counts.rewritten)
	}
	if n := counts.stillSigned[ml.CurrentKeyID()]; n != 0 {
		t.Errorf("still signed under the ML-DSA-87 key = %d, want 0", n)
	}
}

// Spec: §13.4, §4.7.9 — under an ML-DSA-87 signing key the rewrite signs each
// row it re-signs over the content digest of the stored bytes, under the
// artifact context: a row signed under the retired Ed25519 key is re-signed
// with an envelope that the ML-DSA-87 key verifies over the digest and no key
// verifies over the content hash.
func TestRehashStoredHashes_MLDSA87KeySignsTheDigest(t *testing.T) {
	ed := testSigner(t)
	seed, err := sign.GenerateKey(sign.AlgorithmMLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	current := sign.RegistryManagedKey{PrivateKey: seed, Trusted: []sign.PublicKey{ed.PrivateKey.Public()}, Context: sign.ContextArtifact}
	st := store.NewMemory()
	s := rowSeed{tenant: "acme", id: "alpha", version: "1.0.0", framed: true, signWith: ed}
	objs := objectstore.NewMemory()
	seedRow(t, st, objs, s)
	d := deps(st, objs)
	d.Signer = current
	counts, _, err := rehashStoredHashes(context.Background(), d, false)
	if err != nil || counts.rewritten != 1 {
		t.Fatalf("rehashStoredHashes = rewritten %d, %v; want the row re-signed", counts.rewritten, err)
	}
	rec := readRow(t, st, s)
	_, digest := version.CanonicalDigests(rec.Frontmatter, rec.SkillRaw, nil)
	verifier := sign.RegistryManagedKey{Trusted: []sign.PublicKey{seed.Public()}, Context: sign.ContextArtifact}
	if id, err := verifier.VerifiedStoredKeyID(context.Background(), rec.ContentHash, digest, rec.Signature); err != nil || id != seed.Public().KeyID() {
		t.Errorf("re-signed row verified by %q (%v), want the ML-DSA-87 key over the content digest", id, err)
	}
	if err := verifier.Verify(context.Background(), rec.ContentHash, rec.Signature); err == nil {
		t.Error("the ML-DSA-87 envelope covers the content hash")
	}
}
