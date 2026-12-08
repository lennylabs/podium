package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/version"
)

// v3Cached returns a sealed version 3 record of team/x with one inline
// resource, carrying the content digest the registry serves.
func v3Cached() loadArtifactResponse {
	rec := cachedRecord("team/x", "---\ntype: agent\nversion: 1.0.0\n---\n", "body\n", map[string]string{"a.md": "a\n"})
	rec.RecordVersion, rec.Layer = version.DeliveryRecordV3, "team-finance"
	rec.ContentDigest = stubContentDigest(rec)
	return sealDelivery(rec)
}

// Spec: §6.5 (Content cache), §4.7.10 — a verified version 3 record cached
// through cacheVerifiedRecord keeps its content digest, so a cache-served load
// frames it and passes the delivery check; a version 3 record whose directory
// carries no content digest, which a build that framed version 3 with SHA-256
// wrote, is a cache miss rather than a record the check refuses.
func TestCache_Version3RecordKeepsItsContentDigest(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, &config{harness: "none"})
	s.cfg.cacheDir = s.cache.dir
	rec := v3Cached()
	if err := checkDeliveryHash(rec); err != nil {
		t.Fatalf("fixture does not verify: %v", err)
	}
	if err := s.cacheVerifiedRecord(rec); err != nil {
		t.Fatalf("cacheVerifiedRecord: %v", err)
	}
	ref := copyRefOf(rec)
	got, err := s.loadCopyFromCache(rec.ContentHash, ref, rec.ID, rec.DeliveryHash, nil)
	if err != nil {
		t.Fatalf("loadCopyFromCache: %v", err)
	}
	if got.ContentDigest != rec.ContentDigest || !strings.HasPrefix(got.DeliveryHash, "sha384:") {
		t.Fatalf("cached record digest %q hash %q, want %q and a sha384: hash", got.ContentDigest, got.DeliveryHash, rec.ContentDigest)
	}
	if err := checkDeliveryHash(*got); err != nil {
		t.Fatalf("cache-served record fails its delivery check: %v", err)
	}

	dir := filepath.Join(s.cache.dir, sanitizeHash(rec.ContentHash), "delivery",
		deliverySegment(ref, rec.ID), recordName(rec.DeliveryHash, nil))
	for _, emptied := range []bool{true, false} {
		if emptied {
			if err := os.WriteFile(filepath.Join(dir, "content_digest"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		} else if err := os.Remove(filepath.Join(dir, "content_digest")); err != nil {
			t.Fatal(err)
		}
		if _, err := s.loadCopyFromCache(rec.ContentHash, ref, rec.ID, rec.DeliveryHash, nil); err == nil {
			t.Errorf("a version 3 record without a content digest (emptied=%v) was served from the cache", emptied)
		}
	}
}

// Spec: §6.5 (Content cache), §4.7.10 — every version 3 rule applies to
// version 4: a verified version 4 record is cached under the layer it frames,
// keeps its record version and content digest, and a cache-served load
// reproduces its version 4 delivery hash; a directory whose record_version
// names another value is a miss.
func TestCache_Version4RecordKeepsItsVersion(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, &config{harness: "none"})
	s.cfg.cacheDir = s.cache.dir
	rec := v3Cached()
	rec.RecordVersion = version.DeliveryRecordV4
	rec = sealDelivery(rec)
	if err := checkDeliveryHash(rec); err != nil {
		t.Fatalf("fixture does not verify: %v", err)
	}
	if err := s.cacheVerifiedRecord(rec); err != nil {
		t.Fatalf("cacheVerifiedRecord: %v", err)
	}
	ref := copyRefOf(rec)
	if ref != version.EncodeLayerRef("team-finance") {
		t.Errorf("copy reference = %q, want the framed layer", ref)
	}
	got, err := s.loadCopyFromCache(rec.ContentHash, ref, rec.ID, rec.DeliveryHash, nil)
	if err != nil {
		t.Fatalf("loadCopyFromCache: %v", err)
	}
	if got.RecordVersion != version.DeliveryRecordV4 || got.Layer != "team-finance" || got.ContentDigest != rec.ContentDigest {
		t.Fatalf("cached record = version %d layer %q digest %q", got.RecordVersion, got.Layer, got.ContentDigest)
	}
	if err := checkDeliveryHash(*got); err != nil {
		t.Fatalf("cache-served record fails its delivery check: %v", err)
	}
	dir := filepath.Join(s.cache.dir, sanitizeHash(rec.ContentHash), "delivery",
		deliverySegment(ref, rec.ID), recordName(rec.DeliveryHash, nil))
	if err := os.WriteFile(filepath.Join(dir, "record_version"), []byte("5"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.loadCopyFromCache(rec.ContentHash, ref, rec.ID, rec.DeliveryHash, nil); err == nil || !strings.Contains(err.Error(), "is not 2, 3, or 4") {
		t.Errorf("a directory naming record version 5 = %v, want a miss", err)
	}
}

// Spec: §6.5 (Content cache) — a version 2 record carries no content digest,
// and its directory holds an empty content_digest file that the reader
// accepts.
func TestCache_Version2RecordHasNoContentDigest(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, &config{harness: "none"})
	s.cfg.cacheDir = s.cache.dir
	rec := cachedRecord("team/y", "---\ntype: agent\nversion: 1.0.0\n---\n", "body\n", nil)
	rec.ContentDigest = "sha384:ignored"
	rec = sealDelivery(rec)
	if err := s.cacheVerifiedRecord(rec); err != nil {
		t.Fatalf("cacheVerifiedRecord: %v", err)
	}
	got, err := s.loadCopyFromCache(rec.ContentHash, copyRefOf(rec), rec.ID, rec.DeliveryHash, nil)
	if err != nil {
		t.Fatalf("loadCopyFromCache: %v", err)
	}
	if got.ContentDigest != "" {
		t.Errorf("a version 2 record was cached with content digest %q", got.ContentDigest)
	}
}

// Spec: §4.7.10 — the MCP server frames a large resource's link content
// digest by membership, an empty one included, after fetchLargeResources has
// merged the fetched body into the inline map, so an emptied link digest
// fails the delivery-hash comparison rather than framing the digest of the
// fetched body.
func TestDeliveryRecordOf_LinkContentDigestWinsOverTheFetchedBody(t *testing.T) {
	t.Parallel()
	body := "large body\n"
	resp := loadArtifactResponse{
		RecordVersion: version.DeliveryRecordV3, ID: "team/x", ContentDigest: "sha384:cd",
		Resources: map[string]string{"big.bin": body, "a.md": "a\n"},
		LargeResources: map[string]largeResourceLink{
			"big.bin": {URL: "https://objects.acme.com/big.bin", ContentHash: version.ResourceDigest([]byte(body))},
		},
	}
	rec := deliveryRecordOf(resp)
	want := map[string]string{"big.bin": "", "a.md": version.ResourceContentDigest([]byte("a\n"))}
	if rec.ResourceDigests["big.bin"] != want["big.bin"] || rec.ResourceDigests["a.md"] != want["a.md"] || rec.ContentDigest != "sha384:cd" {
		t.Fatalf("record digests = %q %v, want sha384:cd %v", rec.ContentDigest, rec.ResourceDigests, want)
	}
	v2 := resp
	v2.RecordVersion = version.DeliveryRecordV2
	if r := deliveryRecordOf(v2); r.ContentDigest != "" || r.ResourceDigests != nil {
		t.Fatalf("a version 2 record framed digests: %+v", r)
	}
}

// Spec: §4.7.10 step 6 — a fetched large resource whose SHA-256 value
// matches its link and whose SHA-384 value differs from the link's content
// digest is refused with materialize.content_hash_mismatch.
func TestFetchFailure_ContentDigestMismatch(t *testing.T) {
	t.Parallel()
	body := []byte("large body\n")
	err := version.CheckLinked(body, version.ResourceDigest(body), version.ResourceContentDigest([]byte("other")))
	if !errors.Is(err, version.ErrLinkedHashMismatch) {
		t.Fatalf("CheckLinked = %v", err)
	}
	if got := fetchFailure(err).Error(); !strings.HasPrefix(got, "materialize.content_hash_mismatch") {
		t.Fatalf("fetchFailure = %q, want materialize.content_hash_mismatch", got)
	}
}
