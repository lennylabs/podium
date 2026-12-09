package testharness

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lennylabs/podium/pkg/version"
)

// SealDelivery sets delivery_hash on a stub load_artifact response to the
// §4.7.10 digest of the record it serves, and returns fields. The record is
// read from the response as a consumer reconstitutes it: the id, layer,
// version, type, content_hash, content_digest, sensitivity,
// artifact_revision, frontmatter, manifest_body, and skill_raw fields; each
// inline resource's SHA-256 and SHA-384 digests over its bytes (decoded when
// resources_base64 is set); and each large resource's link content_hash and
// content_digest. A stub that serves no content_digest frames the empty
// value, which a consumer frames alike. A stub seals the untampered response
// and then alters the one field its test describes. A response that delivers
// its manifest document by manifest_body_url is sealed before the document
// moves to the link.
//
// A stub that names no artifact_revision is served the epoch, the value the
// registry serves for a version with no recorded ingest time. A stub that
// names no delivery_record serves version 3, as a registry of this release
// whose signing key is not an ML-DSA-87 key does; one whose delivery_record
// is 4 is sealed under the version 4 tag. A stub whose delivery_record is
// nil, as NegotiateDelivery leaves a request a 0.8.0 registry answers with
// version 2, is rewritten by Version2Record.
func SealDelivery(fields map[string]any) map[string]any {
	if _, ok := fields["artifact_revision"]; !ok {
		fields["artifact_revision"] = version.FormatArtifactRevision(time.Time{})
	}
	v, ok := fields["delivery_record"]
	if ok && v == nil {
		return Version2Record(fields)
	}
	if !ok {
		fields["delivery_record"] = version.DeliveryRecordV3
	}
	fields["delivery_hash"] = version.DeliveryHash(deliveryRecordOf(fields))
	return fields
}

// Version2Record rewrites a stub load_artifact response or batch entry as a
// registry before 0.9.0 serves a version 2 record to a request that does not
// select version 3: no delivery_record, no content_digest at the top level or
// in a link, and a sha256: delivery hash. Every consumer of this release
// refuses such a body at §4.7.10 step 2, before it reads the hash, so the
// hash is a well-formed placeholder rather than the version 2 digest.
func Version2Record(fields map[string]any) map[string]any {
	if _, ok := fields["artifact_revision"]; !ok {
		fields["artifact_revision"] = version.FormatArtifactRevision(time.Time{})
	}
	delete(fields, "delivery_record")
	delete(fields, "content_digest")
	if large, ok := fields["large_resources"].(map[string]any); ok {
		for _, l := range large {
			if link, ok := l.(map[string]any); ok {
				delete(link, "content_digest")
			}
		}
	}
	fields["delivery_hash"] = "sha256:" + strings.Repeat("0", 64)
	return fields
}

// NegotiateDelivery applies the §7.2 record version negotiation of a 0.8.0
// registry to a stub load_artifact response: a request whose
// X-Podium-Delivery-Record holds a decimal integer from 3 to 2147483647 is
// answered with a version 3 record that frames layer, which SealDelivery then
// seals; every other request is answered with a version 2 record, which
// SealDelivery leaves as Version2Record writes it.
func NegotiateDelivery(header http.Header, fields map[string]any, layer string) map[string]any {
	if layer != "" {
		fields["layer"] = layer
	}
	if lines := header.Values("X-Podium-Delivery-Record"); len(lines) == 1 && selects080Version3(lines[0]) {
		fields["delivery_record"] = version.DeliveryRecordV3
		return fields
	}
	fields["delivery_record"] = nil
	return fields
}

// selects080Version3 is the 0.8.0 reading of one X-Podium-Delivery-Record
// field line: a decimal integer with no sign and no leading zero, from 3 to
// 2147483647, apart from surrounding spaces and tabs.
func selects080Version3(v string) bool {
	v = strings.Trim(v, " \t")
	if v == "" || (v[0] == '0' && len(v) > 1) || strings.TrimLeft(v, "0123456789") != "" {
		return false
	}
	n, err := strconv.ParseInt(v, 10, 64)
	return err == nil && n >= version.DeliveryRecordV3 && n <= version.DeliveryRecordMax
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
		RecordVersion: resp.RecordVersion, Layer: resp.Layer,
		ID: resp.ID, Version: resp.Version, Type: resp.Type,
		ContentHash: resp.ContentHash, ContentDigest: resp.ContentDigest,
		Sensitivity: resp.Sensitivity, ArtifactRevision: resp.Revision,
		Frontmatter: resp.Frontmatter, ManifestBody: resp.ManifestBody, SkillRaw: resp.SkillRaw,
		Resources: map[string]string{}, ResourceDigests: map[string]string{},
	}
	for path, body := range resp.Resources {
		raw := []byte(body)
		if dec, err := base64.StdEncoding.DecodeString(body); err == nil && resp.ResourcesB64 {
			raw = dec
		}
		rec.Resources[path] = version.ResourceDigest(raw)
		rec.ResourceDigests[path] = version.ResourceContentDigest(raw)
	}
	for path, link := range resp.LargeResources {
		rec.Resources[path] = link.ContentHash
		rec.ResourceDigests[path] = link.ContentDigest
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
