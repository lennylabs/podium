package sign_test

import (
	"bytes"
	"context"
	"crypto/mldsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/sign"
)

// genMLDSA returns a fresh ML-DSA-87 private key in the registry-managed
// carrier form, the 32-byte seed.
func genMLDSA(t *testing.T) sign.PrivateKey {
	t.Helper()
	k, err := sign.GenerateKey(sign.AlgorithmMLDSA87)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	return k
}

// genEd25519 returns a fresh Ed25519 private key.
func genEd25519(t *testing.T) sign.PrivateKey {
	t.Helper()
	k, err := sign.GenerateKey(sign.AlgorithmEd25519)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	return k
}

// digests returns a sha256: and a sha384: value over one input, the pair a
// stored row carries as content_hash and content_digest.
func digests(input string) (string, string) {
	h256 := sha256.Sum256([]byte(input))
	h384 := sha512.Sum384([]byte(input))
	return "sha256:" + hex.EncodeToString(h256[:]), "sha384:" + hex.EncodeToString(h384[:])
}

// rawMLDSAEnvelope signs the decoded digest of value with seed under context
// directly through crypto/mldsa, independent of the provider under test.
func rawMLDSAEnvelope(t *testing.T, seed sign.PrivateKey, context, value string) string {
	t.Helper()
	priv, err := mldsa.NewPrivateKey(mldsa.MLDSA87(), seed)
	if err != nil {
		t.Fatal(err)
	}
	_, digits, _ := strings.Cut(value, ":")
	msg, err := hex.DecodeString(digits)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := priv.Sign(nil, msg, &mldsa.Options{Context: context})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]string{"key_id": seed.Public().KeyID(), "signature": base64.StdEncoding.EncodeToString(sig)})
	return string(b)
}

// Spec: §4.7.9 (Key formats) — the algorithm comes from the decoded length:
// 32 bytes is an Ed25519 public key, 2592 bytes an ML-DSA-87 public key, 64
// bytes an Ed25519 private key, and 32 bytes an ML-DSA-87 seed. Every other
// length is refused, and the message names both admitted lengths.
func TestKeyFormats_AlgorithmFromLength(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		n    int
		want sign.Algorithm
	}{{32, sign.AlgorithmEd25519}, {2592, sign.AlgorithmMLDSA87}} {
		k, err := sign.ParsePublicKey(make([]byte, c.n))
		if err != nil || k.Algorithm() != c.want {
			t.Errorf("ParsePublicKey(%d bytes) = %v, %v; want %s", c.n, k.Algorithm(), err, c.want)
		}
	}
	for _, c := range []struct {
		n    int
		want sign.Algorithm
	}{{64, sign.AlgorithmEd25519}, {32, sign.AlgorithmMLDSA87}} {
		k, err := sign.ParsePrivateKey(make([]byte, c.n))
		if err != nil || k.Algorithm() != c.want {
			t.Errorf("ParsePrivateKey(%d bytes) = %v, %v; want %s", c.n, k.Algorithm(), err, c.want)
		}
	}
	for _, n := range []int{0, 31, 33, 64, 1952, 2591, 2593} {
		_, err := sign.ParsePublicKey(make([]byte, n))
		if err == nil || !strings.Contains(err.Error(), "want 32 (Ed25519) or 2592 (ML-DSA-87)") {
			t.Errorf("ParsePublicKey(%d bytes) = %v, want a refusal naming both lengths", n, err)
		}
	}
	for _, n := range []int{0, 31, 33, 63, 65, 2592} {
		_, err := sign.ParsePrivateKey(make([]byte, n))
		if err == nil || !strings.Contains(err.Error(), "want 64 (Ed25519) or 32 (ML-DSA-87 seed)") {
			t.Errorf("ParsePrivateKey(%d bytes) = %v, want a refusal naming both lengths", n, err)
		}
	}
	if sign.PublicKey(make([]byte, 7)).Algorithm() != "" || sign.PrivateKey(make([]byte, 7)).Algorithm() != "" {
		t.Error("a 7-byte value names an algorithm")
	}
	if sign.PrivateKey(make([]byte, 7)).Public() != nil {
		t.Error("a 7-byte private value has a public half")
	}
	if _, err := sign.GenerateKey("rsa"); err == nil {
		t.Error("GenerateKey(rsa) succeeded")
	}
}

// Spec: §4.7.9 (Key formats) — the ML-DSA-87 private value is the seed, and
// its public half is the key FIPS 204 key generation derives from it; the
// key_id is the SHA-256 of the whole 2592-byte public key.
func TestKeyFormats_SeedDerivesThePublicKey(t *testing.T) {
	t.Parallel()
	seed := genMLDSA(t)
	if len(seed) != 32 {
		t.Fatalf("seed is %d bytes, want 32", len(seed))
	}
	ref, err := mldsa.NewPrivateKey(mldsa.MLDSA87(), seed)
	if err != nil {
		t.Fatal(err)
	}
	pub := seed.Public()
	if !bytes.Equal(pub, ref.PublicKey().Bytes()) || pub.Algorithm() != sign.AlgorithmMLDSA87 {
		t.Fatalf("Public() is not the FIPS 204 public key of the seed")
	}
	sum := sha256.Sum256(ref.PublicKey().Bytes())
	if pub.KeyID() != hex.EncodeToString(sum[:8]) {
		t.Errorf("KeyID = %s, want the first 8 bytes of SHA-256 of the 2592-byte key", pub.KeyID())
	}
	if !seed.Equal(append(sign.PrivateKey(nil), seed...)) || seed.Equal(genMLDSA(t)) {
		t.Error("PrivateKey.Equal does not compare values")
	}
	decoded, err := sign.PublicKeyFromBase64(base64.StdEncoding.EncodeToString(pub))
	if err != nil || !decoded.Equal(pub) {
		t.Errorf("PublicKeyFromBase64 round trip = %v", err)
	}
}

// Spec: §4.7.9 (Key formats) — a key file carries an ML-DSA-87 seed on its
// private: line and the 2592-byte key on its public: line, mixes algorithms
// across verify: lines, and is refused when the seed does not derive the
// public: key.
func TestKeyFile_MLDSA87(t *testing.T) {
	t.Parallel()
	seed := genMLDSA(t)
	ed := genEd25519(t)
	b64 := func(b []byte) string { return base64.StdEncoding.EncodeToString(b) }
	text := "private: " + b64(seed) + "\npublic: " + b64(seed.Public()) + "\nverify: " + b64(ed.Public()) + "\n"
	kf, err := sign.ParseKeyFile([]byte(text))
	if err != nil {
		t.Fatalf("ParseKeyFile: %v", err)
	}
	if !kf.Private.Equal(seed) || !kf.Public.Equal(seed.Public()) || len(kf.Verify) != 1 || kf.Verify[0].Algorithm() != sign.AlgorithmEd25519 {
		t.Fatalf("parsed key file = %+v", kf)
	}
	other := genMLDSA(t)
	mismatched := "private: " + b64(seed) + "\npublic: " + b64(other.Public()) + "\n"
	if _, err := sign.ParseKeyFile([]byte(mismatched)); err == nil || !strings.Contains(err.Error(), "is not the public half") {
		t.Errorf("seed with another public key = %v, want the public-half refusal", err)
	}
	wrongPrivate := "private: " + b64(seed.Public()) + "\npublic: " + b64(seed.Public()) + "\n"
	if _, err := sign.ParseKeyFile([]byte(wrongPrivate)); err == nil || !strings.Contains(err.Error(), "private key is 2592 bytes") {
		t.Errorf("2592-byte private value = %v, want a length refusal", err)
	}
}

// Spec: §4.7.9 (Key formats) — a seed has the length of an Ed25519 public
// key, so a seed given where a public key belongs reads as an Ed25519 key and
// verifies no signature the ML-DSA-87 key made.
func TestKeyFormats_SeedAsPublicKeyVerifiesNothing(t *testing.T) {
	t.Parallel()
	seed := genMLDSA(t)
	keys, err := sign.PublicKeysFromList(base64.StdEncoding.EncodeToString(seed))
	if err != nil || keys[0].Algorithm() != sign.AlgorithmEd25519 {
		t.Fatalf("seed in the key list = %v, %v; want an Ed25519 key", keys, err)
	}
	hash, _ := digests("seed-as-public")
	env, err := sign.RegistryManagedKey{PrivateKey: seed, Context: sign.ContextArtifact}.Sign(context.Background(), hash)
	if err != nil {
		t.Fatal(err)
	}
	if err := (sign.RegistryManagedKey{Trusted: keys, Context: sign.ContextArtifact}).Verify(context.Background(), hash, env); !errors.Is(err, sign.ErrSignatureInvalid) {
		t.Errorf("verify under the pasted seed = %v, want ErrSignatureInvalid", err)
	}
}

// Spec: §4.7.9 — an ML-DSA-87 envelope carries a 4627-byte signature and the
// key_id of the 2592-byte key, verifies under the context it was made for,
// and verifies under no other context and under no provider without one.
func TestRegistryManagedKey_MLDSA87Contexts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	seed := genMLDSA(t)
	hash, digest := digests("contexts")
	signer := sign.RegistryManagedKey{PrivateKey: seed, Context: sign.ContextArtifact}
	for _, value := range []string{hash, digest} {
		env, err := signer.Sign(ctx, value)
		if err != nil {
			t.Fatalf("Sign(%s): %v", value[:7], err)
		}
		var decoded struct {
			KeyID     string `json:"key_id"`
			Signature string `json:"signature"`
		}
		if err := json.Unmarshal([]byte(env), &decoded); err != nil {
			t.Fatal(err)
		}
		sig, _ := base64.StdEncoding.DecodeString(decoded.Signature)
		if len(sig) != mldsa.MLDSA87SignatureSize || decoded.KeyID != seed.Public().KeyID() {
			t.Fatalf("envelope carries %d signature bytes and key_id %s", len(sig), decoded.KeyID)
		}
		verifier := sign.RegistryManagedKey{Trusted: []sign.PublicKey{seed.Public()}, Context: sign.ContextArtifact}
		if id, err := verifier.VerifiedKeyID(ctx, value, env); err != nil || id != seed.Public().KeyID() {
			t.Errorf("verify under the artifact context = %s, %v", id, err)
		}
		for _, other := range []string{sign.ContextDelivery, sign.ContextAuditAnchor, ""} {
			verifier.Context = other
			if err := verifier.Verify(ctx, value, env); !errors.Is(err, sign.ErrSignatureInvalid) {
				t.Errorf("verify under context %q = %v, want ErrSignatureInvalid", other, err)
			}
		}
	}
	if _, err := (sign.RegistryManagedKey{PrivateKey: seed}).Sign(ctx, hash); err == nil || !strings.Contains(err.Error(), "purpose context") {
		t.Errorf("Sign with no context = %v, want a refusal", err)
	}
	// The raw FIPS 204 signature under the delivery context, made outside the
	// provider, verifies only for a delivery verifier.
	raw := rawMLDSAEnvelope(t, seed, sign.ContextDelivery, digest)
	if err := (sign.RegistryManagedKey{Trusted: []sign.PublicKey{seed.Public()}, Context: sign.ContextDelivery}).Verify(ctx, digest, raw); err != nil {
		t.Errorf("raw delivery-context signature = %v", err)
	}
}

// Spec: §4.7.9 — a verifier tries each key under its own algorithm, so a set
// that mixes Ed25519 and ML-DSA-87 keys verifies envelopes of both, a key_id
// that names the other key only reorders the attempts, and a signature of one
// algorithm's length verifies under no key of the other.
func TestRegistryManagedKey_MixedKeySet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ed, ml := genEd25519(t), genMLDSA(t)
	hash, _ := digests("mixed")
	set := sign.RegistryManagedKey{Trusted: []sign.PublicKey{ed.Public(), ml.Public()}, Context: sign.ContextArtifact}
	for name, k := range map[string]sign.PrivateKey{"ed25519": ed, "ml-dsa-87": ml} {
		env, err := sign.RegistryManagedKey{PrivateKey: k, Context: sign.ContextArtifact}.Sign(ctx, hash)
		if err != nil {
			t.Fatal(err)
		}
		if id, err := set.VerifiedKeyID(ctx, hash, env); err != nil || id != k.Public().KeyID() {
			t.Errorf("%s envelope under the mixed set = %s, %v", name, id, err)
		}
		var m map[string]string
		_ = json.Unmarshal([]byte(env), &m)
		other := ml.Public().KeyID()
		if name == "ml-dsa-87" {
			other = ed.Public().KeyID()
		}
		m["key_id"] = other
		renamed, _ := json.Marshal(m)
		if _, err := set.VerifiedKeyID(ctx, hash, string(renamed)); err != nil {
			t.Errorf("%s envelope naming the other key = %v, want it verified", name, err)
		}
	}
	mlEnv, _ := sign.RegistryManagedKey{PrivateKey: ml, Context: sign.ContextArtifact}.Sign(ctx, hash)
	if err := (sign.RegistryManagedKey{Trusted: []sign.PublicKey{ed.Public()}, Context: sign.ContextArtifact}).Verify(ctx, hash, mlEnv); !errors.Is(err, sign.ErrSignatureInvalid) {
		t.Errorf("ML-DSA-87 envelope under an Ed25519-only set = %v", err)
	}
	edEnv, _ := sign.RegistryManagedKey{PrivateKey: ed}.Sign(ctx, hash)
	if err := (sign.RegistryManagedKey{Trusted: []sign.PublicKey{ml.Public()}, Context: sign.ContextArtifact}).Verify(ctx, hash, edEnv); !errors.Is(err, sign.ErrSignatureInvalid) {
		t.Errorf("Ed25519 envelope under an ML-DSA-87-only set = %v", err)
	}
	if !set.HasAlgorithm(sign.AlgorithmMLDSA87) || !set.HasAlgorithm(sign.AlgorithmEd25519) {
		t.Error("HasAlgorithm misses a key of the set")
	}
	if (sign.RegistryManagedKey{PrivateKey: ed}).HasAlgorithm(sign.AlgorithmMLDSA87) {
		t.Error("an Ed25519-only provider reports an ML-DSA-87 key")
	}
}

// Spec: §4.7.9, §13.4 — a stored-row signature's message follows the key:
// an Ed25519 key verifies over the content hash and an ML-DSA-87 key over the
// content digest, so no signature verifies over a weaker digest than its key
// implies, and an empty digest tries no ML-DSA-87 key.
func TestRegistryManagedKey_VerifiedStoredKeyID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ed, ml := genEd25519(t), genMLDSA(t)
	hash, digest := digests("stored row")
	set := sign.RegistryManagedKey{Trusted: []sign.PublicKey{ed.Public(), ml.Public()}, Context: sign.ContextArtifact}
	sign1 := func(k sign.PrivateKey, value string) string {
		env, err := sign.RegistryManagedKey{PrivateKey: k, Context: sign.ContextArtifact}.Sign(ctx, value)
		if err != nil {
			t.Fatal(err)
		}
		return env
	}
	for _, c := range []struct {
		name          string
		env           string
		digest        string
		wantID        string
		wantMalformed bool
	}{
		{"ed25519 over the content hash", sign1(ed, hash), digest, ed.Public().KeyID(), false},
		{"ml-dsa-87 over the content digest", sign1(ml, digest), digest, ml.Public().KeyID(), false},
		{"ml-dsa-87 over the content hash", sign1(ml, hash), digest, "", false},
		{"ed25519 over the content digest", sign1(ed, digest), digest, "", false},
		{"ml-dsa-87 with no digest given", sign1(ml, digest), "", "", false},
		{"malformed digest", sign1(ml, digest), "sha384:XYZ", "", true},
	} {
		id, err := set.VerifiedStoredKeyID(ctx, hash, c.digest, c.env)
		switch {
		case c.wantID != "" && (err != nil || id != c.wantID):
			t.Errorf("%s = %s, %v; want key_id %s", c.name, id, err, c.wantID)
		case c.wantID == "" && !errors.Is(err, sign.ErrSignatureInvalid):
			t.Errorf("%s = %s, %v; want ErrSignatureInvalid", c.name, id, err)
		case c.wantMalformed && !strings.Contains(fmt.Sprint(err), "sha384: followed by 96"):
			t.Errorf("%s = %v; want the malformed value named", c.name, err)
		}
	}
}

// Spec: §4.7.9 (Key formats) — every signer reads its key through SigningKey,
// which refuses a public-only file and, in this release, an ML-DSA-87 seed.
func TestSigningKey(t *testing.T) {
	t.Parallel()
	ed, ml := genEd25519(t), genMLDSA(t)
	if k, err := sign.SigningKey(sign.KeyFile{Private: ed, Public: ed.Public()}, "k"); err != nil || !k.Equal(ed) {
		t.Errorf("Ed25519 key file = %v", err)
	}
	if _, err := sign.SigningKey(sign.KeyFile{Public: ed.Public()}, "k"); err == nil || !strings.Contains(err.Error(), `carries no "private:" line`) {
		t.Errorf("public-only key file = %v", err)
	}
	// Spec: §4.7.9 (Key formats) — the registry and podium sign sign under
	// either algorithm, and the audit anchor signer under Ed25519 alone.
	if k, err := sign.SigningKey(sign.KeyFile{Private: ml, Public: ml.Public()}, "k"); err != nil || !k.Equal(ml) {
		t.Errorf("ML-DSA-87 key file = %v", err)
	}
	if k, err := sign.AnchorSigningKey(sign.KeyFile{Private: ed, Public: ed.Public()}, "k"); err != nil || !k.Equal(ed) {
		t.Errorf("Ed25519 anchor key file = %v", err)
	}
	if _, err := sign.AnchorSigningKey(sign.KeyFile{Private: ml, Public: ml.Public()}, "k"); err == nil || !strings.Contains(err.Error(), "audit anchor signs only under an Ed25519 key") {
		t.Errorf("ML-DSA-87 anchor key file = %v", err)
	}
	if _, err := sign.AnchorSigningKey(sign.KeyFile{Public: ed.Public()}, "k"); err == nil || !strings.Contains(err.Error(), `carries no "private:" line`) {
		t.Errorf("public-only anchor key file = %v", err)
	}
}

// Spec: §4.7.9, §13.4 — a stored-row signature covers the content hash under
// an Ed25519 key and the content digest under an ML-DSA-87 key, under the
// artifact context, and VerifiedStoredKeyID admits each over that message
// alone. An ML-DSA-87 key with no content digest signs nothing.
func TestSignStored_MessageFollowsTheKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	hash := "sha256:" + strings.Repeat("a", 64)
	digest := "sha384:" + strings.Repeat("b", 96)
	for _, priv := range []sign.PrivateKey{genEd25519(t), genMLDSA(t)} {
		key := sign.RegistryManagedKey{PrivateKey: priv, Context: sign.ContextArtifact}
		if key.SigningAlgorithm() != priv.Algorithm() {
			t.Errorf("SigningAlgorithm = %q, want %q", key.SigningAlgorithm(), priv.Algorithm())
		}
		env, err := key.SignStored(ctx, hash, digest)
		if err != nil {
			t.Fatalf("%s SignStored: %v", priv.Algorithm(), err)
		}
		verifier := sign.RegistryManagedKey{Trusted: []sign.PublicKey{priv.Public()}, Context: sign.ContextArtifact}
		if _, err := verifier.VerifiedStoredKeyID(ctx, hash, digest, env); err != nil {
			t.Errorf("%s stored envelope does not verify: %v", priv.Algorithm(), err)
		}
		message := hash
		if priv.Algorithm() == sign.AlgorithmMLDSA87 {
			message = digest
		}
		if err := verifier.Verify(ctx, message, env); err != nil {
			t.Errorf("%s envelope does not cover %s: %v", priv.Algorithm(), message, err)
		}
	}
	ml := sign.RegistryManagedKey{PrivateKey: genMLDSA(t), Context: sign.ContextArtifact}
	if _, err := ml.SignStored(ctx, hash, ""); err == nil || !strings.Contains(err.Error(), "content digest") {
		t.Errorf("ML-DSA-87 SignStored with no digest = %v", err)
	}
	if got := (sign.RegistryManagedKey{}).SigningAlgorithm(); got != "" {
		t.Errorf("SigningAlgorithm with no private key = %q", got)
	}
}

// Spec: §4.7.10 (Delivery signature envelope) — OnlyAlgorithm keeps the keys
// of one algorithm, the signing key's public half included, and holds no
// private key.
func TestOnlyAlgorithm(t *testing.T) {
	t.Parallel()
	ed, ml := genEd25519(t), genMLDSA(t)
	key := sign.RegistryManagedKey{PrivateKey: ml, Trusted: []sign.PublicKey{ed.Public()}, Context: sign.ContextDelivery}
	only := key.OnlyAlgorithm(sign.AlgorithmMLDSA87)
	if len(only.PrivateKey) != 0 || only.Context != sign.ContextDelivery || len(only.Trusted) != 1 || !only.Trusted[0].Equal(ml.Public()) {
		t.Errorf("OnlyAlgorithm(ML-DSA-87) = %+v", only)
	}
	if e := key.OnlyAlgorithm(sign.AlgorithmEd25519); len(e.Trusted) != 1 || !e.Trusted[0].Equal(ed.Public()) {
		t.Errorf("OnlyAlgorithm(Ed25519) = %+v", e)
	}
}

// Spec: §4.7.9, §4.7.10 — a Go consumer's resolved verifier checks delivery
// signatures, so it carries the delivery context and accepts ML-DSA-87 keys
// in PODIUM_SIGNATURE_VERIFY_KEY.
func TestResolveVerifier_DeliveryContext(t *testing.T) {
	t.Parallel()
	ml := genMLDSA(t)
	p, err := sign.ResolveVerifier(sign.PolicyAlways, base64.StdEncoding.EncodeToString(ml.Public()), "")
	if err != nil {
		t.Fatal(err)
	}
	k := p.(sign.RegistryManagedKey)
	if k.Context != sign.ContextDelivery || len(k.Trusted) != 1 || k.Trusted[0].Algorithm() != sign.AlgorithmMLDSA87 {
		t.Errorf("resolved verifier = context %q, keys %v", k.Context, k.Trusted)
	}
}

// Spec: §4.7.9 (Key formats) — a value of no admitted length, which only a
// conversion can build, signs nothing and verifies no signature.
func TestRegistryManagedKey_ValueOfNoAdmittedLength(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	hash, _ := digests("no algorithm")
	if _, err := (sign.RegistryManagedKey{PrivateKey: sign.PrivateKey(make([]byte, 7))}).Sign(ctx, hash); err == nil {
		t.Error("a 7-byte private value signed")
	}
	env, err := sign.RegistryManagedKey{PrivateKey: genEd25519(t)}.Sign(ctx, hash)
	if err != nil {
		t.Fatal(err)
	}
	odd := sign.RegistryManagedKey{Trusted: []sign.PublicKey{make([]byte, 7)}, Context: sign.ContextArtifact}
	if err := odd.Verify(ctx, hash, env); !errors.Is(err, sign.ErrSignatureInvalid) {
		t.Errorf("verify under a 7-byte key = %v, want ErrSignatureInvalid", err)
	}
}
