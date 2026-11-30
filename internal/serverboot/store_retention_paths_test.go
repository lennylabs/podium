package serverboot

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// retentionFaults fails one store read or write of the sweep, by name.
type retentionFaults struct {
	store.Store
	fail string
}

var errRetentionFault = errors.New("db down")

func (f retentionFaults) ListDeletedLayerConfigs(ctx context.Context, tenant string) ([]store.LayerConfig, error) {
	if f.fail == "deleted" {
		return nil, errRetentionFault
	}
	return f.Store.ListDeletedLayerConfigs(ctx, tenant)
}

func (f retentionFaults) PurgeExpiredLayer(ctx context.Context, tenant, layerID string, before time.Time) (bool, error) {
	if f.fail == "purge" {
		return false, errRetentionFault
	}
	return f.Store.PurgeExpiredLayer(ctx, tenant, layerID, before)
}

func (f retentionFaults) ListManifestsIncludingDeleted(ctx context.Context, tenant string) ([]store.ManifestRecord, error) {
	if f.fail == "manifests" {
		return nil, errRetentionFault
	}
	return f.Store.ListManifestsIncludingDeleted(ctx, tenant)
}

func (f retentionFaults) ListDomains(ctx context.Context, tenant string) ([]store.DomainRecord, error) {
	if f.fail == "domains" {
		return nil, errRetentionFault
	}
	return f.Store.ListDomains(ctx, tenant)
}

// layerlessFaults is a managed-like backend whose check or key deletes fail.
type layerlessFaults struct {
	*vector.Memory
	fail string
}

func (l layerlessFaults) HasRowsWithoutLayer(context.Context, string) (bool, error) {
	if l.fail == "check" {
		return false, errRetentionFault
	}
	return true, nil
}

func (l layerlessFaults) Delete(ctx context.Context, tenant, layerID, id, version string) error {
	if l.fail == "delete-"+version {
		return errRetentionFault
	}
	return l.Memory.Delete(ctx, tenant, layerID, id, version)
}

// Spec: §8.4 — every failure on the way to a layer's purge leaves that layer
// unregistered and unpurged for the next sweep; a vector-side failure counts
// as a deferral and a store-side one is logged.
func TestStoreRetention_FailurePathsKeepTheLayer(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, storeFail, vecFail string
		deferred                 int
	}{
		{"list unregistered layers", "deleted", "", 0},
		{"purge write", "purge", "", 0},
		{"layerless check", "", "check", 1},
		{"list manifests", "manifests", "", 1},
		{"artifact key delete", "", "delete-1.0.0", 1},
		{"list domains", "domains", "", 1},
		{"domain key delete", "", "delete-" + legacyDomainVersion, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mem := store.NewMemory()
			if err := mem.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
				t.Fatal(err)
			}
			vec := layerlessFaults{Memory: vector.NewMemory(8), fail: tc.vecFail}
			if err := mem.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "gone", SourceType: "local", LocalPath: "/x"}); err != nil {
				t.Fatal(err)
			}
			if err := mem.PutManifest(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: "gone/a", Version: "1.0.0",
				ContentHash: "sha256:a", Type: "agent", Description: "d", Layer: "gone"}); err != nil {
				t.Fatal(err)
			}
			if err := mem.PutDomain(ctx, store.DomainRecord{TenantID: "t", Layer: "gone", Path: "gone", Raw: []byte("---\ndescription: d\n---\n")}); err != nil {
				t.Fatal(err)
			}
			if err := mem.DeleteLayerConfig(ctx, "t", "gone"); err != nil {
				t.Fatal(err)
			}
			deferred := 0
			now := time.Now().UTC().Add(time.Hour)
			storeRetention{st: retentionFaults{Store: mem, fail: tc.storeFail}, vec: vec, onDeferred: func() { deferred++ },
				layerWindow: time.Minute, now: func() time.Time { return now }}.runOnce(ctx)
			if left, _ := mem.ListDeletedLayerConfigs(ctx, "t"); len(left) != 1 || deferred != tc.deferred {
				t.Errorf("unregistered layers %d, deferrals %d; want the layer kept and %d deferral(s)", len(left), deferred, tc.deferred)
			}
		})
	}
}

// Spec: §7.3.1 (Removed artifacts), §8.4 — a removed artifact of a live layer
// ends its window on its own clock, and a sweep with no layer window purges
// no layer.
func TestStoreRetention_RemovalsAndNoLayerWindow(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	gone := time.Now().UTC().Add(-time.Hour)
	if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: "live/removed", Version: "1.0.0",
		ContentHash: "sha256:r", Type: "agent", Description: "d", Layer: "live", DeletedAt: &gone}); err != nil {
		t.Fatal(err)
	}
	expiredLayers(t, st, vector.NewMemory(8), "unreg")
	storeRetention{st: st}.runOnce(ctx)
	if left, _ := st.ListDeletedLayerConfigs(ctx, "t"); len(left) != 1 {
		t.Errorf("a sweep with no layer window purged a layer")
	}
	storeRetention{st: st, layerWindow: time.Minute}.runOnce(ctx)
	rows, _ := st.ListManifestsIncludingDeleted(ctx, "t")
	for _, m := range rows {
		if m.ArtifactID == "live/removed" {
			t.Errorf("the expired removed artifact survived the sweep")
		}
	}
}
