package version

import "testing"

// Spec: §4.7.10 — a version 3 record frames the ASCII tag
// "podium/delivery-record/3", then the identity, then the layer ID, and then
// every remaining value in the order and form of version 2. This vector is
// built from the spec text and not from DeliveryHash.
func TestDeliveryHash_Version3MatchesTheSpecSerialization(t *testing.T) {
	t.Parallel()
	stream := deliveryStream(
		"podium/delivery-record/3",
		"team/review", "team-finance",
		"1.2.0", "skill", "sha256:abc", "internal",
		"2025-01-01T00:00:00.000000Z",
		"---\nname: review\n---\n", "body\n", "---\nname: review\n---\nskill\n",
		"a.md", "sha256:aaa",
		"ref.md", "sha256:rrr",
	)
	got := DeliveryHash(DeliveryRecord{
		RecordVersion: DeliveryRecordV3,
		ID:            "team/review", Layer: "team-finance",
		Version: "1.2.0", Type: "skill",
		ContentHash: "sha256:abc", Sensitivity: "internal",
		ArtifactRevision: "2025-01-01T00:00:00.000000Z",
		Frontmatter:      "---\nname: review\n---\n",
		ManifestBody:     "body\n",
		SkillRaw:         "---\nname: review\n---\nskill\n",
		Resources:        map[string]string{"ref.md": "sha256:rrr", "a.md": "sha256:aaa"},
	})
	if want := "sha256:" + sha256Hex(stream); got != want {
		t.Errorf("DeliveryHash (version 3) = %q, want %q", got, want)
	}

	// A row that an earlier release stored with no layer frames a
	// zero-length layer value rather than omitting it.
	empty := deliveryStream(
		"podium/delivery-record/3",
		"team/rule", "",
		"0.1.0", "rule", "sha256:def", "", "1970-01-01T00:00:00.000000Z",
		"---\nname: rule\n---\n", "", "",
	)
	got = DeliveryHash(DeliveryRecord{
		RecordVersion: DeliveryRecordV3,
		ID:            "team/rule", Version: "0.1.0", Type: "rule",
		ContentHash: "sha256:def", ArtifactRevision: "1970-01-01T00:00:00.000000Z",
		Frontmatter: "---\nname: rule\n---\n",
	})
	if want := "sha256:" + sha256Hex(empty); got != want {
		t.Errorf("DeliveryHash (version 3, empty layer) = %q, want %q", got, want)
	}
}

// Spec: §4.7.10 — version 2 frames no layer, so a record of version 2 hashes
// the same whatever layer it names, and the version 3 record of the same
// values differs from it and from the version 3 record of another layer.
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

// Spec: §4.7.10 — the framing keeps the version 3 serialization injective
// across the boundaries the layer adds.
func TestDeliveryHash_Version3RepartitioningChangesTheDigest(t *testing.T) {
	t.Parallel()
	base := DeliveryRecord{RecordVersion: DeliveryRecordV3, ID: "a/b", Layer: "L", Version: "1.0.0", Type: "skill"}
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
}
