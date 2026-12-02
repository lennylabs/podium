package serverboot

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// failOneLayer is the in-memory backend whose DeleteLayer fails for one layer.
type failOneLayer struct {
	*vector.Memory
	bad string
}

func (f *failOneLayer) DeleteLayer(ctx context.Context, tenantID, layerID string) error {
	if layerID == f.bad {
		return vector.ErrUnreachable
	}
	return f.Memory.DeleteLayer(ctx, tenantID, layerID)
}

// expiredLayers registers, gives a vector to, and unregisters each layer of
// tenant t.
func expiredLayers(t *testing.T, st store.Store, vec vector.Provider, ids ...string) {
	t.Helper()
	ctx := context.Background()
	v := make([]float32, 8)
	v[0] = 1
	for _, id := range ids {
		if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: id, SourceType: "local", LocalPath: "/x/" + id}); err != nil {
			t.Fatal(err)
		}
		if err := vec.Put(ctx, "t", id, id+"/x", "1.0.0", v); err != nil {
			t.Fatal(err)
		}
		if err := st.DeleteLayerConfig(ctx, "t", id); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(2 * time.Millisecond)
}

// Spec: §8.4 — each expired layer purges on its own: a layer whose vectors
// cannot be deleted is deferred alone, counted, and audited, while the other
// layers purge in the same sweep. Before the fix one failing layer stopped the
// purge of every expired layer in every tenant, sweep after sweep.
func TestStoreRetention_FailingLayerDefersOnlyItself(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	vec := &failOneLayer{Memory: vector.NewMemory(8), bad: "b-stuck"}
	expiredLayers(t, st, vec, "a-erased", "b-stuck")
	sink := &recordingSink{}
	deferred := 0
	r := storeRetention{st: st, vec: vec, sink: sink, onDeferred: func() { deferred++ }, layerWindow: time.Nanosecond}
	for range 3 {
		r.runOnce(ctx)
	}
	left, _ := st.ListDeletedLayerConfigs(ctx, "t")
	if len(left) != 1 || left[0].ID != "b-stuck" {
		t.Errorf("soft-deleted layers after 3 sweeps = %+v, want only b-stuck", left)
	}
	if deferred != 3 {
		t.Errorf("deferrals counted = %d, want one per sweep (3)", deferred)
	}
	events := sink.all()
	if len(events) != 3 || events[0].Type != audit.EventLayerPurgeDeferred || events[0].Context["layer"] != "b-stuck" ||
		events[0].Tenant != "t" || events[0].Context["tenant"] != "t" || events[0].Context["reason"] == "" ||
		events[0].Context["purge"] != "layer" {
		t.Errorf("audit events = %+v, want three layer.purge_deferred for b-stuck", events)
	}
	if err := st.RestoreLayerConfig(ctx, "t", "a-erased"); err == nil {
		t.Errorf("a-erased was restorable after its purge")
	}
}

// Spec: §8.4 — while a configured vector backend has not opened, the sweep
// defers every expired layer rather than purge it with its vectors left in
// the backend. Before the fix the sweep purged as if no backend existed.
func TestStoreRetention_BackendThatDidNotOpenDefersPurge(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	expiredLayers(t, st, vector.NewMemory(8), "gone")
	deferred := 0
	storeRetention{st: st, vecOpenFailed: true, onDeferred: func() { deferred++ }, layerWindow: time.Nanosecond}.runOnce(ctx)
	if left, _ := st.ListDeletedLayerConfigs(ctx, "t"); len(left) != 1 || deferred != 1 {
		t.Errorf("after a sweep with an unopened backend: soft-deleted layers %+v, deferrals %d; want gone kept and one deferral", left, deferred)
	}
	storeRetention{st: st, layerWindow: time.Nanosecond}.runOnce(ctx)
	if left, _ := st.ListDeletedLayerConfigs(ctx, "t"); len(left) != 0 {
		t.Errorf("with no backend configured the layer was not purged: %+v", left)
	}
}

// Spec: §8.4, §4.7 — the purge deletes the layer's outbox rows, and the drain
// worker drops a row whose layer is no longer registered instead of writing
// it. Before the fix the row survived the purge and the drain wrote the
// purged layer's vector back after DeleteLayer ran.
func TestStoreRetention_OutboxRowsOfPurgedLayerNotWritten(t *testing.T) {
	for name, open := range map[string]func(t *testing.T) store.Store{
		"memory": func(*testing.T) store.Store { return store.NewMemory() },
		"sqlite": func(t *testing.T) store.Store {
			st, err := store.OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = st.Close() })
			return st
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			st := open(t)
			if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
				t.Fatal(err)
			}
			ob := st.(store.VectorOutbox)
			now := time.Now().UTC()
			queue := func(layerID, id string) {
				t.Helper()
				if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: layerID, SourceType: "local", LocalPath: "/x/" + layerID}); err != nil {
					t.Fatal(err)
				}
				rec := store.ManifestRecord{TenantID: "t", ArtifactID: id, Version: "1.0.0", ContentHash: "sha256:" + id, Type: "agent", Description: "d", Layer: layerID}
				if err := ob.PutManifestWithVectorPending(ctx, rec, store.VectorPending{TenantID: "t", ArtifactID: id, Version: "1.0.0",
					Text: "embed", EnqueuedAt: now, NextRetryAt: now}, ""); err != nil {
					t.Fatal(err)
				}
			}
			queue("gone", "gone/a")
			queue("unreg", "unreg/a")
			queue("live", "live/a")
			for _, id := range []string{"gone", "unreg"} {
				if err := st.DeleteLayerConfig(ctx, "t", id); err != nil {
					t.Fatal(err)
				}
			}
			time.Sleep(2 * time.Millisecond)
			vec := vector.NewMemory(8)
			// Purge gone only; unreg stays unregistered within its window.
			if !(storeRetention{st: st, vec: vec}).purgeOne(ctx, "t", "gone", time.Now().UTC()) {
				t.Fatalf("gone was not purged")
			}
			pending, _ := ob.ListVectorPending(ctx, 10, now.Add(time.Hour))
			if len(pending) != 2 {
				t.Fatalf("outbox rows after purging gone = %+v, want unreg/a and live/a", pending)
			}
			w := &vectorDrainWorker{outbox: ob, vec: vec, embedder: fakeEmbedder{dim: 8}, interval: time.Second, batch: 50, layers: st}
			w.runOnce(ctx, now.Add(time.Hour))
			got := layersOfRows(t, vec)
			if _, ok := got["unreg/a@1.0.0"]; ok {
				t.Errorf("the drain wrote a vector of the unregistered layer unreg: %v", got)
			}
			if got["live/a@1.0.0"] != "live" {
				t.Errorf("the drain did not write live/a: %v", got)
			}
			left, _ := ob.ListVectorPending(ctx, 10, now.Add(48*time.Hour))
			if len(left) != 1 || left[0].ArtifactID != "unreg/a" {
				t.Errorf("outbox rows after the drain = %+v, want unreg/a held for a restore", left)
			}
		})
	}
}
