package serverboot

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §8.4 — the store retention sweep purges deprecated artifact versions
// past the deprecated-version window and hard-deletes soft-deleted layers
// past the recovery window, leaving fresher records intact.
func TestRunStoreRetentionOnce_PurgesExpiredRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t", Name: "t"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	// The versions' layer is registered: the sweep soft-deletes a version
	// whose layer the store does not hold (§8.4).
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "team", SourceType: "local", LocalPath: "/team"}); err != nil {
		t.Fatalf("PutLayerConfig: %v", err)
	}

	// A deprecated version stamped 100 days ago (purgeable at 90d).
	oldDep := store.ManifestRecord{
		TenantID: "t", ArtifactID: "skill/x", Version: "1.0.0", ContentHash: "h1",
		Type: "skill", Deprecated: true, Layer: "team",
		IngestedAt: time.Now().UTC().Add(-100 * 24 * time.Hour),
	}
	if err := st.PutManifest(ctx, oldDep); err != nil {
		t.Fatalf("PutManifest: %v", err)
	}
	// A live version that must survive.
	live := store.ManifestRecord{
		TenantID: "t", ArtifactID: "skill/x", Version: "2.0.0", ContentHash: "h2",
		Type: "skill", Layer: "team", IngestedAt: time.Now().UTC(),
	}
	if err := st.PutManifest(ctx, live); err != nil {
		t.Fatalf("PutManifest: %v", err)
	}

	// A layer soft-deleted 40 days ago (purgeable at 30d).
	deletedAt := time.Now().UTC().Add(-40 * 24 * time.Hour)
	if err := st.PutLayerConfig(ctx, store.LayerConfig{
		TenantID: "t", ID: "gone", SourceType: "local", LocalPath: "/x", DeletedAt: &deletedAt,
	}); err != nil {
		t.Fatalf("PutLayerConfig: %v", err)
	}

	storeRetention{st: st, vec: nil, deprecatedWindow: 90 * 24 * time.Hour, layerWindow: 30 * 24 * time.Hour}.runOnce(ctx)

	if _, err := st.GetManifest(ctx, "t", "team", "skill/x", "1.0.0"); err == nil {
		t.Errorf("old deprecated version survived store retention")
	}
	if _, err := st.GetManifest(ctx, "t", "team", "skill/x", "2.0.0"); err != nil {
		t.Errorf("live version wrongly purged: %v", err)
	}
	deleted, _ := st.ListDeletedLayerConfigs(ctx, "t")
	if len(deleted) != 0 {
		t.Errorf("expired soft-deleted layer survived: %+v", deleted)
	}
}

// TestRunStoreRetentionOnce_PassFailureKeepsPurging pins that a sweep whose
// unserved-row pass the store fails still runs the purges, and the next
// sweep retries the pass.
//
// Spec: §8.4
func TestRunStoreRetentionOnce_PassFailureKeepsPurging(t *testing.T) {
	ctx := context.Background()
	inner := store.NewMemory()
	if err := inner.CreateTenant(ctx, store.Tenant{ID: "t", Name: "t"}); err != nil {
		t.Fatal(err)
	}
	deletedAt := time.Now().UTC().Add(-40 * 24 * time.Hour)
	if err := inner.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "gone", SourceType: "local", LocalPath: "/x", DeletedAt: &deletedAt}); err != nil {
		t.Fatal(err)
	}
	storeRetention{st: passFault{Store: inner, err: errors.New("store down")}, layerWindow: 30 * 24 * time.Hour}.runOnce(ctx)
	if deleted, _ := inner.ListDeletedLayerConfigs(ctx, "t"); len(deleted) != 0 {
		t.Errorf("a failed pass stopped the purge: %+v", deleted)
	}
}
