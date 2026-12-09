package sign

import (
	"fmt"
	"strings"
	"testing"
)

// TestSignedEntryTimeLog logs one line per signer and instance for a bundle
// whose only verified time is a signed entry timestamp, and none for another
// bundle.
//
// Spec: §13.12 (Posture)
func TestSignedEntryTimeLog(t *testing.T) {
	t.Parallel()
	var lines []string
	l := &signedEntryTimeLog{logf: func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }}
	set := func(identity, instance string) *VerifiedAttestation {
		v := &VerifiedAttestation{Instance: instance, SignedEntryTimeOnly: true}
		v.Certificate.Issuer.Value = "https://token.actions.githubusercontent.com"
		v.Certificate.Identity.Value = identity
		return v
	}
	l.note(nil)
	l.note(&VerifiedAttestation{Instance: "public-good"})
	l.note(set("alice", "public-good"))
	l.note(set("alice", "public-good"))
	l.note(set("alice", "acme"))
	l.note(set("bob", "public-good"))
	if len(lines) != 3 {
		t.Fatalf("lines = %q, want 3", lines)
	}
	if !strings.Contains(lines[0], `on instance "public-good"`) || !strings.Contains(lines[0], "only verified time") {
		t.Errorf("line = %q", lines[0])
	}
	NoteSignedEntryTimeOnly(&VerifiedAttestation{})
}
