package ingest_test

import (
	"context"
	"errors"
	"testing"

	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// retryFaultStore drives the branches of an admin-defined layer's commit
// retry. lateHolder stores a row of an unknown layer at the placed version
// once the cycle has listed the rows, and failReclass then fails the second
// read of the layer classes. refuse makes every takeover with a put refuse,
// and failHolderRead fails the read of the holder that follows a refusal.
type retryFaultStore struct {
	store.Store
	lateHolder, failReclass, refuse, failHolderRead bool
	refused                                         bool
	lists, classReads                               int
}

var errRetryFault = errors.New("store unavailable")

func (s *retryFaultStore) ListManifestsIncludingDeleted(ctx context.Context, tenantID string) ([]store.ManifestRecord, error) {
	rows, err := s.Store.ListManifestsIncludingDeleted(ctx, tenantID)
	s.lists++
	if err == nil && s.lateHolder && s.lists == 1 {
		err = s.PutManifest(ctx, store.ManifestRecord{TenantID: tenantID, ArtifactID: "ops/x", Version: "1.0.0",
			Layer: "late-layer", ContentHash: "sha256:late", Type: "agent"})
	}
	return rows, err
}

func (s *retryFaultStore) ListDeletedLayerConfigs(ctx context.Context, tenantID string) ([]store.LayerConfig, error) {
	s.classReads++
	if s.failReclass && s.classReads > 1 {
		return nil, errRetryFault
	}
	return s.Store.ListDeletedLayerConfigs(ctx, tenantID)
}

func (s *retryFaultStore) TakeArtifact(ctx context.Context, tenantID, artifactID string, put *store.ManifestRecord, pending *store.VectorPending, claim store.LayerClaim) ([]store.TakenRow, error) {
	if put != nil && s.refuse {
		s.refused = true
		return nil, store.ErrImmutableViolation
	}
	return s.Store.TakeArtifact(ctx, tenantID, artifactID, put, pending, claim)
}

func (s *retryFaultStore) GetManifest(ctx context.Context, tenantID, artifactID, version string) (store.ManifestRecord, error) {
	if s.refused && s.failHolderRead {
		return store.ManifestRecord{}, errRetryFault
	}
	return s.Store.GetManifest(ctx, tenantID, artifactID, version)
}

// Spec: §7.3.1 (A version another layer holds), §4.6 (Collisions) — the
// admin-defined layer's commit retry fails the cycle when it cannot read the
// classes of the tenant's layers or the holder of a refused version, rather
// than guessing the holder's class, and a refusal that no row explains is a
// conflict that carries no hash and is not marked concurrent.
func TestTakeover_CommitRetryFaults(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, fs *retryFaultStore) (*ingest.Result, error) {
		t.Helper()
		fs.Store = tkStore(t)
		return ingest.Ingest(context.Background(), fs, ingest.Request{TenantID: "tenant-1", LayerID: "org",
			Files: tkFiles(map[string]string{"ops/x": tkArtifact("1.0.0", "org", "")})})
	}
	t.Run("class read of an unknown holder", func(t *testing.T) {
		if _, err := run(t, &retryFaultStore{lateHolder: true, failReclass: true}); !errors.Is(err, errRetryFault) {
			t.Errorf("err = %v, want the store failure", err)
		}
	})
	t.Run("holder read after a refusal", func(t *testing.T) {
		if _, err := run(t, &retryFaultStore{refuse: true, failHolderRead: true}); !errors.Is(err, errRetryFault) {
			t.Errorf("err = %v, want the store failure", err)
		}
	})
	t.Run("refusal with no holder", func(t *testing.T) {
		res, err := run(t, &retryFaultStore{refuse: true})
		if err != nil {
			t.Fatalf("Ingest: %v", err)
		}
		if len(res.Conflicts) != 1 {
			t.Fatalf("conflicts = %+v, want one", res.Conflicts)
		}
		want := ingest.ConflictReport{ArtifactID: "ops/x", Version: "1.0.0", NewHash: res.Conflicts[0].NewHash}
		if res.Conflicts[0] != want {
			t.Errorf("conflicts = %+v, want %+v", res.Conflicts, want)
		}
	})
}
