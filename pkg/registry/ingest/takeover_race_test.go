package ingest_test

import (
	"context"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
)

// refusingTakeStore stores a user-defined layer's row at the placed version
// and refuses the first takeover as the store refuses a put of a version
// another layer holds, as a user put that commits after the store's last
// takeover round does.
type refusingTakeStore struct {
	store.Store
	refused bool
	always  bool
}

func (s *refusingTakeStore) TakeArtifact(ctx context.Context, tenantID, artifactID string, put *store.ManifestRecord, pending *store.VectorPending, claim store.LayerClaim) ([]store.TakenRow, error) {
	if put != nil && (!s.refused || s.always) {
		s.refused = true
		racing := *put
		racing.Layer, racing.ContentHash = "bob-notes", "sha256:bob"
		if err := s.PutManifest(ctx, racing); err != nil {
			return nil, err
		}
		return nil, store.ErrVersionHeldByOtherLayer
	}
	return s.Store.TakeArtifact(ctx, tenantID, artifactID, put, pending, claim)
}

// Spec: §7.3.1 (A version another layer holds), §4.6 (Collisions) — when the
// commit is refused because a user-defined layer's row holds the version, the
// admin-defined layer's cycle checks the holder's class again and takes the
// row in a new round, rather than answering ingest.collision.
func TestTakeover_CommitRefusedByUserRowIsRetried(t *testing.T) {
	t.Parallel()
	st := &refusingTakeStore{Store: tkStore(t)}
	res := tkIngest(t, st, "org", map[string]string{"ops/x": tkArtifact("1.0.0", "org", "")}, nil)
	if res.Accepted != 1 || len(res.Rejected) != 0 || len(res.Conflicts) != 0 {
		t.Errorf("org cycle = %+v, want ops/x accepted", res)
	}
	if got := tkRows(t, st.Store, "ops/x"); got != "1.0.0 org" {
		t.Errorf("rows of ops/x = %q, want only org's", got)
	}
}

// Spec: §7.3.1 (A version another layer holds) — a user-defined layer's row
// that still holds the version after the bounded takeover rounds is reported
// as a conflict with no content hash and no removal state, never as
// ingest.collision.
func TestTakeover_UserRowOutlastingTheRoundsIsAHashFreeConflict(t *testing.T) {
	t.Parallel()
	st := &refusingTakeStore{Store: tkStore(t), always: true}
	res := tkIngest(t, st, "org", map[string]string{"ops/x": tkArtifact("1.0.0", "org", "")}, nil)
	if len(res.Rejected) != 0 || len(res.Conflicts) != 1 || res.Conflicts[0].OldHash != "" || res.Conflicts[0].Removed {
		t.Errorf("org cycle = %+v, want one hash-free conflict and no rejection", res)
	}
}
