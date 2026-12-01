package serverboot

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// Spec: §4.7, §4.7.2 — an outbox row keeps the layer of the manifest it was
// queued with, whatever layer the caller passes, and the drain worker records
// that layer on the vector it writes, so the row is found by a query filtered
// to its layer and by no query filtered to another one.
func TestVectorOutbox_DrainRecordsManifestLayer(t *testing.T) {
	stores := map[string]func(t *testing.T) store.VectorOutbox{
		"memory": func(*testing.T) store.VectorOutbox { return store.NewMemory() },
		"sqlite": func(t *testing.T) store.VectorOutbox {
			st, err := store.OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
			if err != nil {
				t.Fatalf("OpenSQLite: %v", err)
			}
			t.Cleanup(func() { _ = st.Close() })
			return st
		},
	}
	for name, open := range stores {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			st := open(t)
			if ts, ok := st.(store.Store); ok {
				if err := ts.CreateTenant(ctx, store.Tenant{ID: "default"}); err != nil {
					t.Fatal(err)
				}
			}
			now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
			rec := store.ManifestRecord{TenantID: "default", ArtifactID: "a/x", Version: "1.0.0",
				ContentHash: "sha256:x", Type: "agent", Description: "d", Layer: "pub"}
			p := store.VectorPending{TenantID: "default", ArtifactID: "a/x", Version: "1.0.0", Layer: "other",
				Text: "embed a/x", EnqueuedAt: now, NextRetryAt: now}
			if err := st.PutManifestWithVectorPending(ctx, rec, p, ""); err != nil {
				t.Fatalf("PutManifestWithVectorPending: %v", err)
			}
			rows, err := st.ListVectorPending(ctx, 10, now)
			if err != nil || len(rows) != 1 || rows[0].Layer != "pub" {
				t.Fatalf("ListVectorPending = %+v, %v; want one row in layer pub", rows, err)
			}

			vec := vector.NewMemory(8)
			w := &vectorDrainWorker{outbox: st, vec: vec, embedder: fakeEmbedder{dim: 8}, interval: time.Second, batch: 50}
			w.runOnce(ctx, now)
			probe := make([]float32, 8)
			probe[0] = 1
			if got, err := vec.Query(ctx, "default", probe, 5, vector.Layers("pub")); err != nil || len(got) != 1 || got[0].Layer != "pub" {
				t.Fatalf("Query(Layers(pub)) after drain = %+v, %v; want the drained row", got, err)
			}
			if got, err := vec.Query(ctx, "default", probe, 5, vector.Layers("other")); err != nil || len(got) != 0 {
				t.Fatalf("Query(Layers(other)) after drain = %+v, %v; want no rows", got, err)
			}
		})
	}
}
