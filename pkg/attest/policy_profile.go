package attest

import (
	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/sign"
)

// NamedSigner is a signer of a requirement with the policy file that names
// it.
type NamedSigner struct {
	// Path is the policy file as its source named it.
	Path string
	// Signer is the signer as the file states it.
	Signer sign.AttestationSigner
}

// Signers lists every signer the policy's files name, in the order of the
// files, their rules, and their requirements, whatever the mode of the rule.
// A nil policy names none.
func (p *Policy) Signers() []NamedSigner {
	if p == nil {
		return nil
	}
	var out []NamedSigner
	for _, ref := range p.files {
		for _, rule := range ref.file.Document.Rules {
			for _, req := range rule.Requirements {
				for _, s := range req.Signers {
					out = append(out, NamedSigner{Path: ref.file.Path, Signer: s.Signer})
				}
			}
		}
	}
	return out
}

// ProfileViolations returns a startup violation for each signer of the
// policy that the settings refuse: under cnsa2 a certificate signer and a
// P-256 key-based signer need a bare attestation entry, and a P-384
// key-based signer an entry of either level.
//
// Spec: §4.7.11 (Cryptography profile), §13.12 (Evaluation)
func (p *Policy) ProfileViolations(s cryptoprofile.Settings) cryptoprofile.Violations {
	var v cryptoprofile.Violations
	for _, n := range p.Signers() {
		v.Check(s, n.Signer.ProfileClass(), cryptoprofile.Violation{Surface: cryptoprofile.Attestation, Setting: "the policy file " + n.Path, Detail: "names " + n.Signer.ProfileName()})
	}
	return v
}
