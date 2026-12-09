package ingest_test

import (
	"context"
	"testing"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/store"
)

// useTlogInstance adds the instance acme, which requires a transparency log
// and certificate transparency, and sets the layer's policy to one signer
// of it.
func (f *attestFixture) useTlogInstance() {
	f.t.Helper()
	root, err := sign.ParseAttestationRoot(f.h.TrustedRootJSON(sh.WithCTLogKey()))
	if err != nil {
		f.t.Fatal(err)
	}
	f.cfg.Instances["acme"] = sign.AttestationInstance{Name: "acme", Root: root, TransparencyLog: true, CertificateTransparency: true}
	s := emailSigner()
	s.Instance = "acme"
	f.setPolicy("require", s)
}

// requireTimestamp sets the timestamp option of the instance acme.
func (f *attestFixture) requireTimestamp(required bool) {
	inst := f.cfg.Instances["acme"]
	inst.TimestampRequired = required
	f.cfg.Instances["acme"] = inst
}

// Spec: §4.7.11 (Timestamp option, Policy key, Re-evaluation) — on an
// instance with a transparency log, a layer whose bundle's only time is a
// signed entry timestamp is verified under optional; a start with the
// option set to required re-evaluates it and downgrades its links with
// link_downgraded, and a cycle under required refuses the layer; a bundle
// that also carries an RFC 3161 timestamp stays verified.
func TestAttestationTimestampOption_Reevaluation(t *testing.T) {
	ctx := context.Background()
	reevaluate := func(f *attestFixture) {
		t.Helper()
		if err := f.cfg.ReevaluateStoredLayers(ctx, f.st, "tenant-1", f.clock, func(typ, target string, fields map[string]string) {
			f.events = append(f.events, auditRecord{typ, target, fields})
		}); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("signed entry timestamp alone", func(t *testing.T) {
		f := newAttestFixture(t, "require")
		f.useTlogInstance()
		f.place(f.h.DSSEBundle(sh.Statement(t, slsaType, f.subjects()...), sh.WithSCT(), sh.WithRekorV1Entry()))
		f.mustCycle()
		if got := f.outcome("finance/pay"); got != store.OutcomeVerified {
			t.Fatalf("outcome under optional %s", got)
		}
		f.requireTimestamp(true)
		reevaluate(f)
		if got := f.outcome("finance/pay"); got != "failed ingest.attestation_missing/artifact/link_downgraded/0" {
			t.Errorf("outcome after required %s", got)
		}
		if _, err := f.cycle(); err == nil {
			t.Error("a cycle under required accepted a bundle whose only time is a signed entry timestamp")
		}
	})
	t.Run("with an RFC 3161 timestamp", func(t *testing.T) {
		f := newAttestFixture(t, "require")
		f.useTlogInstance()
		f.place(f.h.DSSEBundle(sh.Statement(t, slsaType, f.subjects()...), sh.WithSCT(), sh.WithRekorV1Entry(), sh.WithTimestamp(sh.TSAPrimary)))
		f.mustCycle()
		f.requireTimestamp(true)
		reevaluate(f)
		if got := f.outcome("finance/pay"); got != store.OutcomeVerified {
			t.Errorf("outcome after required %s", got)
		}
		f.mustCycle()
	})
}
