package ingest_test

import (
	"context"
	"crypto"
	"crypto/mldsa"
	"strings"
	"testing"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/registry/ingest"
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
