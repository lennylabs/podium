package attest

import (
	"strings"

	"github.com/lennylabs/podium/pkg/sign"
)

// CurrentSubjects maps the name of each current subject of a layer to the
// hexadecimal digits of its digest in the /1 and /2 forms: the layer subject
// of the layer root with the layer digest, and each package's subject with
// its package digest.
type CurrentSubjects map[string]SubjectHex

// SubjectHex is the hexadecimal part of a digest in its /1 form and in its /2
// form, empty when the caller holds no /2 form.
type SubjectHex struct {
	SHA256, SHA384 string
}

// HexOf returns the hexadecimal parts of the two forms of s's digest.
func HexOf(s Subject) SubjectHex {
	return SubjectHex{SHA256: strings.TrimPrefix(s.Digest, digestPrefix), SHA384: strings.TrimPrefix(s.Digest2, digestPrefix384)}
}

// Lists reports whether st lists name with the digest whose hexadecimal
// parts h holds, under the §4.7.11 subject digest rule.
func (h SubjectHex) Lists(st sign.AttestationStatement, name string) bool {
	return st.Lists(name, h.SHA256, h.SHA384)
}

// NewCurrentSubjects returns the current subjects of a layer from its layer
// subject and its artifact subjects, each with its sha256:<hex> digest and
// its sha384:<hex> /2 form.
//
// Spec: §7.3.5
func NewCurrentSubjects(layer Subject, artifacts []Subject) CurrentSubjects {
	cur := make(CurrentSubjects, len(artifacts)+1)
	cur[layer.Name] = HexOf(layer)
	for _, s := range artifacts {
		cur[s.Name] = HexOf(s)
	}
	return cur
}

// Matching returns the names of the subjects of st that match a current
// subject: the same name and the current digest under the §4.7.11 subject
// digest rule, which compares the sha256 member with the /1 form and a
// sha384 member with the /2 form. Each name appears once, in statement
// order.
//
// Spec: §7.3.5, §4.7.11 (Subject digest)
func (c CurrentSubjects) Matching(st sign.AttestationStatement) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range st.Subjects {
		hex, ok := c[s.Name]
		if !ok || seen[s.Name] || !hex.Lists(st, s.Name) {
			continue
		}
		seen[s.Name] = true
		out = append(out, s.Name)
	}
	return out
}

// PruneReason is why `podium attest import` removes an existing bundle.
type PruneReason string

// The prune reasons of §7.3.5.
const (
	// PruneKeep keeps the bundle.
	PruneKeep PruneReason = ""
	// PruneNoCurrentSubject removes a bundle none of whose subjects
	// matches a current subject.
	PruneNoCurrentSubject PruneReason = "no subject matches the layer"
	// PruneSuperseded removes a bundle whose matching subjects the
	// imported bundles of its signer and predicate type list together.
	PruneSuperseded PruneReason = "the imported bundles of its signer and predicate type list its matching subjects"
)

// Prune applies the §7.3.5 pruning rule to one existing bundle of an
// attestation directory, given the bundles the run imported and the layer's
// current subjects. A bundle is removed when none of its subjects matches a
// current subject, or when the imported bundles with its predicate type and
// its signer together list every subject of it that matches. The signer of a
// certificate-signed bundle is its certificate issuer and identity, and the
// signer of a key-signed bundle is the key its caller verified it under,
// which BundleSummary.Key holds. The rule compares against the imported bundles together, because
// adding one artifact changes how a large layer's subjects divide across
// statements. The signer is read without verification and carries no
// Sigstore instance, so bundles of two instances with one issuer and
// identity group as one signer (§7.3.5). A bundle whose certificate names no
// issuer or no identity groups with no imported bundle, so it is removed only
// when it matches nothing.
//
// Spec: §7.3.5
func Prune(existing sign.BundleSummary, imported []sign.BundleSummary, cur CurrentSubjects) PruneReason {
	matching := cur.Matching(existing.Statement)
	if len(matching) == 0 {
		return PruneNoCurrentSubject
	}
	signer, ok := pruneSigner(existing)
	if !ok {
		return PruneKeep
	}
	var group []sign.AttestationStatement
	for _, b := range imported {
		if s, ok := pruneSigner(b); ok && s == signer && b.Statement.PredicateType == existing.Statement.PredicateType {
			group = append(group, b.Statement)
		}
	}
	for _, name := range matching {
		if !anyLists(group, name, cur[name]) {
			return PruneKeep
		}
	}
	return PruneSuperseded
}

// pruneSigner returns the signer a bundle groups under: the certificate's
// issuer and identity, or for a key-signed bundle the identifier of the key
// its signature verified under. A bundle with no such signer groups with no
// other bundle.
func pruneSigner(b sign.BundleSummary) ([3]string, bool) {
	if b.KeySigned {
		return [3]string{"key", "", b.Key}, b.Key != ""
	}
	return [3]string{"certificate", b.Issuer, b.Identity}, b.Issuer != "" && b.Identity != ""
}

// anyLists reports whether a statement of group lists name with hex.
func anyLists(group []sign.AttestationStatement, name string, hex SubjectHex) bool {
	for _, st := range group {
		if hex.Lists(st, name) {
			return true
		}
	}
	return false
}
