package ingest_test

import (
	"context"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/ingest"
)

// Spec: §7.3.1 (A version another layer holds) — a row with the same bytes
// that another admin-defined layer stores after this cycle's read is met at
// the commit and answered as a collision with no hash, as the same row met at
// the collision step is; a user-defined layer's same-bytes row is taken.
func TestCommit_SameBytesOfAnotherLayerAnswer(t *testing.T) {
	t.Parallel()
	src := tkArtifact("1.0.0", "same", "")
	for name, tc := range map[string]struct {
		racer    string
		wantRows string
	}{
		"admin-defined racer": {racer: "fin", wantRows: "1.0.0 fin"},
		"user-defined racer":  {racer: "bob-notes", wantRows: "1.0.0 org"},
	} {
		t.Run(name, func(t *testing.T) {
			st := tkStore(t)
			raced := false
			res := tkIngest(t, st, "org", map[string]string{"ops/x": src}, func(req *ingest.Request) {
				req.Signer = func(context.Context, string) (string, error) {
					if !raced {
						raced = true
						tkIngest(t, st, tc.racer, map[string]string{"ops/x": src}, nil)
					}
					return "sig", nil
				}
			})
			switch tc.racer {
			case "fin":
				if len(res.Rejected) != 1 || res.Rejected[0].Code != "ingest.collision" ||
					res.Rejected[0].Reason != (layer.Collision{ArtifactID: "ops/x"}).Reason() || res.Accepted != 0 {
					t.Errorf("org cycle = %+v, want only the ops/x collision", res)
				}
			default:
				if res.Accepted != 1 || len(res.Rejected) != 0 || len(res.Conflicts) != 0 {
					t.Errorf("org cycle = %+v, want ops/x accepted", res)
				}
			}
			if got := tkRows(t, st, "ops/x"); got != tc.wantRows {
				t.Errorf("rows of ops/x = %q, want %q", got, tc.wantRows)
			}
		})
	}
}
