package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// Spec: §8.4 — SQLite compares stored times with a cutoff in time order at
// sub-second boundaries: a tombstone 1 ns after the cutoff is not before it,
// and a retry time 20 ms before now is due. RFC3339Nano text drops trailing
// zeros, so before the fix the text order disagreed with the time order on
// every such boundary, on any platform clock.
func TestSQLite_SubSecondTimeComparisons(t *testing.T) {
	ctx := context.Background()
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.CreateTenant(ctx, Tenant{ID: "t", Name: "t"}); err != nil {
		t.Fatal(err)
	}
	cutoff := time.Date(2026, 1, 1, 0, 0, 0, 120000000, time.UTC) // text …00.12Z
	after := cutoff.Add(time.Nanosecond)                          // text …00.120000001Z
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}

	// The layer row's tombstone, read by the per-layer purge.
	if err := s.PutLayerConfig(ctx, LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/x"}); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE layer_configs SET deleted_at = ? WHERE id = 'L'`, after.Format(time.RFC3339Nano))
	if ok, err := s.PurgeExpiredLayer(ctx, "t", "L", cutoff); ok || err != nil {
		t.Errorf("PurgeExpiredLayer of a layer unregistered 1 ns after the cutoff = %v, %v; want false", ok, err)
	}

	// A deprecated version deprecated 1 ns after the cutoff.
	if err := s.PutManifest(ctx, ManifestRecord{TenantID: "t", ArtifactID: "a", Version: "1.0.0", ContentHash: "h",
		Type: "agent", Description: "d", Layer: "live"}); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE manifests SET deprecated = 1, deprecated_at = ? WHERE artifact_id = 'a'`, after.Format(time.RFC3339Nano))
	versions := []ManifestRecord{{TenantID: "t", ArtifactID: "a", Version: "1.0.0", Layer: "live"}}
	if n, err := s.PurgeDeprecatedVersions(ctx, "t", versions, cutoff); n != 0 || err != nil {
		t.Errorf("PurgeDeprecatedVersions = %d, %v; want the version deprecated after the cutoff kept", n, err)
	}

	// A dependency edge tombstoned 1 ns after the cutoff.
	if err := s.PutDependency(ctx, "t", DependencyEdge{From: "a", To: "b", Kind: "delegates_to", Layer: "live"}, ""); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE dependencies SET deleted_at = ? WHERE from_artifact = 'a'`, after.Format(time.RFC3339Nano))
	if _, err := s.PurgeExpiredArtifactRemovals(ctx, "t", RemovedRows{EdgesBefore: cutoff}); err != nil {
		t.Fatal(err)
	}
	var edges int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dependencies`).Scan(&edges); err != nil || edges != 1 {
		t.Errorf("edges after the removals purge = %d, %v; want the edge tombstoned after the cutoff kept", edges, err)
	}

	// An outbox row due 20 ms before now.
	due := time.Date(2026, 1, 1, 0, 0, 0, 100000000, time.UTC) // text …00.1Z
	if err := s.PutManifestWithVectorPending(ctx, ManifestRecord{TenantID: "t", ArtifactID: "o", Version: "1.0.0",
		ContentHash: "ho", Type: "agent", Description: "d", Layer: "live"},
		VectorPending{TenantID: "t", ArtifactID: "o", Version: "1.0.0", Text: "x", EnqueuedAt: due, NextRetryAt: due}, ""); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListVectorPending(ctx, 10, cutoff)
	if err != nil || len(rows) != 1 {
		t.Errorf("ListVectorPending at …00.12 = %+v, %v; want the row due at …00.1", rows, err)
	}
}

// Spec: §8.4, §7.3.1 (Concurrent writes of a layer) — RegisterLayerConfig
// with unlessLive writes a row that is absent or soft-deleted, tombstoning an
// earlier registration's rows, and refuses a live row with ErrLayerLive,
// writing nothing.
func TestRegisterLayerConfigUnlessLive(t *testing.T) {
	tenant := fmt.Sprintf("unless-%d", time.Now().UnixNano())
	for name, s := range purgeStores(t, tenant) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			cfg := LayerConfig{TenantID: tenant, ID: "L", SourceType: "local", LocalPath: "/x"}
			if _, err := s.RegisterLayerConfig(ctx, cfg, nil, true); err != nil {
				t.Fatalf("absent row: %v", err)
			}
			read, err := s.GetLayerConfig(ctx, tenant, "L")
			if err != nil {
				t.Fatal(err)
			}
			cfg.LocalPath = "/y"
			if _, err := s.RegisterLayerConfig(ctx, cfg, &read, true); !errors.Is(err, ErrLayerLive) {
				t.Errorf("live row: %v, want ErrLayerLive", err)
			}
			if got, _ := s.GetLayerConfig(ctx, tenant, "L"); got.LocalPath != "/x" {
				t.Errorf("the refused write changed the live row: %+v", got)
			}
			if err := s.PutManifest(ctx, ManifestRecord{TenantID: tenant, ArtifactID: "L/a", Version: "1.0.0", ContentHash: "h",
				Type: "agent", Description: "d", Layer: "L"}); err != nil {
				t.Fatal(err)
			}
			if err := s.DeleteLayerConfig(ctx, tenant, "L"); err != nil {
				t.Fatal(err)
			}
			if live, err := s.RegisterLayerConfig(ctx, cfg, &read, true); err != nil || live {
				t.Fatalf("soft-deleted row: live=%v err=%v", live, err)
			}
			if got, err := s.GetLayerConfig(ctx, tenant, "L"); err != nil || got.LocalPath != "/y" {
				t.Errorf("registration over the soft-deleted row = %+v, %v", got, err)
			}
			if _, err := s.GetManifest(ctx, tenant, "L", "L/a", "1.0.0"); !errors.Is(err, ErrNotFound) {
				t.Errorf("the earlier registration's version is served after the registration: %v", err)
			}
		})
	}
}

// Spec: §4.7 (Domain embeddings), §8.4 — the pending deletion of a DOMAIN.md
// embedding is kept per tenant, layer, and path, and goes with the purge of
// its layer and of its record.
func TestDomainEmbeddingsPending(t *testing.T) {
	tenant := fmt.Sprintf("dpend-%d", time.Now().UnixNano())
	for name, s := range purgeStores(t, tenant) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			for _, l := range []string{"gone", "live"} {
				if err := s.PutLayerConfig(ctx, LayerConfig{TenantID: tenant, ID: l, SourceType: "local", LocalPath: "/x/" + l}); err != nil {
					t.Fatal(err)
				}
				if err := s.PutDomain(ctx, DomainRecord{TenantID: tenant, Layer: l, Path: "p", Raw: []byte("x")}, ""); err != nil {
					t.Fatal(err)
				}
				for range 2 {
					if err := s.SetDomainEmbeddingPending(ctx, tenant, DomainKey{Layer: l, Path: "p"}, true); err != nil {
						t.Fatal(err)
					}
				}
			}
			want := func(step string, keys ...DomainKey) {
				t.Helper()
				got, err := s.ListDomainEmbeddingsPending(ctx, tenant)
				if err != nil || fmt.Sprint(got) != fmt.Sprint(append([]DomainKey{}, keys...)) {
					t.Errorf("%s: pending = %+v, %v; want %+v", step, got, err, keys)
				}
			}
			want("marked", DomainKey{"gone", "p"}, DomainKey{"live", "p"})
			if err := s.DeleteLayerConfig(ctx, tenant, "gone"); err != nil {
				t.Fatal(err)
			}
			if ok, err := s.PurgeExpiredLayer(ctx, tenant, "gone", time.Now().Add(time.Hour)); !ok || err != nil {
				t.Fatalf("PurgeExpiredLayer = %v, %v", ok, err)
			}
			want("after the layer purge", DomainKey{"live", "p"})
			if err := s.SoftDeleteDomains(ctx, tenant, "live", []string{"p"}, time.Now().UTC().Add(-time.Minute), ""); err != nil {
				t.Fatal(err)
			}
			rows, err := SelectExpiredRemovals(ctx, s, tenant, time.Now().UTC())
			if err != nil || len(rows.Domains) != 1 {
				t.Fatalf("selected removals = %+v, %v", rows, err)
			}
			if _, err := s.PurgeExpiredArtifactRemovals(ctx, tenant, rows); err != nil {
				t.Fatal(err)
			}
			want("after the record's purge")
			if err := s.SetDomainEmbeddingPending(ctx, tenant, DomainKey{Layer: "live", Path: "q"}, true); err != nil {
				t.Fatal(err)
			}
			if err := s.SetDomainEmbeddingPending(ctx, tenant, DomainKey{Layer: "live", Path: "q"}, false); err != nil {
				t.Fatal(err)
			}
			want("after a clear")
		})
	}
}
