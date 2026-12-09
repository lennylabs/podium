package sign

import (
	"fmt"
	"log"
	"sync"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
)

// ProfileClass returns the cryptography profile class of the signer: a
// certificate signer, whose Sigstore certificates are ECDSA P-256, and a
// P-256 key-based signer meet neither suite, a P-384 key-based signer meets
// CNSA 1.0, and an ML-DSA-87 key-based signer meets CNSA 2.0. A public key
// that does not parse meets neither suite; the policy load refuses it first.
//
// Spec: §4.7.11 (Cryptography profile), §13.12 (Exception levels)
func (s AttestationSigner) ProfileClass() cryptoprofile.Class {
	if s.PublicKey == "" {
		return cryptoprofile.ClassOther
	}
	k, err := ParseAttestationPublicKey(s.PublicKey)
	if err != nil {
		return cryptoprofile.ClassOther
	}
	switch k.CNSAClass() {
	case CNSA20:
		return cryptoprofile.ClassCNSA2
	case CNSA10:
		return cryptoprofile.ClassCNSA1
	}
	return cryptoprofile.ClassOther
}

// ProfileName names the signer in a profile violation: its key identifier
// and algorithm, or its issuer and identity.
func (s AttestationSigner) ProfileName() string {
	if s.PublicKey == "" {
		return fmt.Sprintf("the certificate signer %q of issuer %q", s.Identity, s.Issuer)
	}
	k, err := ParseAttestationPublicKey(s.PublicKey)
	if err != nil {
		return "a key-based signer whose key does not parse"
	}
	return "the " + k.Algorithm().String() + " key-based signer " + k.ID()
}

// ProfileRefusal returns why the settings keep a bundle accepted for s from
// meeting a requirement, or "" when they do not: the signer's class needs an
// exception entry the settings lack, or the signer is an ML-DSA-87 or ECDSA
// P-384 key-based signer, the attestation surface has no bare entry, and a
// subject of the statement carries no sha384 member.
//
// Spec: §4.7.11 (Cryptography profile)
func ProfileRefusal(set cryptoprofile.Settings, s AttestationSigner, st AttestationStatement) string {
	if !set.CNSA2() {
		return ""
	}
	c := s.ProfileClass()
	if !set.Admits(cryptoprofile.Attestation, c) {
		return "the cnsa2 profile refuses " + s.ProfileName()
	}
	if c == cryptoprofile.ClassOther || set.Level(cryptoprofile.Attestation) == cryptoprofile.BareEntry {
		return ""
	}
	for _, sub := range st.Subjects {
		if sub.Digest["sha384"] == "" {
			return "the cnsa2 profile refuses a bundle of " + s.ProfileName() + " whose statement lists a subject without a sha384 digest"
		}
	}
	return ""
}

// signedEntryTimeLog records the signers and instances whose bundle with a
// signed entry timestamp as its only verified time the process has logged.
type signedEntryTimeLog struct {
	mu sync.Mutex
	// seen holds instance, issuer, and identity keys; guarded by mu.
	seen map[string]bool
	logf func(format string, args ...any)
}

// setOnlyLog is the process's log of such bundles; the line is a posture
// observation, so it is kept once per process rather than per verifier.
var setOnlyLog = &signedEntryTimeLog{logf: log.Printf}

// NoteSignedEntryTimeOnly logs a line the first time an accepted bundle of a
// signer and instance carries the integrated time of a signed entry
// timestamp as its only verified time, which the timestamp option required
// refuses. It does nothing for any other bundle.
//
// Spec: §13.12 (Posture), §4.7.11 (Timestamp option)
func NoteSignedEntryTimeOnly(v *VerifiedAttestation) {
	setOnlyLog.note(v)
}

func (l *signedEntryTimeLog) note(v *VerifiedAttestation) {
	if v == nil || !v.SignedEntryTimeOnly {
		return
	}
	key := v.Instance + "\x00" + v.SignerIssuer() + "\x00" + v.SignerIdentity()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seen[key] {
		return
	}
	if l.seen == nil {
		l.seen = map[string]bool{}
	}
	l.seen[key] = true
	l.logf("attestation: a bundle of signer issuer=%q identity=%q on instance %q has the signed entry timestamp of its log entry as its only verified time, which the timestamp option required refuses", v.SignerIssuer(), v.SignerIdentity(), v.Instance)
}
