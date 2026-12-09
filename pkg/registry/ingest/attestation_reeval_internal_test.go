package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/store"
)

// bundleReadStore answers every bundle read with err.
type bundleReadStore struct {
	store.Store
	err error
}

func (s bundleReadStore) GetAttestation(context.Context, string, string) (store.StoredAttestation, error) {
	return store.StoredAttestation{}, s.err
}

// Spec: §4.7.11 (Re-evaluation) — a remaining link whose bundle read fails
// fails the re-evaluation, which then writes nothing, rather than count the
// link for every requirement; a bundle the store no longer holds counts for
// no requirement.
func TestReevaluation_RemainingLinkReadFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	reqs := []store.TrustRequirement{{CoversLayer: true}, {}}
	kept := store.AttestationLink{ArtifactID: "a", Version: "1.0.0", PredicateType: "p", Instance: "github",
		SignerIssuer: "i", SignerIdentity: "build", Digest: "sha256:kept", Verdict: store.VerdictVerified, VerifiedUnder: "k"}
	lost := kept
	lost.PredicateType, lost.SignerIdentity, lost.Digest, lost.VerifiedUnder = "scan", "scanner", "sha256:lost", "old"
	r := &reevaluation{st: bundleReadStore{Store: store.NewMemory(), err: errors.New("disk")}, layer: store.LayerConfig{TrustRequirements: reqs},
		policy: policyState{mode: "require", key: "k", holds: true}, clock: clock.Real{}}
	if _, err := r.remainingRequirements(ctx, kept, nil); err == nil {
		t.Fatal("a failed bundle read counted the link")
	}
	checks := map[checkKey]linkCheck{keyOf(lost): {decided: true}}
	if _, err := r.writes(ctx, []store.AttestationLink{lost, kept}, []store.AttestationLink{lost}, checks); err == nil {
		t.Fatal("the downgrade wrote over a failed bundle read")
	}
	r.st = bundleReadStore{Store: store.NewMemory(), err: store.ErrNotFound}
	if got, err := r.remainingRequirements(ctx, kept, nil); err != nil || len(got) != 0 {
		t.Fatalf("a bundle the store no longer holds: %v, %v", got, err)
	}
	w, err := r.writes(ctx, []store.AttestationLink{lost, kept}, []store.AttestationLink{lost}, checks)
	if err != nil || len(w.Versions) != 1 || w.Versions[0].Outcome == nil || *w.Versions[0].Outcome.Failure.Requirement != 0 {
		t.Fatalf("writes = %+v, %v", w, err)
	}
}

// Spec: §4.7.11 (Policy key) — the timestamp option joins the policy key
// only when it is required: a policy whose instance sets optional keeps the
// key of a document with no option member, which a release without the
// option computes, and required gives another key.
func TestPolicyKey_TimestampOption(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := store.NewMemory()
	lc := store.LayerConfig{TrustRequirements: []store.TrustRequirement{{Signers: []store.TrustSigner{{Issuer: "i", Identity: "a@acme.com", Instance: "acme"}}}}}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "l", SourceType: "local", LocalPath: "/x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReplaceRootRecord(ctx, nil, store.RootRecord{Instance: "acme", RootDigest: "sha256:root", RootTime: time.Unix(1, 0)}); err != nil {
		t.Fatal(err)
	}
	key := func(required bool) string {
		cfg := &AttestationConfig{Instances: map[string]sign.AttestationInstance{"acme": {Name: "acme", TransparencyLog: true, TimestampRequired: required}}}
		p, err := cfg.policyState(ctx, st, lc, "require")
		if err != nil {
			t.Fatal(err)
		}
		return p.key
	}
	// The instance member as a release without the option writes it.
	type legacyInstance struct {
		Name                    string `json:"name"`
		TransparencyLog         bool   `json:"transparency_log"`
		CertificateTransparency bool   `json:"certificate_transparency"`
		RootDigest              string `json:"root_digest"`
	}
	legacy, err := json.Marshal(struct {
		Requirements []store.TrustRequirement `json:"trust_requirements"`
		Instances    []legacyInstance         `json:"instances"`
	}{lc.TrustRequirements, []legacyInstance{{Name: "acme", TransparencyLog: true, RootDigest: "sha256:root"}}})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(legacy)
	if got, want := key(false), "sha256:"+hex.EncodeToString(sum[:]); got != want {
		t.Fatalf("optional key %s, want the key without the option %s", got, want)
	}
	if key(true) == key(false) {
		t.Fatal("required leaves the policy key unchanged")
	}
}
