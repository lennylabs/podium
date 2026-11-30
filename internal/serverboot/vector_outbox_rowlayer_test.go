package serverboot

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// layerReadFails fails the layer read, as an unreachable store does.
type layerReadFails struct{ *store.Memory }

func (layerReadFails) GetLayerConfig(context.Context, string, string) (store.LayerConfig, error) {
	return store.LayerConfig{}, errors.New("db down")
}

// manifestReadFails fails the manifest read.
type manifestReadFails struct{ *store.Memory }

func (manifestReadFails) GetManifest(context.Context, string, string, string) (store.ManifestRecord, error) {
	return store.ManifestRecord{}, errors.New("db down")
}

// Spec: §4.7 — a row queued with no layer is written with its manifest's
// layer, and dropped when its manifest is gone; a store read that fails keeps
// the row for a retry rather than writing or dropping it.
func TestVectorOutbox_RowLayerResolution(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "pub", SourceType: "local", LocalPath: "/x"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: "a", Version: "1.0.0",
		ContentHash: "sha256:a", Type: "agent", Description: "d", Layer: "pub"}); err != nil {
		t.Fatal(err)
	}
	w := &vectorDrainWorker{layers: st}
	legacy := store.VectorPending{TenantID: "t", ArtifactID: "a", Version: "1.0.0"}
	if l, keep, err := w.rowLayer(ctx, legacy); l != "pub" || !keep || err != nil {
		t.Errorf("legacy row = %q, %v, %v; want written for pub", l, keep, err)
	}
	if _, keep, err := w.rowLayer(ctx, store.VectorPending{TenantID: "t", ArtifactID: "gone", Version: "1.0.0"}); keep || err != nil {
		t.Errorf("row without a manifest: keep=%v err=%v; want dropped", keep, err)
	}
	for name, ls := range map[string]outboxLayerStore{"layer": layerReadFails{st}, "manifest": manifestReadFails{st}} {
		w := &vectorDrainWorker{layers: ls}
		if _, keep, err := w.rowLayer(ctx, legacy); keep || err == nil {
			t.Errorf("%s read fails: keep=%v err=%v; want an error", name, keep, err)
		}
	}

	// A failed read leaves the row queued with a retry.
	now := time.Now().UTC()
	if err := st.PutManifestWithVectorPending(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: "b", Version: "1.0.0",
		ContentHash: "sha256:b", Type: "agent", Description: "d", Layer: "pub"},
		store.VectorPending{TenantID: "t", ArtifactID: "b", Version: "1.0.0", Text: "x", EnqueuedAt: now, NextRetryAt: now}); err != nil {
		t.Fatal(err)
	}
	dw := &vectorDrainWorker{outbox: st, vec: vector.NewMemory(8), embedder: fakeEmbedder{dim: 8}, interval: time.Second, batch: 10, layers: layerReadFails{st}}
	dw.runOnce(ctx, now)
	rows, _ := st.ListVectorPending(ctx, 10, now.Add(24*time.Hour))
	if len(rows) != 1 || rows[0].Attempts != 1 {
		t.Errorf("outbox after a failed layer read = %+v, want the row kept with one attempt", rows)
	}
}
