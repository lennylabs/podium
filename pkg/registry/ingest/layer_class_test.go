package ingest_test

import (
	"context"
	"errors"
	"testing"
	"testing/fstest"

	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// classFailStore fails one of the reads or the deletion the §4.6 class rule
// makes, so a test can check that the cycle fails rather than ingesting
// without the rule.
type classFailStore struct {
	store.Store
	failLive, failDeleted, failDelete bool
}

var errClassStore = errors.New("store unavailable")

func (s *classFailStore) ListLayerConfigs(ctx context.Context, tenantID string) ([]store.LayerConfig, error) {
	if s.failLive {
		return nil, errClassStore
	}
	return s.Store.ListLayerConfigs(ctx, tenantID)
}

func (s *classFailStore) ListDeletedLayerConfigs(ctx context.Context, tenantID string) ([]store.LayerConfig, error) {
	if s.failDeleted {
		return nil, errClassStore
	}
	return s.Store.ListDeletedLayerConfigs(ctx, tenantID)
}

func (s *classFailStore) TakeArtifact(ctx context.Context, tenantID, artifactID string, put *store.ManifestRecord, pending *store.VectorPending, claim store.LayerClaim) ([]store.TakenRow, error) {
	if s.failDelete {
		return nil, errClassStore
	}
	return s.Store.TakeArtifact(ctx, tenantID, artifactID, put, pending, claim)
}

// Spec: §4.6 (Collisions) — the collision check and the takeover need the
// classes of the tenant's layers, so a cycle whose class read or takeover
// deletion fails fails as a whole and stores nothing, rather than applying
// the rule of the wrong class.
func TestIngest_LayerClassFailuresFailTheCycle(t *testing.T) {
	t.Parallel()
	for name, fs := range map[string]*classFailStore{
		"live layers":    {failLive: true},
		"deleted layers": {failDeleted: true},
		"takeover":       {failDelete: true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			base := newStore(t)
			for _, cfg := range []store.LayerConfig{
				{TenantID: "tenant-1", ID: "org", SourceType: "local"},
				{TenantID: "tenant-1", ID: "bob-notes", SourceType: "git", UserDefined: true, Owner: "bob", Users: []string{"bob"}},
			} {
				if err := base.PutLayerConfig(ctx, cfg); err != nil {
					t.Fatalf("PutLayerConfig: %v", err)
				}
			}
			ingestOne(t, base, "bob-notes", "ops/runbook", agentArtifact("bob"))
			fs.Store = base
			_, err := ingest.Ingest(ctx, fs, ingest.Request{
				TenantID: "tenant-1", LayerID: "org", Files: fstest.MapFS{
					"ops/runbook/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentArtifact("org"))},
				},
			})
			if !errors.Is(err, errClassStore) {
				t.Fatalf("err = %v, want the store error", err)
			}
			got, err := base.GetManifest(ctx, "tenant-1", "bob-notes", "ops/runbook", "1.0.0")
			if err != nil || got.Layer != "bob-notes" {
				t.Errorf("stored row = %+v, %v; want bob-notes's row untouched", got, err)
			}
		})
	}
}
