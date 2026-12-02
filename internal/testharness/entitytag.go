package testharness

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// EntityTag returns the §7.2 entity tag of a load_artifact response that
// serves a version with contentHash, the serving layer layerID (empty for a
// row that records none), and the ingest time revision, with a delivery record
// of recordVersion and no overrides or attestation member. Tests build the
// tag they expect from the spec formula with it rather than from the
// registry's own code.
func EntityTag(contentHash, layerID, revision string, recordVersion int) string {
	str := func(v string) *string {
		if v == "" {
			return nil
		}
		return &v
	}
	members := struct {
		DeliveryRecord     int      `json:"delivery_record"`
		Layer              *string  `json:"layer"`
		ArtifactRevision   *string  `json:"artifact_revision"`
		Overrides          []string `json:"overrides"`
		Attestations       []string `json:"attestations"`
		AttestationOutcome *string  `json:"attestation_outcome"`
	}{DeliveryRecord: recordVersion, Layer: str(layerID), ArtifactRevision: str(revision)}
	b, _ := json.Marshal(members)
	sum := sha256.Sum256(b)
	return `"` + contentHash + "+" + hex.EncodeToString(sum[:])[:32] + `"`
}
