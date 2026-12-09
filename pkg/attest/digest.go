// Package attest holds the author-attestation surface that registry ingest,
// filesystem-source sync, `podium attest`, and the Go consumers share: the
// §4.7.6 package digest and layer digest, and the subject names that bind an
// artifact or a layer to one of them. The registry, the signing workflow, and
// a consumer each compute the digests from what they hold, so every
// serialization here is fixed once it ships (§4.7.6 *Format stability*).
package attest

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"hash"
	"io"
	"sort"
	"strconv"

	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/version"
)

// Serialization tags. A change to a serialization, to the resolution of the
// resolved fields, or to the discovery behind the artifact list takes a new
// tag version rather than an edit of these.
const (
	packageDigestTag = "podium/package-digest/1"
	layerDigestTag   = "podium/layer-digest/1"
	// The /2 forms frame the same values under SHA-384 (§4.7.6 SHA-384
	// forms).
	packageDigestTag2 = "podium/package-digest/2"
	layerDigestTag2   = "podium/layer-digest/2"
)

// Resolution states framed after the package digest tag.
const (
	stateResolved   = "resolved"
	stateUnresolved = "unresolved"
)

// digestPrefix is the algorithm prefix of every /1 digest this package
// writes, and digestPrefix384 that of every /2 digest.
const (
	digestPrefix    = "sha256:"
	digestPrefix384 = "sha384:"
)

// Sum is the SHA-256 digest of one file's bytes.
type Sum = [sha256.Size]byte

// Sum384 is the SHA-384 digest of one file's bytes, which the /2 forms
// frame.
type Sum384 = [sha512.Size384]byte

// emptySum is the digest of zero bytes, which marks a zero-length document.
var emptySum = sha256.Sum256(nil)

// FileDigest returns the §4.7.6 file digest of b: the text sha256: followed
// by the lowercase hexadecimal SHA-256 digest of the bytes.
//
// Spec: §4.7.6
func FileDigest(b []byte) string {
	return formatSum(sha256.Sum256(b))
}

func formatSum(s Sum) string {
	return digestPrefix + hex.EncodeToString(s[:])
}

func formatSum384(s Sum384) string {
	return digestPrefix384 + hex.EncodeToString(s[:])
}

// Package is the input of PackageDigest. Fields are framed only when
// Resolved is true. Entries maps each entry path, slash-separated and
// relative to the package root, to the digest of the file's bytes; it holds
// the entries after the §4.7.6 entry rule, so a zero-length skill document is
// absent from it.
type Package struct {
	Resolved bool
	Fields   manifest.ResolvedFields
	Entries  map[string]Sum
	// Entries384 maps each path of Entries to the SHA-384 digest of the
	// file's bytes, for the /2 form, and is nil when the caller holds none.
	Entries384 map[string]Sum384
}

// WithSHA384 returns p with the SHA-384 digest of each of its entries, taken
// from files384, which holds every file of the package as NewPackage's files
// does. A path of p.Entries that files384 lacks leaves the result with no
// SHA-384 entries, so PackageDigest2 reports no /2 form rather than one that
// omits a file.
//
// Spec: §4.7.6 (SHA-384 forms)
func (p Package) WithSHA384(files384 map[string]Sum384) Package {
	entries := make(map[string]Sum384, len(p.Entries))
	for path := range p.Entries {
		sum, ok := files384[path]
		if !ok {
			p.Entries384 = nil
			return p
		}
		entries[path] = sum
	}
	p.Entries384 = entries
	return p
}

// NewPackage returns the Package of a package read from a tree or a stored
// row. files maps every file of the package to its digest, the root
// ARTIFACT.md and SKILL.md included, under paths relative to the package
// root; res is the package's resolution. The root SKILL.md stays an entry
// whatever its role, except that a zero-length skill document is omitted, so
// an absent and an empty skill document give one digest. A zero-length
// SKILL.md that is a bundled resource stays an entry. files is not modified.
//
// Spec: §4.7.6
func NewPackage(res manifest.PackageResolution, files map[string]Sum) Package {
	entries := make(map[string]Sum, len(files))
	for p, sum := range files {
		if p == manifest.SkillFile && sum == emptySum && res.SkillDocument() {
			continue
		}
		entries[p] = sum
	}
	return Package{Resolved: res.Resolved, Fields: res.Fields, Entries: entries}
}

// PackageDigest returns the §4.7.6 package digest of p, written
// sha256:<hex>: the SHA-256 digest of the framed tag, the framed resolution
// state, the framed resolved fields of a resolved package in the order type,
// sensitivity, deprecated, and replaced_by, and each entry's framed path and
// framed file digest in ascending byte-wise path order. The state fixes how
// many field values follow it, so no field value reads as an entry path.
//
// Spec: §4.7.6
func PackageDigest(p Package) string {
	h := sha256.New()
	writePackage(h, packageDigestTag, p)
	writeEntries(h, p.Entries, formatSum)
	return digestPrefix + hex.EncodeToString(h.Sum(nil))
}

// PackageDigest2 returns the /2 form of the §4.7.6 package digest of p,
// written sha384:<hex>: the SHA-384 digest of the serialization of
// PackageDigest with the tag podium/package-digest/2 and each file digest in
// its sha384: form. It returns "" when p carries no SHA-384 entries, so a
// caller that cannot compute the form compares no subject against it.
//
// Spec: §4.7.6 (SHA-384 forms)
func PackageDigest2(p Package) string {
	if p.Entries384 == nil || len(p.Entries384) != len(p.Entries) {
		return ""
	}
	h := sha512.New384()
	writePackage(h, packageDigestTag2, p)
	writeEntries(h, p.Entries384, formatSum384)
	return digestPrefix384 + hex.EncodeToString(h.Sum(nil))
}

// writePackage frames the tag, the resolution state, and the resolved fields
// of a resolved package, which the two forms share.
func writePackage(h hash.Hash, tag string, p Package) {
	version.WriteFramed(h, []byte(tag))
	if p.Resolved {
		version.WriteFramed(h, []byte(stateResolved))
		version.WriteFramed(h, []byte(p.Fields.Type))
		version.WriteFramed(h, []byte(p.Fields.Sensitivity))
		version.WriteFramed(h, []byte(strconv.FormatBool(p.Fields.Deprecated)))
		version.WriteFramed(h, []byte(p.Fields.ReplacedBy))
		return
	}
	version.WriteFramed(h, []byte(stateUnresolved))
}

// Subject is one artifact of a layer's artifact list: its subject name, its
// package digest in the sha256:<hex> form, and the /2 form of that digest in
// the sha384:<hex> form, empty when the caller holds none.
type Subject struct {
	Name    string
	Digest  string
	Digest2 string
}

// Layer is the input of LayerDigest: one subject per package that discovery
// finds under the layer root, and the digest of each layer file under its
// path relative to the layer root. Files384 holds the SHA-384 digest of each
// layer file, for the /2 form, and is nil when the caller holds none.
type Layer struct {
	Subjects []Subject
	Files    map[string]Sum
	Files384 map[string]Sum384
}

// LayerDigest returns the §4.7.6 layer digest of l, written sha256:<hex>:
// the SHA-256 digest of the framed tag, the framed decimal number of
// subjects, each subject's framed name and framed package digest in ascending
// byte-wise name order, and each layer file's framed path and framed file
// digest in ascending byte-wise path order. The number separates the two
// lists, so no path reads as a subject name. l is not modified.
//
// Spec: §4.7.6
func LayerDigest(l Layer) string {
	h := sha256.New()
	writeSubjects(h, layerDigestTag, l.Subjects, func(s Subject) string { return s.Digest })
	writeEntries(h, l.Files, formatSum)
	return digestPrefix + hex.EncodeToString(h.Sum(nil))
}

// LayerDigest2 returns the /2 form of the §4.7.6 layer digest of l, written
// sha384:<hex>: the SHA-384 digest of the serialization of LayerDigest with
// the tag podium/layer-digest/2, each subject's package digest in its /2
// form, and each layer file digest in its sha384: form. It returns "" when a
// subject carries no /2 form or a layer file has no SHA-384 digest.
//
// Spec: §4.7.6 (SHA-384 forms)
func LayerDigest2(l Layer) string {
	if len(l.Files384) != len(l.Files) {
		return ""
	}
	for p := range l.Files {
		if _, ok := l.Files384[p]; !ok {
			return ""
		}
	}
	for _, s := range l.Subjects {
		if s.Digest2 == "" {
			return ""
		}
	}
	h := sha512.New384()
	writeSubjects(h, layerDigestTag2, l.Subjects, func(s Subject) string { return s.Digest2 })
	writeEntries(h, l.Files384, formatSum384)
	return digestPrefix384 + hex.EncodeToString(h.Sum(nil))
}

// writeSubjects frames the tag, the decimal number of subjects, and each
// subject's name and the digest that digestOf returns, in ascending byte-wise
// name order. subjects is not modified.
func writeSubjects(h hash.Hash, tag string, subjects []Subject, digestOf func(Subject) string) {
	sorted := append([]Subject(nil), subjects...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	version.WriteFramed(h, []byte(tag))
	version.WriteFramed(h, []byte(strconv.Itoa(len(sorted))))
	for _, s := range sorted {
		version.WriteFramed(h, []byte(s.Name))
		version.WriteFramed(h, []byte(digestOf(s)))
	}
}

// writeEntries frames each path and its file digest, as format writes it, in
// ascending byte-wise path order. Go compares strings byte by byte, which is
// the UTF-8 order the spec fixes rather than the UTF-16 order a JavaScript
// sort gives.
func writeEntries[S any](h io.Writer, entries map[string]S, format func(S) string) {
	paths := make([]string, 0, len(entries))
	for p := range entries {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		version.WriteFramed(h, []byte(p))
		version.WriteFramed(h, []byte(format(entries[p])))
	}
}
