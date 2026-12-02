package serverboot

import (
	"context"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector/vectortest"
)

// Spec: §8.4 — on a managed backend, a layer purge whose read of the layer's
// versions for the post-purge deletion fails still purges the layer; the
// read failure is logged and the deletion is skipped.
func TestStoreRetention_LayerPurgeWithoutItsVersionRead(t *testing.T) {
	ctx := context.Background()
	mem := store.NewMemory()
	if err := mem.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "gone", SourceType: "local", LocalPath: "/x"}); err != nil {
		t.Fatal(err)
	}
	if err := mem.DeleteLayerConfig(ctx, "t", "gone"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(time.Hour)
	storeRetention{st: retentionFaults{Store: mem, fail: "manifests"}, vec: vectortest.NewManaged(8), layerWindow: time.Minute,
		now: func() time.Time { return now }}.purgeExpiredLayers(ctx, now.Add(-time.Minute))
	if left, _ := mem.ListDeletedLayerConfigs(ctx, "t"); len(left) != 0 {
		t.Errorf("%d unregistered layer(s) left, want the layer purged", len(left))
	}
}
