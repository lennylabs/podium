package sign_test

import (
	"context"
	"testing"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/sign"
)

// TestVerifyAttestation_TimestampOption verifies on an instance with a
// transparency log under each value of the timestamp option: a bundle whose
// only time is the integrated time of a signed entry timestamp is accepted
// under optional and marked, and refused with the reason time under
// required; the same bundle with an RFC 3161 timestamp is accepted under
// both; on an instance with no transparency log the option changes no
// outcome.
//
// Spec: §4.7.11 (Timestamp option, Acceptance conditions)
func TestVerifyAttestation_TimestampOption(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := sh.New(t)
	setOnly := pgBundle(t, h)
	withTSA := pgBundle(t, h, sh.WithTimestamp(sh.TSAPrimary))
	for _, required := range []bool{false, true} {
		pg := publicGood(t, h)
		pg.TimestampRequired = required
		v, err := sign.VerifyAttestationBundle(ctx, setOnly, pg)
		if required {
			wantReason(t, err, sign.ReasonTime)
		} else if err != nil || !v.SignedEntryTimeOnly {
			t.Fatalf("optional: err %v, SignedEntryTimeOnly %v", err, v != nil && v.SignedEntryTimeOnly)
		}
		v, err = sign.VerifyAttestationBundle(ctx, withTSA, pg)
		if err != nil || v.SignedEntryTimeOnly {
			t.Fatalf("required=%v with an RFC 3161 timestamp: err %v, %+v", required, err, v)
		}
		gh := githubInstance(t, h)
		gh.TimestampRequired = required
		if _, err := sign.VerifyAttestationBundle(ctx, ghBundle(t, h), gh); err != nil {
			t.Fatalf("required=%v on github: %v", required, err)
		}
	}
}
