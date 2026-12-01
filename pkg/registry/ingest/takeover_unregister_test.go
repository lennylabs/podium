package ingest_test

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// unregisterOnTake unregisters a layer just before the first §4.6 takeover
// reaches the store, as an unregister that lands while an admin-defined
// layer's cycle runs does.
type unregisterOnTake struct {
	store.Store
	layer string
	done  bool
}

func (s *unregisterOnTake) TakeArtifact(ctx context.Context, tenantID, artifactID string, put *store.ManifestRecord, pending *store.VectorPending, claim store.LayerClaim) ([]store.TakenRow, error) {
	if !s.done {
		s.done = true
		if err := s.DeleteLayerConfig(ctx, tenantID, s.layer); err != nil {
			return nil, err
		}
	}
	return s.Store.TakeArtifact(ctx, tenantID, artifactID, put, pending, claim)
}

// TestTakeover_UnregisterDuringAdminCycle runs an admin-defined layer's cycle
// that takes an ID from bob's user-defined layer while an unregister of the
// admin-defined layer lands. The takeover checks the cycle's claim in its
// transaction, so the cycle reports superseded, the unregistered layer holds
// no live version, and bob's row stays. Before the takeover took the claim,
// the version was stored live on the unregistered layer.
//
// Spec: §4.6 (Collisions), §7.3.1 (Removed artifacts)
func TestTakeover_UnregisterDuringAdminCycle(t *testing.T) {
	ctx := context.Background()
	stores := map[string]func(t *testing.T) store.Store{
		"memory": func(t *testing.T) store.Store { return tkStore(t) },
		"sqlite": func(t *testing.T) store.Store {
			s, err := store.OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			if err := s.CreateTenant(ctx, store.Tenant{ID: "tenant-1", Name: "tenant-1"}); err != nil {
				t.Fatal(err)
			}
			for _, cfg := range []store.LayerConfig{
				{TenantID: "tenant-1", ID: "org", SourceType: "local", Organization: true, Order: 1},
				{TenantID: "tenant-1", ID: "bob-notes", SourceType: "git", UserDefined: true, Owner: "bob", Users: []string{"bob"}, Order: 3},
			} {
				if err := s.PutLayerConfig(ctx, cfg); err != nil {
					t.Fatal(err)
				}
			}
			return s
		},
	}
	for name, open := range stores {
		t.Run(name, func(t *testing.T) {
			base := open(t)
			seedBobRow(t, base)
			if _, _, err := base.ClaimLayerIngest(ctx, "tenant-1", "org", "c1"); err != nil {
				t.Fatal(err)
			}
			st := &unregisterOnTake{Store: base, layer: "org"}
			res := tkIngest(t, st, "org", map[string]string{"ops/x": tkArtifact("1.0.0", "org", "")}, func(r *ingest.Request) {
				r.IngestClaim = "c1"
			})
			rows, err := base.ListManifestsIncludingDeleted(ctx, "tenant-1")
			if err != nil {
				t.Fatal(err)
			}
			var live []string
			for _, r := range rows {
				if r.DeletedAt == nil {
					live = append(live, r.ArtifactID+"@"+r.Version+" "+r.Layer)
				}
			}
			sort.Strings(live)
			got := fmt.Sprintf("superseded=%v live=[%s]", res.Superseded, strings.Join(live, ", "))
			if want := "superseded=true live=[ops/x@0.5.0 bob-notes]"; got != want {
				t.Errorf("admin cycle with an unregister during its takeover:\n got %s\nwant %s", got, want)
			}
		})
	}
}
