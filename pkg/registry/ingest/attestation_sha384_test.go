package ingest_test

import (
	"os"
	"strings"
	"testing"
	"time"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/registry/ingest"
)

// subjects2 returns the subjects of subjects() with the sha384 member of each
// set to the /2 form of its digest.
func (f *attestFixture) subjects2() []sh.Subject {
	f.t.Helper()
	content, err := ingest.LayerContent(os.DirFS(f.dir))
	if err != nil {
		f.t.Fatal(err)
	}
	out := []sh.Subject{{Name: ".podium/layer", SHA256: strings.TrimPrefix(attest.LayerDigest(content), "sha256:"),
		SHA384: strings.TrimPrefix(attest.LayerDigest2(content), "sha384:")}}
	for _, s := range content.Subjects {
		out = append(out, sh.Subject{Name: s.Name, SHA256: strings.TrimPrefix(s.Digest, "sha256:"), SHA384: strings.TrimPrefix(s.Digest2, "sha384:")})
	}
	return out
}

// Spec: §4.7.11 (Subject digest, Layer step, Artifact step), §7.3.5 — at
// registry ingest under require, a bundle whose subjects carry both forms of
// each digest is accepted; a layer subject whose sha384 member names another
// value lists no layer digest, so the layer step refuses it with
// layer_digest; and an artifact subject whose sha384 member names another
// value is no covering subject, so the layer step refuses it as incomplete.
func TestAttestation_SubjectsWithBothForms(t *testing.T) {
	f := newAttestFixture(t, "require")
	both := f.subjects2()
	for _, s := range both {
		if len(s.SHA384) != 96 {
			t.Fatalf("subject %s has no /2 form: %q", s.Name, s.SHA384)
		}
	}
	f.place(f.sign(both, time.Minute))
	if res, err := f.cycle(); err != nil || res.Accepted != 2 {
		t.Fatalf("both forms: accepted %v, err %v", res, err)
	}

	f = newAttestFixture(t, "require")
	badLayer := f.subjects2()
	badLayer[0].SHA384 = strings.Repeat("e", 96)
	f.place(f.sign(badLayer, time.Minute))
	_, err := f.cycle()
	if code, details := refusal(t, err); code != ingest.CodeAttestationMismatch || details["constraint"] != "layer_digest" {
		t.Fatalf("a wrong layer sha384 member: refusal %s %v", code, details)
	}

	f = newAttestFixture(t, "require")
	badArtifact := f.subjects2()
	badArtifact[1].SHA384 = strings.ToUpper(badArtifact[1].SHA384)
	f.place(f.sign(badArtifact, time.Minute))
	_, err = f.cycle()
	if code, details := refusal(t, err); code != ingest.CodeAttestationMissing || details["constraint"] != "incomplete" {
		t.Fatalf("an uppercase artifact sha384 member: refusal %s %v", code, details)
	}
}
