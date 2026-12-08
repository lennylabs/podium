package vectors_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"sort"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/version"
)

// This file holds the cases of the SHA-384 digests a version 3 delivery
// record frames: the content digest, each resource content digest, the
// sha384: delivery hash, and the registry-managed envelope rule that accepts
// exactly sha256: and sha384: values.

// recordStream returns the §4.7.10 canonical serialization of rec, built from
// the spec text rather than from version.DeliveryHash: the framed tag of the
// record version, the scalar values in their order, and per resource in
// byte-wise path order its path, its content hash, and, in version 3, its
// content digest. The wrong-algorithm cases hash it with the digest the other
// record version uses.
func recordStream(rec version.DeliveryRecord) []byte {
	v3 := rec.RecordVersion == version.DeliveryRecordV3
	vals := []string{"podium/delivery-record/2", rec.ID, rec.Version, rec.Type, rec.ContentHash}
	if v3 {
		vals = []string{"podium/delivery-record/3", rec.ID, rec.Layer, rec.Version, rec.Type, rec.ContentHash, rec.ContentDigest}
	}
	vals = append(vals, rec.Sensitivity, rec.ArtifactRevision, rec.Frontmatter, rec.ManifestBody, rec.SkillRaw)
	paths := make([]string, 0, len(rec.Resources))
	for p := range rec.Resources {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		vals = append(vals, p, rec.Resources[p])
		if v3 {
			vals = append(vals, rec.ResourceDigests[p])
		}
	}
	var b bytes.Buffer
	for _, v := range vals {
		version.WriteFramed(&b, []byte(v))
	}
	return b.Bytes()
}

// sha256Of and sha384Of return the tagged hex digest of b.
func sha256Of(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func sha384Of(b []byte) string {
	sum := sha512.Sum384(b)
	return "sha384:" + hex.EncodeToString(sum[:])
}

// TestRecordStream_MatchesDeliveryHash pins recordStream to the library, so a
// wrong-algorithm case differs from the served hash in its algorithm alone.
//
// Spec: §4.7.10
func TestRecordStream_MatchesDeliveryHash(t *testing.T) {
	t.Parallel()
	for _, rec := range []version.DeliveryRecord{
		withInline(rule("stream-v2"), map[string]string{"a.md": "a\n", "b.md": "b\n"}).rec,
		withInline(v3(rule("stream-v3"), "team-finance"), map[string]string{"a.md": "a\n", "b.md": "b\n"}).rec,
	} {
		want := sha256Of(recordStream(rec))
		if rec.RecordVersion == version.DeliveryRecordV3 {
			want = sha384Of(recordStream(rec))
		}
		if got := version.DeliveryHash(rec); got != want {
			t.Errorf("%s: DeliveryHash = %s, the spec serialization hashes to %s", rec.ID, got, want)
		}
	}
}

// underHash returns an edit that serves hash, signed with the vector key, as
// the body's delivery_hash.
func underHash(hash string) func(object) object {
	return func(o object) object {
		env, err := sign.RegistryManagedKey{PrivateKey: sign.PrivateKey(privateKey(seedAHex))}.Sign(context.Background(), hash)
		if err != nil {
			panic("vectors: sign " + hash + ": " + err.Error())
		}
		return o.set("delivery_hash", str(hash)).set("delivery_signature", str(env))
	}
}

// v3Link returns a version 3 large-resource link serving body under its true
// content hash and content digest.
func v3Link(path, body string) link {
	return link{url: objectURL(path), hash: digest(body), digest: digest384(body), body: body}
}

// v3ManifestSpec serves doc by a version 3 manifest_body_url link that
// carries the document's content hash and content digest.
func v3ManifestSpec(typ, name, doc, body string) loadSpec {
	s := manifestSpec(typ, name, doc, body, true)
	s.rec = v3(s.rec, "team-finance")
	s.manifest.digest = digest384(doc)
	return s
}

// digestCases are the responses cases of the version 3 digests.
func digestCases() []responseCase {
	refused := func(c responseCase) responseCase {
		c.refuse = true
		return c
	}
	return append(okDigestCases(), []responseCase{
		refused(responseCase{name: "version 3 record under a sha256 delivery hash of its serialization",
			spec: loadSpec{rec: v3(rule("v3-sha256"), "team-finance")},
			edit: underHash(sha256Of(recordStream(v3(rule("v3-sha256"), "team-finance"))))}),
		refused(responseCase{name: "version 2 record under a sha384 delivery hash of its serialization",
			spec: loadSpec{rec: rule("v2-sha384")},
			edit: underHash(sha384Of(recordStream(rule("v2-sha384"))))}),
		refused(responseCase{name: "version 3 content_digest changed after hashing",
			spec: loadSpec{rec: v3(rule("v3-digest-moved"), "team-finance")},
			edit: func(o object) object { return o.set("content_digest", str(digest384("another package"))) }}),
		refused(responseCase{name: "version 3 content_digest removed after hashing",
			spec: loadSpec{rec: v3(rule("v3-digest-gone"), "team-finance")},
			edit: func(o object) object { return o.without("content_digest") }}),
		refused(responseCase{name: "version 3 numeric content_digest",
			spec: loadSpec{rec: v3(rule("v3-digest-numeric"), "team-finance")},
			edit: func(o object) object { return o.set("content_digest", "5") }}),
		refused(responseCase{name: "version 3 fetched body that matches its content_hash and fails its content_digest",
			spec: withLinks(v3(rule("v3-step6"), "team-finance"), map[string]link{
				"big.bin": {url: objectURL("big.bin"), hash: digest("large body\n"), digest: digest384("other body\n"), body: "large body\n"},
			})}),
		refused(responseCase{name: "version 3 manifest document that matches its content_hash and fails its content_digest",
			spec: func() loadSpec {
				s := v3ManifestSpec("rule", "v3-step6-doc", "---\nname: v3-step6-doc\n---\nbody\n", "body\n")
				s.manifest.digest = digest384("another document")
				return s
			}()}),
		// The registry frames the true digest; the link serves none, so step 6
		// skips the empty value and step 7 refuses the record.
		refused(responseCase{name: "version 3 link whose content_digest is emptied after hashing",
			spec: func() loadSpec {
				s := withLinks(v3(rule("v3-step7-link"), "team-finance"), map[string]link{"big.bin": v3Link("big.bin", "large body\n")})
				l := s.links["big.bin"]
				l.digest = ""
				s.links = map[string]link{"big.bin": l}
				return s
			}()}),
	}...)
}

// okDigestCases are the version 3 digest cases every consumer verifies.
func okDigestCases() []responseCase {
	b64 := func() loadSpec {
		bodies := map[string]string{"bin/a.dat": "\x00\xfb\xff\x10", "bin/b.dat": "plain"}
		s := withInline(v3(rule("v3-base64"), "team-finance"), bodies)
		s.b64, s.inline = true, map[string]string{}
		for path, body := range bodies {
			s.inline[path] = b64([]byte(body))
		}
		return s
	}
	both := func() loadSpec {
		s := v3ManifestSpec("skill", "v3-both", "---\nname: v3-both\n---\nskill body\n", "skill body\n")
		s.links = map[string]link{"big.bin": v3Link("big.bin", "large body\n")}
		s.rec.Resources = map[string]string{"big.bin": digest("large body\n"), "a.md": digest("a\n")}
		s.rec.ResourceDigests = map[string]string{"big.bin": digest384("large body\n"), "a.md": digest384("a\n")}
		s.inline = map[string]string{"a.md": "a\n"}
		return s
	}
	return []responseCase{
		{name: "version 3 record with a large resource link", spec: withLinks(v3(rule("v3-link"), "team-finance"),
			map[string]link{"big.bin": v3Link("big.bin", "large body\n")})},
		{name: "version 3 record with a manifest_body_url link", spec: v3ManifestSpec("rule", "v3-doc",
			"---\nname: v3-doc\n---\nbody\n", "body\n")},
		{name: "version 3 skill with manifest and resource links beside an inline resource", spec: both()},
		{name: "version 3 record with base64 inline resources", spec: b64()},
		{name: "version 3 record with a zero-length resource", spec: withInline(v3(rule("v3-empty"), "team-finance"),
			map[string]string{"empty.txt": ""})},
		// A version 2 record frames no digest, so its content_digest members
		// lie outside the record whatever they hold.
		{name: "content_digest members of a version 2 body are ignored", spec: withLinks(rule("v2-digest"),
			map[string]link{"big.bin": {url: objectURL("big.bin"), hash: digest("large body\n"), body: "large body\n",
				extra: object{}.set("content_digest", "5")}}),
			edit: func(o object) object { return o.plus("content_digest", str(digest384("another package"))) }},
	}
}

// digestBatchCases are the batch cases of the version 3 digests.
func digestBatchCases(first, last entrySpec) []batchCase {
	around := func(name string, e entrySpec) batchCase {
		e.refuse = true
		return batchCase{name: name, entries: []entrySpec{first, e, last}}
	}
	link := linkRef("big.bin", digest("large\n"))
	link.dig = digest384("large\n")
	mismatched := ref{"a.md", digest("a\n"), object{}.set("path", str("a.md")).
		set("content_hash", str(digest("a\n"))).set("inline", str("a\n")), digest384("other\n")}
	// The record frames no digest for the path, and the reference serves one.
	unframed := ref{"big.bin", digest("large\n"), linkRef("big.bin", digest("large\n")).obj.
		set("content_digest", str(digest384("large\n"))), ""}
	v2Mistyped := ref{"a.md", digest("a\n"), inlineRef("a.md", "a\n").obj.set("content_digest", "5"), ""}
	return []batchCase{
		{name: "version 3 entry with text, base64, presigned, and empty references", entries: []entrySpec{
			okEntry(v3(rule("batch-v3-mixed"), "team-finance"), inlineRef("a.md", "text\n"),
				base64Ref("b.bin", "\x00\xfb\xff"), link, inlineRef("empty.txt", "")),
		}},
		{name: "content_digest members of a version 2 entry are ignored", entries: []entrySpec{first, func() entrySpec {
			e := okEntry(rule("batch-v2-digest"), v2Mistyped)
			e.edit = func(o object) object { return o.set("content_digest", "5") }
			return e
		}()}},
		around("version 3 inline body that matches its content_hash and fails its content_digest",
			okEntry(v3(rule("batch-v3-step6"), "team-finance"), mismatched)),
		around("version 3 reference whose content_digest the record does not frame",
			okEntry(v3(rule("batch-v3-unframed"), "team-finance"), unframed)),
		around("version 3 entry under a sha256 delivery hash of its serialization", func() entrySpec {
			e := okEntry(v3(rule("batch-v3-sha256"), "team-finance"), inlineRef("a.md", "a\n"))
			e.edit = underHash(sha256Of(recordStream(e.rec)))
			return e
		}()),
		around("version 3 entry whose content_digest changed after hashing", func() entrySpec {
			e := okEntry(v3(rule("batch-v3-moved-digest"), "team-finance"))
			e.edit = func(o object) object { return o.set("content_digest", str(digest384("another package"))) }
			return e
		}()),
	}
}

// taggedEnvelope is an envelope case verified over its own attested value
// rather than the hash every other envelope case signs.
type taggedEnvelope struct {
	envelopeCase
	hash string
}

// taggedEnvelopes are the cases of the §4.7.9 rule that the registry-managed
// verifier accepts exactly sha256: with 64 lowercase hexadecimal digits and
// sha384: with 96. Each refused case carries a signature that verifies over
// the bytes its digits decode to, so only the value rule refuses it.
func taggedEnvelopes(t *testing.T, hash string) []taggedEnvelope {
	priv, pub := privateKey(seedAHex), publicKey(seedAHex)
	a := []sign.PublicKey{sign.PublicKey(pub)}
	digits := strings.TrimPrefix(hash, "sha256:")
	over := func(hexDigits string) string {
		msg, err := hex.DecodeString(hexDigits)
		if err != nil {
			t.Fatalf("decode %s: %v", hexDigits, err)
		}
		return env(m("key_id", str(sign.PublicKey(pub).KeyID())), m("signature", str(b64(ed25519.Sign(priv, msg)))))
	}
	sum384 := sha512.Sum384([]byte("envelope vector sha384"))
	h384 := hex.EncodeToString(sum384[:])
	refused := func(name, value, signedDigits string) taggedEnvelope {
		return taggedEnvelope{envelopeCase{name, over(signedDigits), a, false}, value}
	}
	return []taggedEnvelope{
		{envelopeCase{"sha384 value signed over its 48 bytes", over(h384), a, true}, "sha384:" + h384},
		refused("md5 tag", "md5:"+digits[:32], digits[:32]),
		refused("sha3-256 tag over the digits of a signed sha256 value", "sha3-256:"+digits, digits),
		refused("uppercase hexadecimal digits", "sha256:"+strings.ToUpper(digits), digits),
		refused("uppercase tag", "SHA256:"+digits, digits),
		refused("sha256 tag with 96 digits", "sha256:"+h384, h384),
		refused("sha384 tag with 64 digits", "sha384:"+digits, digits),
	}
}
