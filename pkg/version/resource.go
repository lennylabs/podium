package version

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
)

// ErrLinkedHashMismatch signals that a fetched or decoded resource body does
// not match the content hash or the content digest its link or batch
// reference carries. It carries no §6.10 code; each caller wraps it with the
// code its surface returns.
var ErrLinkedHashMismatch = errors.New("content hash mismatch")

// ResourceDigest returns "sha256:" followed by the lowercase hexadecimal
// SHA-256 digest of body, the form a resource content hash takes in the
// §4.7.10 delivery record and on a link object.
// Spec: §4.7.10
func ResourceDigest(body []byte) string {
	sum := sha256.Sum256(body)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ResourceContentDigest returns "sha384:" followed by the lowercase
// hexadecimal SHA-384 digest of body, the form a resource content digest takes
// in a version 3 delivery record and in the content_digest member of a link
// object or batch reference.
// Spec: §4.7.10
func ResourceContentDigest(body []byte) string {
	sum := sha512.Sum384(body)
	return "sha384:" + hex.EncodeToString(sum[:])
}

// ResourceHashes builds the resource content hash map of a §4.7.10 delivery
// record. Every path in either map appears in the result. A path that
// linkHashes contains takes that value even when it is empty, and every other
// path takes the digest of its body.
//
// The membership test is deliberate. Falling back to the digest of the
// fetched body when a link's content_hash is empty would frame a hash the
// registry never attested, so a record that §4.7.10 step 5 frames with the
// empty value, and that the SDKs refuse, would verify here.
// Spec: §4.7.10
func ResourceHashes(bodies map[string][]byte, linkHashes map[string]string) map[string]string {
	return resourceMap(bodies, linkHashes, ResourceDigest)
}

// ResourceDigests builds the resource content digest map of a version 3
// delivery record by the membership rule of ResourceHashes: a path that
// linkDigests contains takes that value even when it is empty, and every
// other path takes the SHA-384 digest of its body.
// Spec: §4.7.10
func ResourceDigests(bodies map[string][]byte, linkDigests map[string]string) map[string]string {
	return resourceMap(bodies, linkDigests, ResourceContentDigest)
}

// resourceMap applies the shared membership rule with the digest function of
// one resource value.
func resourceMap(bodies map[string][]byte, links map[string]string, digest func([]byte) string) map[string]string {
	out := make(map[string]string, len(bodies)+len(links))
	for path, body := range bodies {
		out[path] = digest(body)
	}
	for path, value := range links {
		out[path] = value
	}
	return out
}

// CheckLinked applies the §4.7.10 step 6 check to one body: it compares the
// SHA-256 value of body with wantHash and the SHA-384 value with wantDigest,
// each as exact strings. An empty value is not checked on its own, because the
// record frames the empty value and the delivery-hash comparison refuses it. A
// version 2 response carries no content digest, so its callers pass an empty
// wantDigest.
// Spec: §4.7.10
func CheckLinked(body []byte, wantHash, wantDigest string) error {
	if wantHash != "" {
		if got := ResourceDigest(body); got != wantHash {
			return fmt.Errorf("%w: got %s want %s", ErrLinkedHashMismatch, got, wantHash)
		}
	}
	if wantDigest != "" {
		if got := ResourceContentDigest(body); got != wantDigest {
			return fmt.Errorf("%w: content digest: got %s want %s", ErrLinkedHashMismatch, got, wantDigest)
		}
	}
	return nil
}
