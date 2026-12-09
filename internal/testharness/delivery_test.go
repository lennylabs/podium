package testharness

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"testing"

	"github.com/lennylabs/podium/pkg/version"
)

// Spec: §4.7.10 — SealDelivery frames the served fields as a version 3
// record, decodes base64 inline resources, takes each large resource's
// digests from its link, and writes and frames the epoch revision and the
// delivery_record member for a stub that names neither.
func TestSealDelivery_FramesTheServedRecord(t *testing.T) {
	t.Parallel()
	blob := []byte{0x00, 0xff}
	sum := sha256.Sum256(blob)
	got := SealDelivery(map[string]any{
		"id": "team/x", "version": "1.0.0", "type": "agent", "content_hash": "sha256:c",
		"sensitivity": "low", "frontmatter": "fm", "manifest_body": "body",
		"resources":        map[string]string{"bin": base64.StdEncoding.EncodeToString(blob)},
		"resources_base64": true,
		"large_resources":  map[string]any{"big": map[string]any{"content_hash": "sha256:big"}},
	})
	const epoch = "1970-01-01T00:00:00.000000Z"
	if got["artifact_revision"] != epoch {
		t.Errorf("artifact_revision = %v, want %s", got["artifact_revision"], epoch)
	}
	want := version.DeliveryHash(version.DeliveryRecord{
		RecordVersion: version.DeliveryRecordV3,
		ID:            "team/x", Version: "1.0.0", Type: "agent", ContentHash: "sha256:c",
		Sensitivity: "low", ArtifactRevision: epoch, Frontmatter: "fm", ManifestBody: "body",
		Resources:       map[string]string{"bin": "sha256:" + hex.EncodeToString(sum[:]), "big": "sha256:big"},
		ResourceDigests: map[string]string{"bin": version.ResourceContentDigest(blob), "big": ""},
	})
	if got["delivery_record"] != version.DeliveryRecordV3 {
		t.Errorf("delivery_record = %v, want 3", got["delivery_record"])
	}
	if got["delivery_hash"] != want {
		t.Errorf("delivery_hash = %v, want %s", got["delivery_hash"], want)
	}
}

// Spec: §4.7.10 — a stub that names its artifact_revision keeps it, and the
// sealed hash frames that value.
func TestSealDelivery_FramesAnExplicitRevision(t *testing.T) {
	t.Parallel()
	const rev = "2026-01-02T03:04:05.000006Z"
	got := SealDelivery(map[string]any{
		"id": "team/x", "version": "1.0.0", "type": "agent", "content_hash": "sha256:c",
		"artifact_revision": rev, "frontmatter": "fm", "manifest_body": "body",
	})
	if got["artifact_revision"] != rev {
		t.Errorf("artifact_revision = %v, want %s", got["artifact_revision"], rev)
	}
	want := version.DeliveryHash(version.DeliveryRecord{
		ID: "team/x", Version: "1.0.0", Type: "agent", ContentHash: "sha256:c",
		ArtifactRevision: rev, Frontmatter: "fm", ManifestBody: "body",
		Resources: map[string]string{},
	})
	if got["delivery_hash"] != want {
		t.Errorf("delivery_hash = %v, want %s", got["delivery_hash"], want)
	}
}

// Spec: §7.2 (Delivery record version) — the stub negotiates as a 0.8.0
// registry does: a header from 3 to 2147483647, spaces and tabs around it
// allowed, selects version 3, and every other value, an absent header and
// repeated lines included, leaves a version 2 record, which SealDelivery
// writes with no delivery_record member and a sha256: placeholder hash.
func TestNegotiateDelivery_FollowsTheRegistryRule(t *testing.T) {
	t.Parallel()
	for value, v3 := range map[string]bool{
		"3": true, "4": true, "2147483647": true, " 3\t": true,
		"": false, "2": false, "03": false, "2147483648": false, "4, 3": false,
	} {
		header := http.Header{}
		if value != "" {
			header.Set("X-Podium-Delivery-Record", value)
		}
		got := SealDelivery(NegotiateDelivery(header, map[string]any{"id": "team/x"}, "team"))
		if _, ok := got["delivery_record"]; ok != v3 {
			t.Errorf("header %q: delivery_record present = %v, want %v", value, ok, v3)
		}
		if got["layer"] != "team" {
			t.Errorf("header %q: layer = %v, want team", value, got["layer"])
		}
		if hash, _ := got["delivery_hash"].(string); (hash[:7] == "sha384:") != v3 {
			t.Errorf("header %q: delivery_hash = %q", value, hash)
		}
	}
	repeated := http.Header{}
	repeated.Add("X-Podium-Delivery-Record", "3")
	repeated.Add("X-Podium-Delivery-Record", "4")
	if got := SealDelivery(NegotiateDelivery(repeated, map[string]any{"id": "team/x"}, "team")); got["delivery_record"] != nil {
		t.Errorf("repeated lines: delivery_record %v, want a version 2 record", got["delivery_record"])
	}
}
