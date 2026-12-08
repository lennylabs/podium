package version

import (
	"crypto/sha512"
	"encoding/hex"
	"strings"
	"testing"
)

// sha384Hex returns the lowercase hexadecimal SHA-384 digest of b.
func sha384Hex(b []byte) string {
	sum := sha512.Sum384(b)
	return hex.EncodeToString(sum[:])
}

// v3Record is the fixed version 3 record the pinned-digest tests hash.
func v3Record() DeliveryRecord {
	return DeliveryRecord{
		RecordVersion: DeliveryRecordV3,
		ID:            "team/review", Layer: "team-finance",
		Version: "1.2.0", Type: "skill",
		ContentHash: "sha256:abc", ContentDigest: "sha384:abc", Sensitivity: "internal",
		ArtifactRevision: "2025-01-01T00:00:00.000000Z",
		Frontmatter:      "---\nname: review\n---\n",
		ManifestBody:     "body\n",
		SkillRaw:         "---\nname: review\n---\nskill\n",
		Resources:        map[string]string{"ref.md": "sha256:rrr", "a.md": "sha256:aaa"},
		ResourceDigests:  map[string]string{"ref.md": "sha384:rrr", "a.md": "sha384:aaa"},
	}
}

// Spec: §4.7.10 — a version 3 record frames the ASCII tag
// "podium/delivery-record/3", then the identity, layer ID, version, type,
// content hash, content digest, sensitivity, and ingest time, then the three
// documents, then for each resource in byte-wise path order its path, its
// resource content hash, and its resource content digest, and is served as
// sha384:<hex>. This vector is built from the spec text and not from
// DeliveryHash.
func TestDeliveryHash_Version3MatchesTheSpecSerialization(t *testing.T) {
	t.Parallel()
	stream := deliveryStream(
		"podium/delivery-record/3",
		"team/review", "team-finance",
		"1.2.0", "skill", "sha256:abc", "sha384:abc", "internal",
		"2025-01-01T00:00:00.000000Z",
		"---\nname: review\n---\n", "body\n", "---\nname: review\n---\nskill\n",
		"a.md", "sha256:aaa", "sha384:aaa",
		"ref.md", "sha256:rrr", "sha384:rrr",
	)
	if got, want := DeliveryHash(v3Record()), "sha384:"+sha384Hex(stream); got != want {
		t.Errorf("DeliveryHash (version 3) = %q, want %q", got, want)
	}

	// A row that an earlier release stored with no layer frames a
	// zero-length layer value rather than omitting it, and an absent content
	// digest frames a zero-length value too.
	empty := deliveryStream(
		"podium/delivery-record/3",
		"team/rule", "",
		"0.1.0", "rule", "sha256:def", "", "", "1970-01-01T00:00:00.000000Z",
		"---\nname: rule\n---\n", "", "",
	)
	got := DeliveryHash(DeliveryRecord{
		RecordVersion: DeliveryRecordV3,
		ID:            "team/rule", Version: "0.1.0", Type: "rule",
		ContentHash: "sha256:def", ArtifactRevision: "1970-01-01T00:00:00.000000Z",
		Frontmatter: "---\nname: rule\n---\n",
	})
	if want := "sha384:" + sha384Hex(empty); got != want {
		t.Errorf("DeliveryHash (version 3, empty layer) = %q, want %q", got, want)
	}
}

// Spec: §4.7.10 — a fixed version 3 record hashes to a recorded sha384:
// digest and the version 2 record of the same served version to a recorded
// sha256: digest. A change to either literal is a change to the record
// serialization and needs a spec edit first.
func TestDeliveryHash_PinnedDigests(t *testing.T) {
	t.Parallel()
	const (
		wantV3 = "sha384:e51eae57f0df7fc72f31e40ae52a7a63de81c705cbaf96d43885a15aab596b7bfaf34e2d647274da54a9061b7bcefab6"
		wantV2 = "sha256:15123656698d8ee1362a0e09ba521eb37bf4bb5dc7fcde3deb887e8c24c5c26f"
	)
	v3 := v3Record()
	v2 := v3
	v2.RecordVersion = DeliveryRecordV2
	if got := DeliveryHash(v3); got != wantV3 {
		t.Errorf("DeliveryHash (version 3) = %q, want the recorded %q", got, wantV3)
	}
	if got := DeliveryHash(v2); got != wantV2 {
		t.Errorf("DeliveryHash (version 2) = %q, want the recorded %q", got, wantV2)
	}
}

// Spec: §4.7.10 — the delivery_hash carries the tag of its record version: a
// version 3 hash is sha384: followed by 96 lowercase hexadecimal digits and a
// version 2 hash is sha256: followed by 64.
func TestDeliveryHash_AlgorithmFollowsTheRecordVersion(t *testing.T) {
	t.Parallel()
	v3 := DeliveryHash(v3Record())
	v2rec := v3Record()
	v2rec.RecordVersion = DeliveryRecordV2
	v2 := DeliveryHash(v2rec)
	if !strings.HasPrefix(v3, "sha384:") || len(v3) != len("sha384:")+96 {
		t.Errorf("version 3 hash = %q, want sha384: and 96 digits", v3)
	}
	if !strings.HasPrefix(v2, "sha256:") || len(v2) != len("sha256:")+64 {
		t.Errorf("version 2 hash = %q, want sha256: and 64 digits", v2)
	}
}

// Spec: §4.7.10 — version 2 frames no layer and no digest, so a record of
// version 2 hashes the same whatever layer or digests it names, and the
// version 3 record of the same values differs from it and from the version 3
// record of another layer.
func TestDeliveryHash_LayerIsFramedByVersion3Only(t *testing.T) {
	t.Parallel()
	base := DeliveryRecord{
		ID: "finance/ap/pay-invoice", Version: "1.2.0", Type: "agent",
		ContentHash: "sha256:abc", ArtifactRevision: "2025-01-01T00:00:00.000000Z",
		Frontmatter: "FM", ManifestBody: "BODY",
	}
	v2 := func(layerID string) string {
		r := base
		r.Layer = layerID
		return DeliveryHash(r)
	}
	v3 := func(layerID string) string {
		r := base
		r.RecordVersion, r.Layer = DeliveryRecordV3, layerID
		return DeliveryHash(r)
	}
	if v2("team-finance") != v2("alice-personal") {
		t.Error("a version 2 record changed with the layer it names")
	}
	withDigests := base
	withDigests.ContentDigest = "sha384:x"
	withDigests.ResourceDigests = map[string]string{"a": "sha384:y"}
	if DeliveryHash(withDigests) != v2("") {
		t.Error("a version 2 record changed with the digests it names")
	}
	explicit := base
	explicit.RecordVersion = DeliveryRecordV2
	if DeliveryHash(explicit) != v2("") {
		t.Error("RecordVersion 2 and the zero value hash differently")
	}
	if v3("team-finance") == v3("alice-personal") {
		t.Error("two version 3 records of different layers share a digest")
	}
	if v3("team-finance") == v2("team-finance") {
		t.Error("a version 3 record shares the digest of its version 2 record")
	}
}

// Spec: §4.7.10 — the content digest and each resource content digest are
// framed by version 3, so altering one changes the delivery hash, and a
// resource content digest that only one map names frames beside an empty
// content hash.
func TestDeliveryHash_Version3FramesTheDigests(t *testing.T) {
	t.Parallel()
	base := DeliveryHash(v3Record())
	alter := func(f func(*DeliveryRecord)) string {
		r := v3Record()
		r.Resources = map[string]string{"ref.md": "sha256:rrr", "a.md": "sha256:aaa"}
		r.ResourceDigests = map[string]string{"ref.md": "sha384:rrr", "a.md": "sha384:aaa"}
		f(&r)
		return DeliveryHash(r)
	}
	cases := map[string]func(*DeliveryRecord){
		"content digest":            func(r *DeliveryRecord) { r.ContentDigest = "sha384:abd" },
		"resource content digest":   func(r *DeliveryRecord) { r.ResourceDigests["a.md"] = "sha384:aab" },
		"dropped resource digest":   func(r *DeliveryRecord) { delete(r.ResourceDigests, "a.md") },
		"digest of a hashless path": func(r *DeliveryRecord) { r.ResourceDigests["z.md"] = "sha384:zzz" },
	}
	for name, f := range cases {
		if alter(f) == base {
			t.Errorf("%s: the altered record shares the digest", name)
		}
	}
	onlyDigest := alter(func(r *DeliveryRecord) { r.ResourceDigests["z.md"] = "sha384:zzz" })
	emptyHash := alter(func(r *DeliveryRecord) {
		r.Resources["z.md"] = ""
		r.ResourceDigests["z.md"] = "sha384:zzz"
	})
	if onlyDigest != emptyHash {
		t.Error("a path that only the digest map names does not frame an empty content hash")
	}
}

// Spec: §4.7.10 — the framing keeps the version 3 serialization injective
// across the boundaries the layer and the digests add.
func TestDeliveryHash_Version3RepartitioningChangesTheDigest(t *testing.T) {
	t.Parallel()
	base := DeliveryRecord{RecordVersion: DeliveryRecordV3, ID: "a/b", Layer: "L", Version: "1.0.0", Type: "skill",
		ContentHash: "sha256:c", ContentDigest: "sha384:d"}
	with := func(f func(*DeliveryRecord)) string {
		r := base
		f(&r)
		return DeliveryHash(r)
	}
	if with(func(r *DeliveryRecord) { r.ID, r.Layer = "a/bL", "" }) == DeliveryHash(base) {
		t.Error("ID/layer: repartitioned records share a digest")
	}
	if with(func(r *DeliveryRecord) { r.Layer, r.Version = "L1", ".0.0" }) == DeliveryHash(base) {
		t.Error("layer/version: repartitioned records share a digest")
	}
	if with(func(r *DeliveryRecord) { r.ContentHash, r.ContentDigest = "sha256:csha384:d", "" }) == DeliveryHash(base) {
		t.Error("content hash/content digest: repartitioned records share a digest")
	}
	hashDigest := with(func(r *DeliveryRecord) {
		r.Resources, r.ResourceDigests = map[string]string{"p": "sha256:ab"}, map[string]string{"p": "c"}
	})
	moved := with(func(r *DeliveryRecord) {
		r.Resources, r.ResourceDigests = map[string]string{"p": "sha256:a"}, map[string]string{"p": "bc"}
	})
	if hashDigest == moved {
		t.Error("resource hash/resource digest: repartitioned records share a digest")
	}
}

// Spec: §4.7.6, §4.7.10 — CanonicalDigests returns the content hash that
// CanonicalContentHash computes and the content digest, the SHA-384 digest of
// the same canonical serialization.
func TestCanonicalDigests(t *testing.T) {
	t.Parallel()
	art, skill := []byte("---\nname: a\n---\n"), []byte("---\nname: a\n---\nskill\n")
	res := map[string][]byte{"b.txt": []byte("bee"), "a.txt": []byte("ay"), "empty": {}}
	hash, digest := CanonicalDigests(art, skill, res)
	if want := "sha256:" + CanonicalContentHash(art, skill, res); hash != want {
		t.Errorf("content hash = %q, want %q", hash, want)
	}
	stream := deliveryStream(string(art), string(skill), "a.txt", "ay", "b.txt", "bee", "empty", "")
	if want := "sha384:" + sha384Hex(stream); digest != want {
		t.Errorf("content digest = %q, want %q", digest, want)
	}
}

// Spec: §4.7.9, §4.7.10 — a version 3 delivery hash encodes 48 bytes and a
// §4.7.6 content hash 32, so the registry-managed signatures over them sign
// messages of different lengths and one never verifies for the other.
func TestDeliveryHash_Version3SignsADifferentLengthThanTheContentHash(t *testing.T) {
	t.Parallel()
	v3, err := hex.DecodeString(strings.TrimPrefix(DeliveryHash(v3Record()), "sha384:"))
	if err != nil {
		t.Fatal(err)
	}
	content, err := hex.DecodeString(CanonicalContentHash([]byte("x"), nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(v3) != 48 || len(content) != 32 {
		t.Errorf("signed lengths = %d and %d, want 48 and 32", len(v3), len(content))
	}
}

// Spec: §4.7.10 — a version 4 record holds the fields of version 3 and frames
// them in the version 3 serialization under the tag
// "podium/delivery-record/4", served as sha384:<hex>. This vector is built
// from the spec text and not from DeliveryHash, and the version 4 digest
// differs from the version 3 digest of the same record.
func TestDeliveryHash_Version4MatchesTheSpecSerialization(t *testing.T) {
	t.Parallel()
	stream := deliveryStream(
		"podium/delivery-record/4",
		"team/review", "team-finance",
		"1.2.0", "skill", "sha256:abc", "sha384:abc", "internal",
		"2025-01-01T00:00:00.000000Z",
		"---\nname: review\n---\n", "body\n", "---\nname: review\n---\nskill\n",
		"a.md", "sha256:aaa", "sha384:aaa",
		"ref.md", "sha256:rrr", "sha384:rrr",
	)
	v4 := v3Record()
	v4.RecordVersion = DeliveryRecordV4
	got := DeliveryHash(v4)
	if want := "sha384:" + sha384Hex(stream); got != want {
		t.Errorf("DeliveryHash (version 4) = %q, want %q", got, want)
	}
	if got == DeliveryHash(v3Record()) {
		t.Error("a version 4 record hashes to the digest of the version 3 record")
	}
	// A change to this literal is a change to the record serialization and
	// needs a spec edit first.
	const wantV4 = "sha384:4df44c82c7eb5c4c0e403ceeef93c2ee40fd83af79fa426cb94fd1df4e2e9a1f4c2eeb9139c3df44378a559c129e2fbf"
	if got != wantV4 {
		t.Errorf("DeliveryHash (version 4) = %q, want the recorded %q", got, wantV4)
	}
}
