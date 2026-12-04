package serverboot

import (
	"context"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// purgeFixture ingests an artifact and a DOMAIN.md into each of the layers
// gone and kept through the production collocated wiring, then unregisters
// gone, and returns the store and the vector backend.
func purgeFixture(t *testing.T, st store.Store, vec vector.Provider) {
	t.Helper()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	civ := buildCollocatedVectorIngest(vec, topicEmbedder{}, false, nil)
	for _, id := range []string{"gone", "kept"} {
		if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: id, SourceType: "local", LocalPath: "/x/" + id}); err != nil {
			t.Fatalf("PutLayerConfig %s: %v", id, err)
		}
		if _, err := ingest.Ingest(ctx, st, ingest.Request{
			TenantID: "t", LayerID: id,
			Files: fstest.MapFS{
				id + "/DOMAIN.md":          {Data: []byte("---\ndescription: " + id + " overview\n---\n")},
				id + "/helper/ARTIFACT.md": {Data: []byte(domainVectorArtifact(id + " helper"))},
			},
			Embedder: civ.Embedder, VectorPut: civ.VectorPut, DomainVectorPut: civ.DomainVectorPut,
		}); err != nil {
			t.Fatalf("ingest %s: %v", id, err)
		}
	}
	if err := st.DeleteLayerConfig(ctx, "t", "gone"); err != nil {
		t.Fatalf("DeleteLayerConfig: %v", err)
	}
	time.Sleep(2 * time.Millisecond)
}

// vectorRowsByID returns the artifact IDs of every vector row the tenant
// holds, artifact and domain rows alike.
func vectorRowsByID(t *testing.T, vec vector.Provider) map[string]bool {
	t.Helper()
	probe := make([]float32, 8)
	probe[0] = 1
	matches, err := vec.Query(context.Background(), "t", probe, 100, vector.AnyLayer())
	if err != nil {
		t.Fatalf("vector Query: %v", err)
	}
	out := map[string]bool{}
	for _, m := range matches {
		out[m.ArtifactID] = true
	}
	return out
}

// Spec: §8.4 — the purge at the end of the recovery window removes an
// unregistered layer's search vectors with its records: the vectors of its
// artifacts and of its DOMAIN.md files. Before the fix the purge hard-deleted
// the manifests and the layer row and left every vector of the layer in the
// index. A layer that is still registered keeps its vectors.
func TestStoreRetention_PurgeDeletesLayerVectors(t *testing.T) {
	backends := map[string]func(t *testing.T) (store.Store, vector.Provider){
		"memory": func(*testing.T) (store.Store, vector.Provider) { return store.NewMemory(), vector.NewMemory(8) },
		"sqlite": func(t *testing.T) (store.Store, vector.Provider) {
			dir := t.TempDir()
			st, err := store.OpenSQLite(filepath.Join(dir, "podium.db"))
			if err != nil {
				t.Fatalf("OpenSQLite: %v", err)
			}
			t.Cleanup(func() { _ = st.Close() })
			v, err := vector.OpenSQLiteVec(vector.SQLiteVecConfig{Path: filepath.Join(dir, "vec.db"), Dimensions: 8})
			if err != nil {
				t.Fatalf("OpenSQLiteVec: %v", err)
			}
			t.Cleanup(func() { _ = v.Close() })
			return st, v
		},
	}
	for name, open := range backends {
		t.Run(name, func(t *testing.T) {
			st, vec := open(t)
			purgeFixture(t, st, vec)
			before := vectorRowsByID(t, vec)
			for _, id := range []string{"gone/helper", "gone", "kept/helper", "kept"} {
				if !before[id] {
					t.Fatalf("control: vector row %s missing before the purge: %v", id, before)
				}
			}

			storeRetention{st: st, vec: vec, deprecatedWindow: 0, layerWindow: time.Nanosecond}.runOnce(context.Background())

			if deleted, _ := st.ListDeletedLayerConfigs(context.Background(), "t"); len(deleted) != 0 {
				t.Fatalf("control: the purge left soft-deleted layers %+v", deleted)
			}
			after := vectorRowsByID(t, vec)
			for _, id := range []string{"gone/helper", "gone"} {
				if after[id] {
					t.Errorf("vector row %s of the purged layer survived the purge", id)
				}
			}
			for _, id := range []string{"kept/helper", "kept"} {
				if !after[id] {
					t.Errorf("vector row %s of the registered layer was deleted", id)
				}
			}
		})
	}
}

// failingLayerDelete is the in-memory backend whose DeleteLayer fails while
// fail is set, as a managed backend that is unreachable does.
type failingLayerDelete struct {
	*vector.Memory
	fail bool
}

func (f *failingLayerDelete) DeleteLayer(ctx context.Context, tenantID, layerID string) error {
	if f.fail {
		return vector.ErrUnreachable
	}
	return f.Memory.DeleteLayer(ctx, tenantID, layerID)
}

// Spec: §8.4 — when the vector store does not confirm the deletion of a
// layer's vectors, the sweep purges no layer, and the next sweep retries
// both, so the layer's records are never purged while its vectors remain.
func TestStoreRetention_VectorDeleteFailureDefersPurge(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	vec := &failingLayerDelete{Memory: vector.NewMemory(8), fail: true}
	purgeFixture(t, st, vec)

	storeRetention{st: st, vec: vec, deprecatedWindow: 0, layerWindow: time.Nanosecond}.runOnce(ctx)
	if deleted, _ := st.ListDeletedLayerConfigs(ctx, "t"); len(deleted) != 1 || deleted[0].ID != "gone" {
		t.Fatalf("soft-deleted layers after a failed vector deletion = %+v, want gone kept for the retry", deleted)
	}
	if !vectorRowsByID(t, vec)["gone/helper"] {
		t.Fatalf("control: the failed deletion removed vectors")
	}

	vec.fail = false
	storeRetention{st: st, vec: vec, deprecatedWindow: 0, layerWindow: time.Nanosecond}.runOnce(ctx)
	if deleted, _ := st.ListDeletedLayerConfigs(ctx, "t"); len(deleted) != 0 {
		t.Errorf("soft-deleted layers after the retry = %+v, want none", deleted)
	}
	if rows := vectorRowsByID(t, vec); rows["gone/helper"] || rows["gone"] || !rows["kept/helper"] {
		t.Errorf("vector rows after the retry = %v, want the gone layer's rows deleted and kept's rows kept", rows)
	}
}
