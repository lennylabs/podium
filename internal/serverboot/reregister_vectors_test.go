package serverboot

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
	"github.com/lennylabs/podium/pkg/vector/vectortest"
)

// outboxStore is a store with the vector outbox, as memory and SQLite are.
type outboxStore interface {
	store.Store
	store.VectorOutbox
}

// reregStores opens the stores the re-registration tests run on, each with
// tenant t and layer team registered.
func reregStores(t *testing.T) map[string]outboxStore {
	t.Helper()
	sq, err := store.OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sq.Close() })
	out := map[string]outboxStore{"memory": store.NewMemory(), "sqlite": sq}
	for _, st := range out {
		ctx := context.Background()
		if err := st.CreateTenant(ctx, store.Tenant{ID: "t", Name: "t"}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "team", SourceType: "local", LocalPath: "/x"}); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// queueTeamRow stores team/a@1.0.0 in layer team with its outbox row.
func queueTeamRow(t *testing.T, st outboxStore, now time.Time) {
	t.Helper()
	rec := store.ManifestRecord{TenantID: "t", ArtifactID: "team/a", Version: "1.0.0",
		ContentHash: "sha256:first", Type: "agent", Description: "first registration", Layer: "team"}
	if err := st.PutManifestWithVectorPending(context.Background(), rec, store.VectorPending{TenantID: "t",
		ArtifactID: "team/a", Version: "1.0.0", Layer: "team", Text: "embed", EnqueuedAt: now, NextRetryAt: now}, ""); err != nil {
		t.Fatal(err)
	}
}

// Spec: §4.7, §8.4 — a row held for an unregistered layer is written after a
// restore of the layer, on every store, and dropped after a registration over
// the layer's ID, which soft-deletes the earlier registration's versions.
// Before the fix the drain wrote the earlier registration's row once the ID
// was registered again.
func TestVectorOutbox_RestoreWritesAndReregistrationDrops(t *testing.T) {
	for name, st := range reregStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			now := time.Now().UTC()
			queueTeamRow(t, st, now)
			if err := st.DeleteLayerConfig(ctx, "t", "team"); err != nil {
				t.Fatal(err)
			}
			vec := vector.NewMemory(8)
			w := &vectorDrainWorker{outbox: st, vec: vec, embedder: fakeEmbedder{dim: 8}, interval: time.Second, batch: 50, layers: st}
			w.runOnce(ctx, now.Add(time.Minute))
			if pending, _ := st.ListVectorPending(ctx, 10, now.Add(time.Hour)); len(pending) != 1 {
				t.Fatalf("outbox while unregistered = %+v, want the row held", pending)
			}
			if name == "memory" {
				// The restore path: the held row is written.
				if err := st.RestoreLayerConfig(ctx, "t", "team"); err != nil {
					t.Fatal(err)
				}
				w.runOnce(ctx, now.Add(2*time.Hour))
				if got := layersOfRows(t, vec); got["team/a@1.0.0"] != "team" {
					t.Fatalf("restored layer: vectors %v, want team/a written", got)
				}
				return
			}
			// The re-registration path: the earlier registration's row is
			// dropped, and no vector is written.
			if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "team", SourceType: "local", LocalPath: "/y"}); err != nil {
				t.Fatal(err)
			}
			w.runOnce(ctx, now.Add(2*time.Hour))
			if got := layersOfRows(t, vec); len(got) != 0 {
				t.Errorf("the drain wrote a vector of the earlier registration: %v", got)
			}
			if pending, _ := st.ListVectorPending(ctx, 10, now.Add(48*time.Hour)); len(pending) != 0 {
				t.Errorf("outbox after the re-registration = %+v, want the row dropped", pending)
			}
		})
	}
}

// Spec: §4.7, §8.4 — on SQLite as on memory, a restore writes the held row.
func TestVectorOutbox_RestoreWritesHeldRowOnSQLite(t *testing.T) {
	st := reregStores(t)["sqlite"]
	ctx := context.Background()
	now := time.Now().UTC()
	queueTeamRow(t, st, now)
	if err := st.DeleteLayerConfig(ctx, "t", "team"); err != nil {
		t.Fatal(err)
	}
	vec := vector.NewMemory(8)
	w := &vectorDrainWorker{outbox: st, vec: vec, embedder: fakeEmbedder{dim: 8}, interval: time.Second, batch: 50, layers: st}
	w.runOnce(ctx, now.Add(time.Minute))
	if err := st.RestoreLayerConfig(ctx, "t", "team"); err != nil {
		t.Fatal(err)
	}
	w.runOnce(ctx, now.Add(2*time.Hour))
	if got := layersOfRows(t, vec); got["team/a@1.0.0"] != "team" {
		t.Errorf("restored layer: vectors %v, want team/a written", got)
	}
}

// Spec: §4.7, §8.4 — the vector of a version that a registration over its
// layer's ID soft-deleted is read by no search while the version waits for
// its purge, and the purge deletes it, so a version stored again later under
// the key is never ranked by it. Before the fix the purge of such versions
// left their vectors in the index.
func TestReregistration_PurgeDeletesTheEarlierRegistrationsVectors(t *testing.T) {
	for name, st := range reregStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: "team/a", Version: "1.0.0",
				ContentHash: "sha256:first", Type: "agent", Description: "quokka", Layer: "team"}); err != nil {
				t.Fatal(err)
			}
			vec := vector.NewMemory(8)
			probe := make([]float32, 8)
			probe[0] = 1
			if err := vec.Put(ctx, "t", "team", "team/a", "1.0.0", probe); err != nil {
				t.Fatal(err)
			}
			if err := st.DeleteLayerConfig(ctx, "t", "team"); err != nil {
				t.Fatal(err)
			}
			if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "team", SourceType: "local", LocalPath: "/y"}); err != nil {
				t.Fatal(err)
			}
			// The next registrant's searches read no vector of the earlier
			// registration.
			reg := core.New(st, "t", []layer.Layer{{ID: "team", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).
				WithVectorSearch(vec, fakeEmbedder{dim: 8})
			res, err := reg.SearchArtifacts(core.ContextWithTenant(ctx, "t"), layer.Identity{IsPublic: true},
				core.SearchArtifactsOptions{Query: "quokka"})
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range res.Results {
				if r.ID == "team/a" {
					t.Errorf("search served the earlier registration's team/a: %+v", r)
				}
			}
			time.Sleep(2 * time.Millisecond)
			storeRetention{st: st, vec: vec, layerWindow: time.Nanosecond}.runOnce(ctx)
			if got := layersOfRows(t, vec); len(got) != 0 {
				t.Errorf("vectors after the purge of the earlier registration's versions = %v, want none", got)
			}
			rows, _ := st.ListManifestsIncludingDeleted(ctx, "t")
			if len(rows) != 0 {
				t.Errorf("rows after the purge = %+v, want none", rows)
			}
		})
	}
}

// deleteFails is the in-memory backend whose Delete fails.
type deleteFails struct{ *vector.Memory }

func (deleteFails) Delete(context.Context, string, string, string, string) error {
	return errors.New("backend down")
}

// Spec: §8.4 — a vector deletion that fails defers the purge of the removed
// versions to the next sweep, so no row is purged with its vector left.
func TestStoreRetention_RemovalsDeferredWhenAVectorDeleteFails(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "live", SourceType: "local", LocalPath: "/x"}); err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().Add(-time.Hour)
	if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: "live/removed", Version: "1.0.0",
		ContentHash: "sha256:r", Type: "agent", Description: "d", Layer: "live", DeletedAt: &past}); err != nil {
		t.Fatal(err)
	}
	storeRetention{st: st, vec: deleteFails{vector.NewMemory(8)}, layerWindow: time.Minute}.runOnce(ctx)
	if rows, _ := st.ListManifestsIncludingDeleted(ctx, "t"); len(rows) != 1 {
		t.Errorf("rows after a failed vector delete = %+v, want the removed version kept", rows)
	}
	storeRetention{st: st, vecOpenFailed: true, layerWindow: time.Minute}.runOnce(ctx)
	if rows, _ := st.ListManifestsIncludingDeleted(ctx, "t"); len(rows) != 1 {
		t.Errorf("rows while the backend did not open = %+v, want the removed version kept", rows)
	}
	storeRetention{st: st, vec: vectortest.NewManaged(8), layerWindow: time.Minute}.runOnce(ctx)
	if rows, _ := st.ListManifestsIncludingDeleted(ctx, "t"); len(rows) != 0 {
		t.Errorf("rows after a sweep whose deletions succeed = %+v, want none", rows)
	}
}
