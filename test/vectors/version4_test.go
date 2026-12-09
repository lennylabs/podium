package vectors_test

import (
	"context"
	"crypto/mldsa"
	"crypto/sha512"
	"encoding/hex"
	"strconv"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/version"
)

// mldsaSeedHex and mldsaSeedBHex are the fixed ML-DSA-87 seeds of the version
// 4 and ML-DSA-87 vectors, so every regeneration derives the same keys. The
// signatures are made with FIPS 204 deterministic signing, so a regeneration
// that changes no case rewrites identical bytes; a verifier accepts a
// deterministic signature as it accepts a hedged one.
const (
	mldsaSeedHex  = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	mldsaSeedBHex = "202122232425262728292a2b2c2d2e2f303132333435363738393a3b3c3d3e3f"
)

// mldsaKey returns the ML-DSA-87 key of a hex seed constant.
func mldsaKey(seedHex string) *mldsa.PrivateKey {
	seed, err := hex.DecodeString(seedHex)
	if err != nil {
		panic("vectors: seed constant is not hex: " + err.Error())
	}
	k, err := mldsa.NewPrivateKey(mldsa.MLDSA87(), seed)
	if err != nil {
		panic("vectors: ML-DSA-87 seed: " + err.Error())
	}
	return k
}

// mldsaPublic returns the registry-managed public key of an ML-DSA-87 seed.
func mldsaPublic(seedHex string) sign.PublicKey {
	return sign.PublicKey(mldsaKey(seedHex).PublicKey().Bytes())
}

// mldsaEnvelope returns the §4.7.9 registry-managed envelope of a
// deterministic ML-DSA-87 signature over the digest that hash encodes, under
// context.
func mldsaEnvelope(t testing.TB, seedHex, context, hash string) string {
	t.Helper()
	_, digits, _ := strings.Cut(hash, ":")
	msg, err := hex.DecodeString(digits)
	if err != nil {
		t.Fatalf("decode %s: %v", hash, err)
	}
	sig, err := mldsaKey(seedHex).SignDeterministic(msg, &mldsa.Options{Context: context})
	if err != nil {
		t.Fatalf("sign %s: %v", hash, err)
	}
	return env(m("key_id", str(mldsaPublic(seedHex).KeyID())), m("signature", str(b64(sig))))
}

// signDelivery returns the delivery signature a registry serves for a record
// of recordVersion: an Ed25519 envelope by the seedA key for versions 2 and
// 3, and an ML-DSA-87 envelope by the mldsaSeed key under the delivery
// context for version 4 (§4.7.10 Delivery signature envelope).
func signDelivery(t testing.TB, recordVersion int, hash string) string {
	t.Helper()
	if recordVersion == version.DeliveryRecordV4 {
		return mldsaEnvelope(t, mldsaSeedHex, sign.ContextDelivery, hash)
	}
	return signHash(t, hash)
}

// v4 returns rec as a version 4 record that frames layer and the content
// digest of the stored package, as v3 does.
func v4(rec version.DeliveryRecord, layer string) version.DeliveryRecord {
	rec = v3(rec, layer)
	rec.RecordVersion = version.DeliveryRecordV4
	return rec
}

// version4ResponseCases are the responses_v4 cases: version 4 single loads,
// which a consumer that implements version 4 verifies as version 3 records
// framed under the version 4 tag. A body that claims one version and carries
// the hash of the other is refused, because the tags differ.
func version4ResponseCases() []responseCase {
	return []responseCase{
		{name: "version 4 record", spec: withInline(v4(rule("v4"), "team-finance"), map[string]string{"a.md": "a\n"})},
		{name: "version 4 record of a row with no layer", spec: loadSpec{rec: v4(rule("v4-nolayer"), "")}},
		{name: "delivery_record written as 4.0", spec: loadSpec{rec: v4(rule("v4-float"), "team-finance")},
			edit: func(o object) object { return o.set("delivery_record", "4.0") }},
		{name: "version 4 body under a version 3 hash", spec: loadSpec{rec: v3(rule("v4-v3hash"), "team-finance")}, refuse: true,
			edit: func(o object) object { return o.set("delivery_record", "4") }},
		{name: "version 3 body under a version 4 hash", spec: loadSpec{rec: v4(rule("v3-v4hash"), "team-finance")}, refuse: true,
			edit: func(o object) object { return o.set("delivery_record", "3") }},
		{name: "version 4 layer changed after hashing", spec: loadSpec{rec: v4(rule("v4-moved"), "team-finance")}, refuse: true,
			edit: func(o object) object { return o.set("layer", str("alice-personal")) }},
		{name: "version 4 content digest changed after hashing", spec: loadSpec{rec: v4(rule("v4-digest"), "team-finance")}, refuse: true,
			edit: func(o object) object { return o.set("content_digest", str(digest384("another package"))) }},
	}
}

// version4BatchCases are the batch_v4 cases.
func version4BatchCases() []batchCase {
	return []batchCase{
		{name: "version 4 entries", entries: []entrySpec{
			okEntry(v4(rule("batch-v4"), "team-finance"), inlineRef("a.md", "a\n")),
			okEntry(v4(rule("batch-v4-nolayer"), "")),
		}},
		{name: "version 4 entry under a version 3 hash", entries: []entrySpec{
			okEntry(v4(rule("batch-v4-ok"), "team-finance")),
			func() entrySpec {
				e := okEntry(v3(rule("batch-v4-v3hash"), "team-finance"))
				e.refuse = true
				e.edit = func(o object) object { return o.set("delivery_record", "4") }
				return e
			}(),
		}},
	}
}

// responseVectorsV4 builds the responses_v4 section and checks each case.
func responseVectorsV4(t *testing.T) []responseVector {
	cases := version4ResponseCases()
	out := make([]responseVector, 0, len(cases))
	names := make([]string, 0, len(cases))
	for _, c := range cases {
		out = append(out, c.vector(t))
		names = append(names, c.name)
	}
	checkUniqueNames(t, "responses_v4", names)
	return sortByName(out, func(v responseVector) string { return v.Name })
}

// batchVectorsV4 builds the batch_v4 section and checks each case.
func batchVectorsV4(t *testing.T) []batchVector {
	cases := version4BatchCases()
	out := make([]batchVector, 0, len(cases))
	names := make([]string, 0, len(cases))
	for _, c := range cases {
		out = append(out, c.vector(t))
		names = append(names, c.name)
	}
	checkUniqueNames(t, "batch_v4", names)
	return sortByName(out, func(v batchVector) string { return v.Name })
}

// contextEnvelopeVector is one §4.7.9 registry-managed envelope verified
// over SignedHash under the key set Keys with the FIPS 204 context Context,
// which an ML-DSA-87 key applies and an Ed25519 key ignores.
type contextEnvelopeVector struct {
	Name       string   `json:"name"`
	Envelope   string   `json:"envelope"`
	SignedHash string   `json:"signed_hash"`
	Context    string   `json:"context"`
	Keys       []string `json:"keys"`
	Outcome    string   `json:"outcome"`
	KeyID      string   `json:"key_id,omitempty"`
}

// mldsaEnvelopeCase is one case of the envelope_mldsa section.
type mldsaEnvelopeCase struct {
	name, envelope, hash, context string
	keys                          []sign.PublicKey
	ok                            bool
}

// mldsaEnvelopeVectors builds the envelope_mldsa section: ML-DSA-87
// envelopes over a sha384: delivery hash and a sha256: value, verified under
// the context of their purpose, refused under another purpose's context or
// with no context, and refused under a key set that holds no ML-DSA-87 key.
func mldsaEnvelopeVectors(t *testing.T) []contextEnvelopeVector {
	sum384 := sha512.Sum384([]byte("ml-dsa-87 envelope vector"))
	h384 := "sha384:" + hex.EncodeToString(sum384[:])
	h256 := digest("ml-dsa-87 envelope vector")
	a, b := mldsaPublic(mldsaSeedHex), mldsaPublic(mldsaSeedBHex)
	ed := sign.PublicKey(publicKey(seedAHex))
	delivery := mldsaEnvelope(t, mldsaSeedHex, sign.ContextDelivery, h384)
	artifact := mldsaEnvelope(t, mldsaSeedHex, sign.ContextArtifact, h256)
	anchor := mldsaEnvelope(t, mldsaSeedHex, sign.ContextAuditAnchor, h384)
	byB := mldsaEnvelope(t, mldsaSeedBHex, sign.ContextDelivery, h384)
	cases := []mldsaEnvelopeCase{
		{"delivery signature under the delivery context", delivery, h384, sign.ContextDelivery, []sign.PublicKey{a}, true},
		{"artifact signature over a sha256 value", artifact, h256, sign.ContextArtifact, []sign.PublicKey{a}, true},
		{"audit anchor signature under the anchor context", anchor, h384, sign.ContextAuditAnchor, []sign.PublicKey{a}, true},
		{"key set of an Ed25519 key and two ML-DSA-87 keys", byB, h384, sign.ContextDelivery, []sign.PublicKey{ed, a, b}, true},
		{"delivery signature under the artifact context", delivery, h384, sign.ContextArtifact, []sign.PublicKey{a}, false},
		{"anchor signature under the delivery context", anchor, h384, sign.ContextDelivery, []sign.PublicKey{a}, false},
		{"delivery signature under the empty context", delivery, h384, "", []sign.PublicKey{a}, false},
		{"wrong ML-DSA-87 key", delivery, h384, sign.ContextDelivery, []sign.PublicKey{b}, false},
		{"Ed25519 key set", delivery, h384, sign.ContextDelivery, []sign.PublicKey{ed}, false},
		{"signature over another digest", delivery, digest384("another value"), sign.ContextDelivery, []sign.PublicKey{a}, false},
	}
	out := make([]contextEnvelopeVector, 0, len(cases))
	names := make([]string, 0, len(cases))
	for _, c := range cases {
		v := contextEnvelopeVector{Name: c.name, Envelope: c.envelope, SignedHash: c.hash, Context: c.context, Keys: keysB64(c.keys), Outcome: codeSigInvalid}
		id, err := sign.RegistryManagedKey{Trusted: c.keys, Context: c.context}.VerifiedKeyID(context.Background(), c.hash, c.envelope)
		switch {
		case c.ok && err != nil:
			t.Errorf("envelope_mldsa/%s: Go refused an envelope the case declares verifying: %v", c.name, err)
		case !c.ok && err == nil:
			t.Errorf("envelope_mldsa/%s: Go verified an envelope the case declares refused", c.name)
		case c.ok:
			v.Outcome, v.KeyID = outcomeOK, id
		}
		out = append(out, v)
		names = append(names, c.name)
	}
	checkUniqueNames(t, "envelope_mldsa", names)
	return sortByName(out, func(v contextEnvelopeVector) string { return v.Name })
}

// mldsaVerifyKeyListVectors builds the verify_key_list_mldsa section: a key
// list that mixes ML-DSA-87 and Ed25519 keys, and the 32-byte seed pasted in
// place of a public key, which reads as an Ed25519 key (§4.7.9 Key formats).
func mldsaVerifyKeyListVectors(t *testing.T) []keySetVector {
	a, ed := mldsaPublic(mldsaSeedHex), sign.PublicKey(publicKey(seedAHex))
	seed, _ := hex.DecodeString(mldsaSeedHex)
	cases := []keySetCase{
		{"one ML-DSA-87 key", b64(a), []sign.PublicKey{a}},
		{"ML-DSA-87 and Ed25519 keys", b64(a) + "," + b64(ed), []sign.PublicKey{a, ed}},
		{"seed in place of a public key reads as an Ed25519 key", b64(seed), []sign.PublicKey{sign.PublicKey(seed)}},
		{"ML-DSA-87 key one byte short", b64(a[:len(a)-1]), nil},
	}
	return keySetVectors(t, "verify_key_list_mldsa", cases, sign.PublicKeysFromList)
}

// mldsaKeyFileVectors builds the key_file_mldsa section: a key file whose
// private: line holds an ML-DSA-87 seed, which must derive its public: line.
func mldsaKeyFileVectors(t *testing.T) []keySetVector {
	a, b, ed := mldsaPublic(mldsaSeedHex), mldsaPublic(mldsaSeedBHex), sign.PublicKey(publicKey(seedAHex))
	seed, _ := hex.DecodeString(mldsaSeedHex)
	private := "private: " + b64(seed) + "\n"
	cases := []keySetCase{
		{"ML-DSA-87 seed with its public line and an Ed25519 verify line",
			private + "public: " + b64(a) + "\nverify: " + b64(ed) + "\n", []sign.PublicKey{a, ed}},
		{"ML-DSA-87 seed with another key's public line", private + "public: " + b64(b) + "\n", nil},
		{"ML-DSA-87 public line alone", "public: " + b64(a) + "\n", []sign.PublicKey{a}},
		{"private line of 33 bytes", "private: " + b64(append(seed, 0)) + "\npublic: " + b64(a) + "\n", nil},
	}
	parse := func(s string) ([]sign.PublicKey, error) {
		kf, err := sign.ParseKeyFile([]byte(s))
		if err != nil {
			return nil, err
		}
		return append([]sign.PublicKey{kf.Public}, kf.Verify...), nil
	}
	return keySetVectors(t, "key_file_mldsa", cases, parse)
}

// mldsaDescription is the sentence the description member adds for the
// ML-DSA-87 sections.
var mldsaDescription = " The responses_v4 and batch_v4 sections hold version 4 records, whose " +
	"delivery_signature is a deterministic ML-DSA-87 signature by the key of " +
	"mldsa_signing_seed_hex, whose public key is mldsa_public_key, under the context " +
	strconv.Quote(sign.ContextDelivery) + "; the envelope_mldsa section verifies each " +
	"envelope under its context."
