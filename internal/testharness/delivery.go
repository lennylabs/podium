package testharness

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/lennylabs/podium/pkg/version"
)

// SealDelivery sets delivery_hash on a stub load_artifact response to the
// §4.7.10 digest of the record it serves, and returns fields. The record is
// read from the response as a consumer reconstitutes it: the id, version,
// type, content_hash, sensitivity, artifact_revision, frontmatter,
// manifest_body, and skill_raw fields; each inline resource's digest over its bytes (decoded when
// resources_base64 is set); and each large resource's link content_hash. A
// version 3 record also frames the content_digest member, each large
// resource's link content_digest, and each inline resource's SHA-384 digest;
// a stub that serves no content_digest frames the empty value, which a
// consumer frames alike. A
// stub seals the untampered response and then alters the one field its test
// describes. A response that delivers its manifest document by
// manifest_body_url is sealed before the document moves to the link.
//
// A stub that names no artifact_revision is served the epoch, the value the
// registry serves for a version with no recorded ingest time, so every sealed
// stub frames the revision it serves. A response whose delivery_record is the
// number 3 or 4 is sealed as a record of that version, which frames its
// layer member.
func SealDelivery(fields map[string]any) map[string]any {
	if _, ok := fields["artifact_revision"]; !ok {
		fields["artifact_revision"] = version.FormatArtifactRevision(time.Time{})
	}
	fields["delivery_hash"] = version.DeliveryHash(deliveryRecordOf(fields))
	return fields
}

// NegotiateDelivery applies the §7.2 record version negotiation of a 0.8.0
// registry to a stub load_artifact response: a request whose
// X-Podium-Delivery-Record selects version 3 under
// version.RequestedRecordVersion, which is any value from 3 to 2147483647, is
// answered with delivery_record 3 and the layer member, which SealDelivery
// then frames. Every other request leaves
// the response a version 2 record, as a registry before 0.8.0 serves every
// request.
func NegotiateDelivery(header http.Header, fields map[string]any, layer string) map[string]any {
	if version.RequestedRecordVersionLines(header.Values("X-Podium-Delivery-Record")) == version.DeliveryRecordV3 {
		fields["delivery_record"] = version.DeliveryRecordV3
		if layer != "" {
			fields["layer"] = layer
		}
	}
	return fields
}

// deliveryRecordOf reads the delivery record from a load_artifact response
// map. It round-trips the map through JSON so a caller may build it from any
// JSON-compatible values.
func deliveryRecordOf(fields map[string]any) version.DeliveryRecord {
	var resp struct {
		RecordVersion  int               `json:"delivery_record"`
		Layer          string            `json:"layer"`
		ID             string            `json:"id"`
		Version        string            `json:"version"`
		Type           string            `json:"type"`
		ContentHash    string            `json:"content_hash"`
		ContentDigest  string            `json:"content_digest"`
		Sensitivity    string            `json:"sensitivity"`
		Revision       string            `json:"artifact_revision"`
		Frontmatter    string            `json:"frontmatter"`
		ManifestBody   string            `json:"manifest_body"`
		SkillRaw       string            `json:"skill_raw"`
		Resources      map[string]string `json:"resources"`
		ResourcesB64   bool              `json:"resources_base64"`
		LargeResources map[string]struct {
			ContentHash   string `json:"content_hash"`
			ContentDigest string `json:"content_digest"`
		} `json:"large_resources"`
	}
	b, _ := json.Marshal(fields)
	_ = json.Unmarshal(b, &resp)
	rec := version.DeliveryRecord{
		ID: resp.ID, Version: resp.Version, Type: resp.Type,
		ContentHash: resp.ContentHash, Sensitivity: resp.Sensitivity, ArtifactRevision: resp.Revision,
		Frontmatter: resp.Frontmatter, ManifestBody: resp.ManifestBody, SkillRaw: resp.SkillRaw,
		Resources: map[string]string{},
	}
	v3 := version.FramesLayer(resp.RecordVersion)
	if v3 {
		rec.RecordVersion, rec.Layer = resp.RecordVersion, resp.Layer
		rec.ContentDigest, rec.ResourceDigests = resp.ContentDigest, map[string]string{}
	}
	for path, body := range resp.Resources {
		raw := []byte(body)
		if dec, err := base64.StdEncoding.DecodeString(body); err == nil && resp.ResourcesB64 {
			raw = dec
		}
		rec.Resources[path] = version.ResourceDigest(raw)
		if v3 {
			rec.ResourceDigests[path] = version.ResourceContentDigest(raw)
		}
	}
	for path, link := range resp.LargeResources {
		rec.Resources[path] = link.ContentHash
		if v3 {
			rec.ResourceDigests[path] = link.ContentDigest
		}
	}
	return rec
}

// LaterRecordVersion is the delivery record version that a registry stub of a
// later release serves, one above the highest version this build implements.
const LaterRecordVersion = version.DeliveryRecordImplemented + 1

// LaterReleaseRecord rewrites a sealed stub load_artifact response or batch
// entry as a registry of a later release would serve it under a record
// version this build does not implement: delivery_record names
// LaterRecordVersion, delivery_hash carries a digest tag that no record
// version of this build uses, content_hash holds an object rather than a
// string, and the record carries a member that no record version of this
// build defines. A consumer of this build refuses it with
// materialize.record_version_unsupported before it reads any other member,
// so none of these values reaches a later step, and a consumer that reads
// content_hash first fails the test rather than passing it. It returns
// fields.
//
// Spec: §4.7.10 (Record version changes, Verification procedure step 2)
func LaterReleaseRecord(fields map[string]any) map[string]any {
	fields["delivery_record"] = LaterRecordVersion
	fields["delivery_hash"] = "sha512:" + strings.Repeat("ab", 64)
	fields["content_hash"] = map[string]any{"sha512": strings.Repeat("cd", 64)}
	fields["record_extensions"] = map[string]any{"signature_algorithm": "ml-dsa-87"}
	return fields
}

// OtherSerializationContentHash returns a content_hash and a content digest
// in the served forms, sha256: and sha384:, computed over a serialization of
// the artifact's files other than the one this build computes. A registry
// whose canonical serialization changed serves such values, and a stub that
// seals a record with them shows that no consumer recomputes either value
// from a response.
//
// Spec: §4.7.10 (Record version changes)
func OtherSerializationContentHash(files ...string) (contentHash, contentDigest string) {
	joined := []byte("podium/other-serialization\x00" + strings.Join(files, "\x00"))
	return version.ResourceDigest(joined), version.ResourceContentDigest(joined)
}
