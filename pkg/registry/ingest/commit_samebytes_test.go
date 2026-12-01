package ingest_test

import (
	"context"
	"testing"

	"github.com/lennylabs/podium/pkg/registry/ingest"
)

// Spec: §7.3.1 (Ingest cases), §4.6 (Collisions) — when another
// admin-defined layer stores the same bytes at the version after this cycle's
// pre-check found it free, here inside this cycle's signing, the commit is
// refused: the cycle does not report the other layer's row as its own
// accepted version, and the row stays the other layer's.
func TestCommit_SameBytesOfAnotherLayerAreNotAccepted(t *testing.T) {
	t.Parallel()
	st := tkStore(t)
	src := tkArtifact("1.0.0", "same", "")
	raced := false
	res := tkIngest(t, st, "org", map[string]string{"ops/x": src}, func(req *ingest.Request) {
		req.Signer = func(context.Context, string) (string, error) {
			if !raced {
				raced = true
				tkIngest(t, st, "fin", map[string]string{"ops/x": src}, nil)
			}
			return "sig", nil
		}
	})
	if res.Accepted != 0 || len(res.Ingested) != 0 || len(res.Conflicts)+len(res.Rejected) != 1 {
		t.Errorf("org cycle = %+v, want ops/x refused and not reported as ingested", res)
	}
	if got := tkRows(t, st, "ops/x"); got != "1.0.0 fin" {
		t.Errorf("rows of ops/x = %q, want fin's", got)
	}
}
