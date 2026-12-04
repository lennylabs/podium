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

// deletedLayersFail fails the read of the unregistered layers.
type deletedLayersFail struct{ *store.Memory }

func (deletedLayersFail) ListDeletedLayerConfigs(context.Context, string) ([]store.LayerConfig, error) {
	return nil, errors.New("db down")
}

// manifestReadFails fails the manifest read.
type manifestReadFails struct{ *store.Memory }

func (manifestReadFails) GetManifest(context.Context, string, string, string, string) (store.ManifestRecord, error) {
	return store.ManifestRecord{}, errors.New("db down")
}

// Spec: §4.7, §13.4 (Key migrations) — a row queued with no layer belongs to
// a manifest stored with no layer, because the key migration gave every
// other such row its manifest's layer: it is written with no layer, and
// dropped when that manifest is gone; a store read that fails keeps the row
// for a retry rather than writing or dropping it.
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
	if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: "bare", Version: "1.0.0",
		ContentHash: "sha256:bare", Type: "agent", Description: "d"}); err != nil {
		t.Fatal(err)
	}
	w := &vectorDrainWorker{layers: st}
	legacy := store.VectorPending{TenantID: "t", ArtifactID: "bare", Version: "1.0.0"}
	if l, action, err := w.rowLayer(ctx, legacy); l != "" || action != rowWrite || err != nil {
		t.Errorf("legacy row = %q, %v, %v; want written with no layer", l, action, err)
	}
	keyed := store.VectorPending{TenantID: "t", ArtifactID: "a", Version: "1.0.0", Layer: "pub"}
	if l, action, err := w.rowLayer(ctx, keyed); l != "pub" || action != rowWrite || err != nil {
		t.Errorf("row of pub = %q, %v, %v; want written for pub", l, action, err)
	}
	if _, action, err := w.rowLayer(ctx, store.VectorPending{TenantID: "t", ArtifactID: "gone", Version: "1.0.0"}); action != rowDrop || err != nil {
		t.Errorf("row without a manifest: action=%v err=%v; want dropped", action, err)
	}
	for name, ls := range map[string]outboxLayerStore{"layer": layerReadFails{st}, "manifest": manifestReadFails{st}, "deleted layers": deletedLayersFail{st}} {
		w := &vectorDrainWorker{layers: ls}
		row := keyed
		if name == "manifest" {
			row = legacy
		}
		if name == "deleted layers" {
			row = store.VectorPending{TenantID: "t", ArtifactID: "a", Version: "1.0.0", Layer: "never"}
		}
		if _, action, err := w.rowLayer(ctx, row); action == rowWrite || err == nil {
			t.Errorf("%s read fails: action=%v err=%v; want an error", name, action, err)
		}
	}

	// A failed read leaves the row queued with a retry.
	now := time.Now().UTC()
	if err := st.PutManifestWithVectorPending(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: "b", Version: "1.0.0",
		ContentHash: "sha256:b", Type: "agent", Description: "d", Layer: "pub"},
		store.VectorPending{TenantID: "t", ArtifactID: "b", Version: "1.0.0", Text: "x", EnqueuedAt: now, NextRetryAt: now}, ""); err != nil {
		t.Fatal(err)
	}
	dw := &vectorDrainWorker{outbox: st, vec: vector.NewMemory(8), embedder: fakeEmbedder{dim: 8}, interval: time.Second, batch: 10, layers: layerReadFails{st}}
	dw.runOnce(ctx, now)
	rows, _ := st.ListVectorPending(ctx, 10, now.Add(24*time.Hour))
	if len(rows) != 1 || rows[0].Attempts != 1 {
		t.Errorf("outbox after a failed layer read = %+v, want the row kept with one attempt", rows)
	}
}
