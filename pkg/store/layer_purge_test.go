package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// purgeStores opens each store the per-layer purge runs on, every one with a
// fresh tenant: memory, SQLite, and Postgres when PODIUM_POSTGRES_DSN is set.
func purgeStores(t *testing.T, tenant string) map[string]Store {
	t.Helper()
	sqlite, err := OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlite.Close() })
	out := map[string]Store{"memory": NewMemory(), "sqlite": sqlite}
	for _, s := range out {
		if err := s.CreateTenant(context.Background(), Tenant{ID: tenant, Name: tenant}); err != nil {
			t.Fatal(err)
		}
	}
	if os.Getenv("PODIUM_POSTGRES_DSN") != "" {
		p, _ := openPostgresOrg(t, tenant)
		out["postgres"] = p
	}
	return out
}

// Spec: §8.4 — PurgeExpiredLayer removes one layer unregistered before the
// cutoff, with its tombstoned manifests, its usage counts, and its vector
// outbox rows, and leaves every other layer; PurgeExpiredArtifactRemovals
// removes the expired removed artifacts of live layers and keeps the rows of
// an unregistered layer that the sweep deferred.
func TestPurgeExpiredLayer_PerLayer(t *testing.T) {
	tenant := fmt.Sprintf("purge-%d", time.Now().UnixNano())
	for name, s := range purgeStores(t, tenant) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			ob := s.(VectorOutbox)
			now := time.Now().UTC()
			for _, l := range []string{"gone", "deferred", "live"} {
				if err := s.PutLayerConfig(ctx, LayerConfig{TenantID: tenant, ID: l, SourceType: "local", LocalPath: "/x/" + l}); err != nil {
					t.Fatal(err)
				}
				rec := ManifestRecord{TenantID: tenant, ArtifactID: l + "/a", Version: "1.0.0", ContentHash: "sha256:" + l, Type: "agent", Description: "d", Layer: l}
				if err := ob.PutManifestWithVectorPending(ctx, rec, VectorPending{TenantID: tenant, ArtifactID: l + "/a", Version: "1.0.0",
					Text: "embed", EnqueuedAt: now, NextRetryAt: now}, ""); err != nil {
					t.Fatal(err)
				}
			}
			// live removes an artifact; gone and deferred are unregistered.
			if err := s.PutManifest(ctx, ManifestRecord{TenantID: tenant, ArtifactID: "live/removed", Version: "1.0.0",
				ContentHash: "sha256:r", Type: "agent", Description: "d", Layer: "live", DeletedAt: &now}); err != nil {
				t.Fatal(err)
			}
			for _, l := range []string{"gone", "deferred"} {
				if err := s.DeleteLayerConfig(ctx, tenant, l); err != nil {
					t.Fatal(err)
				}
			}
			cutoff := time.Now().UTC().Add(time.Second)

			ok, err := s.PurgeExpiredLayer(ctx, tenant, "gone", cutoff)
			miss, merr := s.PurgeExpiredLayer(ctx, tenant, "live", cutoff)
			due, serr := SelectExpiredRemovals(ctx, s, tenant, cutoff)
			if serr != nil {
				t.Fatal(serr)
			}
			removed, rerr := s.PurgeExpiredArtifactRemovals(ctx, tenant, due)
			deleted, _ := s.ListDeletedLayerConfigs(ctx, tenant)
			pending, _ := ob.ListVectorPending(ctx, 10, now.Add(time.Hour))
			rows, _ := s.ListManifestsIncludingDeleted(ctx, tenant)
			held := map[string]bool{}
			for _, m := range rows {
				held[m.ArtifactID] = true
			}
			var pendingLayers []string
			for _, p := range pending {
				pendingLayers = append(pendingLayers, p.Layer)
			}
			got := fmt.Sprintf("%v %v|%v %v|%d %v|%d|%v|%v %v", ok, err, miss, merr, removed, rerr, len(deleted), pendingLayers, held["gone/a"], held["deferred/a"] && !held["live/removed"])
			want := "true <nil>|false <nil>|1 <nil>|1|[deferred live]|false true"
			if len(pendingLayers) == 2 && pendingLayers[0] == "live" {
				want = "true <nil>|false <nil>|1 <nil>|1|[live deferred]|false true"
			}
			if got != want {
				t.Errorf("purged|live layer|removals|tombstoned layers|outbox layers|gone rows held, deferred held and removal gone = %q, want %q", got, want)
			}
		})
	}
}

// Spec: §8.4 — the per-layer purge deletes every row the layer contributed,
// a live one included, and its dependency edges, so a layer later registered
// under the ID is served none of them; the removals purge deletes the edges
// a live layer's removal tombstoned. Before the reconciliation with the
// layer-row lifecycle the per-layer purge deleted only tombstoned versions
// and no edge.
func TestPurgeExpiredLayer_DeletesEveryRowOfTheLayer(t *testing.T) {
	tenant := fmt.Sprintf("purgeall-%d", time.Now().UnixNano())
	for name, s := range purgeStores(t, tenant) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			for _, l := range []string{"gone", "live"} {
				if err := s.PutLayerConfig(ctx, LayerConfig{TenantID: tenant, ID: l, SourceType: "local", LocalPath: "/x/" + l}); err != nil {
					t.Fatal(err)
				}
				if err := s.PutManifest(ctx, ManifestRecord{TenantID: tenant, ArtifactID: l + "/a", Version: "1.0.0",
					ContentHash: "sha256:" + l, Type: "agent", Description: "d", Layer: l}); err != nil {
					t.Fatal(err)
				}
				if err := s.PutDependency(ctx, tenant, DependencyEdge{From: l + "/a", To: "shared/b", Kind: "delegates_to", Layer: l}, ""); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.DeleteLayerConfig(ctx, tenant, "gone"); err != nil {
				t.Fatal(err)
			}
			// A replica of an earlier release writes a live row under the
			// unregistered layer after its unregister.
			if err := s.PutManifest(ctx, ManifestRecord{TenantID: tenant, ArtifactID: "gone/late", Version: "1.0.0",
				ContentHash: "sha256:late", Type: "agent", Description: "d", Layer: "gone"}); err != nil {
				t.Fatal(err)
			}
			cutoff := time.Now().UTC().Add(time.Second)
			if ok, err := s.PurgeExpiredLayer(ctx, tenant, "gone", cutoff); !ok || err != nil {
				t.Fatalf("PurgeExpiredLayer(gone) = %v, %v", ok, err)
			}
			rows, _ := s.ListManifestsIncludingDeleted(ctx, tenant)
			for _, m := range rows {
				if m.Layer == "gone" {
					t.Errorf("row %s@%s of the purged layer survived", m.ArtifactID, m.Version)
				}
			}
			// Re-register gone: no row or edge of the earlier registration
			// is served.
			if err := s.PutLayerConfig(ctx, LayerConfig{TenantID: tenant, ID: "gone", SourceType: "local", LocalPath: "/x/gone"}); err != nil {
				t.Fatal(err)
			}
			edges, err := s.DependentsOf(ctx, tenant, "shared/b")
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range edges {
				if e.Layer == "gone" {
					t.Errorf("edge %+v of the purged layer is served after the ID is registered again", e)
				}
			}
			if len(edges) != 1 {
				t.Errorf("edges into shared/b = %+v, want live's edge only", edges)
			}
		})
	}
}
