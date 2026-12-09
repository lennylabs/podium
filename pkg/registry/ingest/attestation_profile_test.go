package ingest_test

import (
	"context"
	"crypto"
	"crypto/mldsa"
	"strings"
	"testing"
	"time"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/sign"
)

// Spec: §4.7.11 (Cryptography profile, Policy that became invalid) — under
// the registry's cnsa2 profile a stored policy whose resolved mode is above
// none and that names a signer the profile refuses fails each cycle with
// ingest.attestation_policy_invalid (crypto_profile), and serving reads the
// same constraint; an entry that admits the signer, an ML-DSA-87 signer, and
// the mode none are not refused.
func TestAttestation_CryptoProfileConstraint(t *testing.T) {
	strict, _ := cryptoprofile.Parse("cnsa2", true, "")
	bare, _ := cryptoprofile.Parse("cnsa2", true, "attestation")
	cnsa1, _ := cryptoprofile.Parse("cnsa2", true, "attestation:cnsa1")

	f := newAttestFixture(t, "require")
	f.cfg.Profile = strict
	_, err := f.cycle()
	code, d := refusal(t, err)
	if code != ingest.CodeAttestationPolicyInvalid || d["constraint"] != ingest.ConstraintCryptoProfile || f.record().Status != ingest.CodeAttestationPolicyInvalid || len(f.stored()) != 0 {
		t.Fatalf("certificate signer: refusal %s %v, record %+v", code, d, f.record())
	}
	if got, err := f.cfg.PolicyConstraint(context.Background(), f.config()); err != nil || got != ingest.ConstraintCryptoProfile {
		t.Fatalf("PolicyConstraint = %q, %v", got, err)
	}

	f = newAttestFixture(t, "require")
	f.cfg.Profile = bare
	f.signLayer(0)
	if _, err := f.cycle(); err != nil {
		t.Fatalf("bare entry: %v", err)
	}

	for _, tc := range []struct {
		name    string
		mode    string
		key     string
		profile cryptoprofile.Settings
		refused string
	}{
		{"P-256 under cnsa2", "require", "p256", strict, "ECDSA P-256"},
		{"P-384 under cnsa2", "warn", "p384", strict, "ECDSA P-384"},
		{"P-384 under attestation:cnsa1", "require", "p384", cnsa1, ""},
		{"ML-DSA-87 under cnsa2", "require", "ml", strict, ""},
		{"P-256 under mode none", "none", "p256", strict, ""},
	} {
		f := newAttestFixture(t, tc.mode)
		f.cfg.Profile = tc.profile
		keys := map[string]crypto.Signer{"p256": sh.NewSigningKey(t), "p384": sh.NewP384SigningKey(t), "ml": sh.NewMLDSASigningKey(t, mldsa.MLDSA87())}
		f.setPolicy(tc.mode, keySigner(t, keys[tc.key]))
		got, err := f.cfg.PolicyConstraint(context.Background(), f.config())
		if err != nil {
			t.Fatal(err)
		}
		if tc.refused == "" {
			if got != "" {
				t.Errorf("%s: constraint %q", tc.name, got)
			}
			continue
		}
		if got != ingest.ConstraintCryptoProfile {
			t.Errorf("%s: constraint %q, want crypto_profile", tc.name, got)
		}
		_, err = f.cycle()
		if _, d := refusal(t, err); d["constraint"] != ingest.ConstraintCryptoProfile || !strings.Contains(err.Error(), tc.refused) {
			t.Errorf("%s: cycle %v", tc.name, err)
		}
	}
}

// Spec: §4.7.11 (Cryptography profile, Refusal reasons) — under the
// registry's cnsa2 profile a bundle of an ML-DSA-87 key-based signer whose
// statement lists a subject without a sha384 member meets nothing and is
// reported with the reason crypto_profile, which comes after every other
// reason; the same bundle with both forms is accepted, and a bare
// attestation entry accepts the first one.
func TestAttestation_CryptoProfileReason(t *testing.T) {
	strict, _ := cryptoprofile.Parse("cnsa2", true, "")
	bare, _ := cryptoprofile.Parse("cnsa2", true, "attestation")
	ml := sh.NewMLDSASigningKey(t, mldsa.MLDSA87())
	setup := func(profile cryptoprofile.Settings) *attestFixture {
		f := newAttestFixture(t, "require")
		f.setPolicy("require", keySigner(t, ml))
		f.cfg.SignedTimeAllowance = 5 * time.Minute
		f.cfg.Profile = profile
		return f
	}
	keyBundle := func(f *attestFixture, subs []sh.Subject) []byte {
		all := append([]sh.Subject{subs[0], sh.SignedTimeSubject(f.now(), subs[0].SHA256)}, subs[1:]...)
		all[1].SHA384 = subs[0].SHA384
		return f.h.DSSEBundle(sh.Statement(t, slsaType, all...), sh.WithSigningKey(ml))
	}

	f := setup(strict)
	f.place(keyBundle(f, f.subjects()))
	_, err := f.cycle()
	code, details := refusal(t, err)
	bundles, _ := details["bundles"].([]map[string]any)
	if code != "ingest.attestation_missing" || len(bundles) != 1 || bundles[0]["reason"] != "crypto_profile" {
		t.Fatalf("sha256 subjects under cnsa2: refusal %s %v", code, details)
	}

	f = setup(strict)
	f.place(keyBundle(f, f.subjects2()))
	if _, err := f.cycle(); err != nil {
		t.Fatalf("both forms under cnsa2: %v", err)
	}

	f = setup(bare)
	f.place(keyBundle(f, f.subjects()))
	if _, err := f.cycle(); err != nil {
		t.Fatalf("sha256 subjects with a bare entry: %v", err)
	}
	if got := sign.LaterAttestationReason(sign.ReasonPredicateType, sign.ReasonCryptoProfile); got != sign.ReasonCryptoProfile {
		t.Errorf("crypto_profile does not come last: %s", got)
	}
}
