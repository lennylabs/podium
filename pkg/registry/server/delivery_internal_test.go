package server

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/version"
)

// specTag computes the §7.2 entity tag from the literal JSON object the spec
// text describes, independently of responseFingerprint.
func specTag(contentHash, members string) string {
	sum := sha256.Sum256([]byte(members))
	return `"` + contentHash + "+" + hex.EncodeToString(sum[:])[:32] + `"`
}

// Spec: §7.2 (Response caching) — the entity tag is the content hash followed
// by `+` and the first 32 hexadecimal digits of the SHA-256 digest of the JSON
// object of delivery_record, layer, artifact_revision, overrides,
// attestations, and attestation_outcome, in that order, with a member the
// response omits as null. A result with no content hash carries no tag.
func TestValidatorFor_IsTheSpecEntityTag(t *testing.T) {
	t.Parallel()
	const h = "sha256:abc"
	res := &core.LoadArtifactResult{ContentHash: h, Layer: "team-finance", ArtifactRevision: "2025-01-01T00:00:00.000000Z"}
	want := specTag(h, `{"delivery_record":2,"layer":"team-finance","artifact_revision":"2025-01-01T00:00:00.000000Z","overrides":null,"attestations":null,"attestation_outcome":null}`)
	if got := validatorFor(res, version.DeliveryRecordV2); got != want {
		t.Errorf("version 2 tag = %s, want %s", got, want)
	}
	want3 := specTag(h, `{"delivery_record":3,"layer":"team-finance","artifact_revision":"2025-01-01T00:00:00.000000Z","overrides":null,"attestations":null,"attestation_outcome":null}`)
	if got := validatorFor(res, version.DeliveryRecordV3); got != want3 {
		t.Errorf("version 3 tag = %s, want %s", got, want3)
	}
	// A row that records no layer omits the member, which the tag reads as
	// null, and an empty attestation list is omitted as well.
	bare := &core.LoadArtifactResult{ContentHash: h, ArtifactRevision: "1970-01-01T00:00:00.000000Z", Attestations: []core.AttestationReference{}}
	wantBare := specTag(h, `{"delivery_record":2,"layer":null,"artifact_revision":"1970-01-01T00:00:00.000000Z","overrides":null,"attestations":null,"attestation_outcome":null}`)
	if got := validatorFor(bare, version.DeliveryRecordV2); got != wantBare {
		t.Errorf("tag of a row with no layer = %s, want %s", got, wantBare)
	}
	if got := validatorFor(&core.LoadArtifactResult{}, version.DeliveryRecordV2); got != "" {
		t.Errorf("validatorFor with no content hash = %q, want empty", got)
	}
}

// Spec: §4.7.10 — the delivery record frames the load result's artifact
// revision, so the served delivery_hash covers the served artifact_revision.
func TestDeliveryRecordOf_FramesTheArtifactRevision(t *testing.T) {
	t.Parallel()
	res := &core.LoadArtifactResult{ID: "team/x", ArtifactRevision: "2026-01-02T03:04:05.000006Z"}
	if got := deliveryRecordOf(res, version.DeliveryRecordV2).ArtifactRevision; got != res.ArtifactRevision {
		t.Errorf("ArtifactRevision = %q, want %q", got, res.ArtifactRevision)
	}
	other := *res
	other.ArtifactRevision = "2026-01-02T03:04:05.000007Z"
	if version.DeliveryHash(deliveryRecordOf(res, version.DeliveryRecordV2)) == version.DeliveryHash(deliveryRecordOf(&other, version.DeliveryRecordV2)) {
		t.Error("two revisions produced one delivery hash")
	}
}

// Spec: §4.7.10 — a version 3 record frames the serving layer, so the
// delivery hashes of two copies that differ only in their layer differ under
// version 3 and agree under version 2.
func TestDeliveryRecordOf_Version3FramesTheLayer(t *testing.T) {
	t.Parallel()
	a := &core.LoadArtifactResult{ID: "team/x", Layer: "team-finance", ContentHash: "sha256:c"}
	b := *a
	b.Layer = "alice-personal"
	if rec := deliveryRecordOf(a, version.DeliveryRecordV3); rec.Layer != "team-finance" || rec.RecordVersion != version.DeliveryRecordV3 {
		t.Errorf("record = %+v, want layer team-finance at version 3", rec)
	}
	if version.DeliveryHash(deliveryRecordOf(a, version.DeliveryRecordV3)) == version.DeliveryHash(deliveryRecordOf(&b, version.DeliveryRecordV3)) {
		t.Error("two layers produced one version 3 delivery hash")
	}
}

// Spec: §4.7.10, §7.2 (Record fields) — a version 3 or version 4 record
// frames the admitted content digest and each resource content digest.
func TestDeliveryRecordOf_Version3FramesTheDigests(t *testing.T) {
	t.Parallel()
	res := &core.LoadArtifactResult{
		ID: "team/x", ContentHash: "sha256:c", ContentDigest: "sha384:cd",
		Resources:       []store.ResourceRef{{Path: "a.md", ContentHash: "sha256:a"}, {Path: "b.md", ContentHash: "sha256:b"}},
		ResourceDigests: map[string]string{"a.md": "sha384:a", "b.md": "sha384:b"},
	}
	v3 := deliveryRecordOf(res, version.DeliveryRecordV3)
	if v3.ContentDigest != "sha384:cd" || v3.ResourceDigests["a.md"] != "sha384:a" || v3.ResourceDigests["b.md"] != "sha384:b" {
		t.Errorf("version 3 record = %+v", v3)
	}
	if v4 := deliveryRecordOf(res, version.DeliveryRecordV4); v4.ContentDigest != "sha384:cd" || v4.ResourceDigests["b.md"] != "sha384:b" {
		t.Errorf("version 4 record = %+v", v4)
	}
}

// Spec: §7.6.2 (Wire format) — a batch request decodes whatever its
// delivery_record holds, and a body that is not JSON or whose members have
// the wrong type is refused.
func TestDecodeBatchLoadRequest(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		`{"ids":["a"],"delivery_record":3}`,
		`{"ids":["a"],"delivery_record":"4"}`,
		`{"ids":["a"],"delivery_record":[2]}`,
		`{"ids":["a"]} trailing`,
	} {
		if req, err := decodeBatchLoadRequest(strings.NewReader(body)); err != nil || len(req.IDs) != 1 {
			t.Errorf("%s: %+v, %v", body, req, err)
		}
	}
	for _, body := range []string{`{"ids":`, `{"ids":"a"}`} {
		if _, err := decodeBatchLoadRequest(strings.NewReader(body)); err == nil {
			t.Errorf("%s: decoded, want a refusal", body)
		}
	}
}
