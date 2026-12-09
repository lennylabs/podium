package sign_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/version"
)

// deliveryFixture returns a record, its delivery hash, and a registry-managed
// key whose envelope over that hash verifies.
func deliveryFixture(t *testing.T) (version.DeliveryRecord, string, sign.RegistryManagedKey, string) {
	t.Helper()
	rec := version.DeliveryRecord{
		ID: "team/a", Version: "1.0.0", Type: "skill", ContentHash: "sha256:00",
		ArtifactRevision: "2025-01-01T00:00:00.000000Z", SkillRaw: "---\nname: a\n---\nbody\n",
		ManifestBody: "body\n", Resources: map[string]string{"r.txt": version.ResourceDigest([]byte("r"))},
	}
	hash := version.DeliveryHash(rec)
	_, privs := genKeys(t, 1)
	key := sign.RegistryManagedKey{PrivateKey: sign.PrivateKey(privs[0])}
	sig, err := key.Sign(context.Background(), hash)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	return rec, hash, key, sig
}

// Spec: §4.7.10, §6.6 step 2 — the shared check refuses a missing or
// differing delivery hash under every policy before it reads the signature,
// then maps a missing required signature to materialize.signature_missing and
// any other signature failure to materialize.signature_invalid.
func TestDeliveryCheck_Verify(t *testing.T) {
	t.Parallel()
	rec, hash, key, sig := deliveryFixture(t)
	_, other := genKeys(t, 1)
	wrongSig, err := sign.RegistryManagedKey{PrivateKey: sign.PrivateKey(other[0])}.Sign(context.Background(), hash)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	tampered := rec
	tampered.ManifestBody = "altered\n"
	cases := []struct {
		name     string
		check    sign.DeliveryCheck
		rec      version.DeliveryRecord
		hash     string
		sig      string
		wantCode string
	}{
		{"verified", sign.DeliveryCheck{Policy: sign.PolicyAlways, Verifier: key}, rec, hash, sig, ""},
		{"never skips signature", sign.DeliveryCheck{Policy: sign.PolicyNever}, rec, hash, "", ""},
		{"missing hash under never", sign.DeliveryCheck{Policy: sign.PolicyNever}, rec, "", "", "materialize.content_hash_mismatch: the response carries no delivery_hash"},
		{"tampered under never", sign.DeliveryCheck{Policy: sign.PolicyNever}, tampered, hash, sig, "materialize.content_hash_mismatch: recomputed delivery hash"},
		{"uppercase hash", sign.DeliveryCheck{Policy: sign.PolicyNever}, rec, strings.ToUpper(hash), "", "materialize.content_hash_mismatch: recomputed delivery hash"},
		{"missing signature", sign.DeliveryCheck{Policy: sign.PolicyAlways, Verifier: key}, rec, hash, "", "materialize.signature_missing: "},
		{"wrong key", sign.DeliveryCheck{Policy: sign.PolicyAlways, Verifier: key}, rec, hash, wrongSig, "materialize.signature_invalid: "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.check.Verify(context.Background(), tc.rec, tc.hash, tc.sig)
			if tc.wantCode == "" {
				if err != nil {
					t.Fatalf("Verify: %v", err)
				}
				return
			}
			if err == nil || !strings.HasPrefix(err.Error(), tc.wantCode) {
				t.Fatalf("Verify = %v, want prefix %q", err, tc.wantCode)
			}
		})
	}
}

// Spec: §4.7.10 — the signature failure keeps its sentinel in the chain so a
// caller can branch on it with errors.Is.
func TestDeliveryCheck_VerifyWrapsSignatureSentinels(t *testing.T) {
	t.Parallel()
	rec, hash, key, _ := deliveryFixture(t)
	check := sign.DeliveryCheck{Policy: sign.PolicyAlways, Verifier: key}
	if err := check.Verify(context.Background(), rec, hash, ""); !errors.Is(err, sign.ErrSignatureMissing) {
		t.Fatalf("missing signature = %v, want ErrSignatureMissing", err)
	}
	if err := check.Verify(context.Background(), rec, hash, "{}"); !errors.Is(err, sign.ErrSignatureInvalid) {
		t.Fatalf("malformed envelope = %v, want ErrSignatureInvalid", err)
	}
}

// Spec: §4.7.10 — a large resource enters the record under its link
// content_hash, so a record built from a differing link hash fails the
// delivery hash comparison.
func TestDeliveryCheck_VerifyFramesLargeResourceLink(t *testing.T) {
	t.Parallel()
	inline := map[string][]byte{"r.txt": []byte("r")}
	linkHash := version.ResourceDigest([]byte("large body"))
	rec, _, key, _ := deliveryFixture(t)
	rec.Resources = version.ResourceHashes(inline, map[string]string{"big.bin": linkHash})
	hash := version.DeliveryHash(rec)
	sig, err := key.Sign(context.Background(), hash)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	check := sign.DeliveryCheck{Policy: sign.PolicyAlways, Verifier: key}
	if err := check.Verify(context.Background(), rec, hash, sig); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	altered := rec
	altered.Resources = version.ResourceHashes(inline, map[string]string{"big.bin": version.ResourceDigest([]byte("other"))})
	err = check.Verify(context.Background(), altered, hash, sig)
	if err == nil || !strings.HasPrefix(err.Error(), "materialize.content_hash_mismatch: ") {
		t.Fatalf("Verify = %v, want materialize.content_hash_mismatch", err)
	}
}

// Spec: §4.7.10 — under always the delivery hash comparison runs before the
// signature check, so a tampered record carrying a wrong-key signature reports
// materialize.content_hash_mismatch rather than materialize.signature_invalid.
func TestDeliveryCheck_VerifyHashBeforeSignatureUnderAlways(t *testing.T) {
	t.Parallel()
	rec, hash, key, _ := deliveryFixture(t)
	_, other := genKeys(t, 1)
	wrongSig, err := sign.RegistryManagedKey{PrivateKey: sign.PrivateKey(other[0])}.Sign(context.Background(), hash)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	rec.ManifestBody = "altered\n"
	check := sign.DeliveryCheck{Policy: sign.PolicyAlways, Verifier: key}
	err = check.Verify(context.Background(), rec, hash, wrongSig)
	if err == nil || !strings.HasPrefix(err.Error(), "materialize.content_hash_mismatch: ") {
		t.Fatalf("Verify = %v, want materialize.content_hash_mismatch", err)
	}
}

// v34Fixture returns a version 3 record signed by an Ed25519 key and the same
// record as version 4 signed by an ML-DSA-87 key under the delivery context,
// with both keys.
func v34Fixture(t *testing.T) (v3, v4 version.DeliveryRecord, sig3, sig4 string, ed, ml sign.PrivateKey) {
	t.Helper()
	ed, ml = genEd25519(t), genMLDSA(t)
	v3 = version.DeliveryRecord{
		RecordVersion: version.DeliveryRecordV3, ID: "team/a", Layer: "team", Version: "1.0.0", Type: "skill",
		ContentHash: "sha256:00", ContentDigest: "sha384:00", ArtifactRevision: "2025-01-01T00:00:00.000000Z",
		SkillRaw: "---\nname: a\n---\nbody\n", ManifestBody: "body\n",
	}
	v4 = v3
	v4.RecordVersion = version.DeliveryRecordV4
	var err error
	if sig3, err = (sign.RegistryManagedKey{PrivateKey: ed, Context: sign.ContextDelivery}).Sign(context.Background(), version.DeliveryHash(v3)); err != nil {
		t.Fatal(err)
	}
	if sig4, err = (sign.RegistryManagedKey{PrivateKey: ml, Context: sign.ContextDelivery}).Sign(context.Background(), version.DeliveryHash(v4)); err != nil {
		t.Fatal(err)
	}
	return v3, v4, sig3, sig4, ed, ml
}

// Spec: §4.7.10 (Delivery signature envelope, Record version changes) — a
// version 4 delivery signature verifies only under the ML-DSA-87 keys of the
// set and a version 3 signature only under its Ed25519 keys, and a consumer
// whose set holds no key of the record's algorithm refuses it with
// materialize.signature_invalid; a version 3 record whose envelope carries an
// ML-DSA-87 signature over the same hash, and a version 4 record whose
// envelope carries an Ed25519 signature over the same hash, are refused as
// well under a set that holds both algorithms.
func TestDeliveryCheck_VerifyByRecordVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	v3, v4, sig3, sig4, ed, ml := v34Fixture(t)
	both := sign.RegistryManagedKey{Trusted: []sign.PublicKey{ed.Public(), ml.Public()}, Context: sign.ContextDelivery}
	edOnly := sign.RegistryManagedKey{Trusted: []sign.PublicKey{ed.Public()}, Context: sign.ContextDelivery}
	mlOnly := sign.RegistryManagedKey{Trusted: []sign.PublicKey{ml.Public()}, Context: sign.ContextDelivery}
	// An ML-DSA-87 signature over the version 3 hash, which the ML-DSA-87 key
	// of the set would verify were the version 3 envelope not Ed25519-only.
	mlOverV3, err := (sign.RegistryManagedKey{PrivateKey: ml, Context: sign.ContextDelivery}).Sign(ctx, version.DeliveryHash(v3))
	if err != nil {
		t.Fatal(err)
	}
	// An Ed25519 signature over the version 4 hash, which the Ed25519 key of
	// the set would verify were the version 4 envelope not ML-DSA-87-only.
	edOverV4, err := (sign.RegistryManagedKey{PrivateKey: ed, Context: sign.ContextDelivery}).Sign(ctx, version.DeliveryHash(v4))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		verifier sign.Provider
		rec      version.DeliveryRecord
		sig      string
		wantErr  string
	}{
		{"version 3 under both keys", both, v3, sig3, ""},
		{"version 4 under both keys", both, v4, sig4, ""},
		{"version 4 through a pointer", &both, v4, sig4, ""},
		{"version 4 under the Ed25519 key alone", edOnly, v4, sig4, "holds no ml-dsa-87 key"},
		{"version 3 under the ML-DSA-87 key alone", mlOnly, v3, sig3, "holds no ed25519 key"},
		{"version 3 with an ML-DSA-87 envelope", both, v3, mlOverV3, "does not verify"},
		{"version 4 with an Ed25519 envelope", both, v4, edOverV4, "does not verify"},
		{"version 4 with an Ed25519 envelope through a pointer", &both, v4, edOverV4, "does not verify"},
	}
	for _, tc := range cases {
		err := sign.DeliveryCheck{Policy: sign.PolicyAlways, Verifier: tc.verifier}.Verify(ctx, tc.rec, version.DeliveryHash(tc.rec), tc.sig)
		if tc.wantErr == "" {
			if err != nil {
				t.Errorf("%s: %v", tc.name, err)
			}
			continue
		}
		if err == nil || !strings.HasPrefix(err.Error(), "materialize.signature_invalid: ") || !strings.Contains(err.Error(), tc.wantErr) || !errors.Is(err, sign.ErrSignatureInvalid) {
			t.Errorf("%s: err = %v, want materialize.signature_invalid naming %q", tc.name, err, tc.wantErr)
		}
	}
	// Spec: §4.7.9 — a missing signature under always stays signature_missing,
	// and never verifies nothing, whatever key the set holds.
	if err := (sign.DeliveryCheck{Policy: sign.PolicyAlways, Verifier: edOnly}).Verify(ctx, v4, version.DeliveryHash(v4), ""); err == nil || !strings.HasPrefix(err.Error(), "materialize.signature_missing: ") {
		t.Errorf("missing version 4 signature = %v", err)
	}
	if err := (sign.DeliveryCheck{Policy: sign.PolicyNever, Verifier: edOnly}).Verify(ctx, v4, version.DeliveryHash(v4), sig4); err != nil {
		t.Errorf("never = %v", err)
	}
	if got := sign.DeliveryAlgorithm(version.DeliveryRecordV2); got != sign.AlgorithmEd25519 {
		t.Errorf("DeliveryAlgorithm(2) = %q", got)
	}
	// A provider other than the registry-managed key keeps its own answer.
	if err := (sign.DeliveryCheck{Policy: sign.PolicyAlways, Verifier: sign.Noop{}}).Verify(ctx, v4, version.DeliveryHash(v4), sig4); err == nil || !strings.Contains(err.Error(), "noop provider does not verify") {
		t.Errorf("noop verifier = %v", err)
	}
}

// Spec: §4.7.9, §13.12 (Evaluation) — under cnsa2 a consumer whose policy
// verifies refuses a version 3 record with materialize.crypto_profile_violation
// and the signing surface, accepts a version 4 record, and refuses nothing
// under never.
func TestDeliveryCheck_RequireVersion4(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	v3, v4, sig3, sig4, ed, ml := v34Fixture(t)
	both := sign.RegistryManagedKey{Trusted: []sign.PublicKey{ed.Public(), ml.Public()}, Context: sign.ContextDelivery}
	check := sign.DeliveryCheck{Policy: sign.PolicyAlways, Verifier: both, RequireVersion4: true}
	err := check.Verify(ctx, v3, version.DeliveryHash(v3), sig3)
	if surface, ok := cryptoprofile.UseSurface(err); !ok || surface != cryptoprofile.Signing || !strings.Contains(err.Error(), "delivery record version 3") {
		t.Errorf("version 3 = %v, want a signing refusal", err)
	}
	if err := check.Verify(ctx, v4, version.DeliveryHash(v4), sig4); err != nil {
		t.Errorf("version 4 = %v", err)
	}
	never := sign.DeliveryCheck{Policy: sign.PolicyNever, RequireVersion4: true}
	if err := never.Verify(ctx, v3, version.DeliveryHash(v3), ""); err != nil {
		t.Errorf("never = %v", err)
	}
	// The hash comparison runs first: a tampered version 3 record is a hash
	// mismatch rather than a profile refusal.
	tampered := v3
	tampered.ManifestBody = "altered\n"
	if err := check.Verify(ctx, tampered, version.DeliveryHash(v3), sig3); err == nil || !strings.HasPrefix(err.Error(), "materialize.content_hash_mismatch") {
		t.Errorf("tampered version 3 = %v", err)
	}
}
