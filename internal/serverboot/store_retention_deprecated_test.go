package serverboot

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
	"github.com/lennylabs/podium/pkg/vector/vectortest"
)

// deprecatedRow is layer/id at 1.0.0 in tenant t, deprecated 100 days ago.
func deprecatedRow(layerID, id string) store.ManifestRecord {
	return store.ManifestRecord{TenantID: "t", Layer: layerID, ArtifactID: id, Version: "1.0.0", ContentHash: "sha256:" + layerID + id,
		Type: "agent", Description: "d", Deprecated: true, IngestedAt: time.Now().UTC().Add(-100 * 24 * time.Hour)}
}

// Spec: §8.4, §13.4 (Key migrations) — on the default single-node layout the
// purge of a deprecated version deletes its sqlite-vec vector before it
// removes the row, so the transitional unique index of vec_index does not
// refuse the vector of another layer's later copy of the same artifact
// version. The purge left that vector behind and the write failed with
// "UNIQUE constraint failed: vec_index".
func TestStoreRetention_DeprecatedPurgeDeletesTheSqliteVecVector(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), "podium.db")
	st, err := store.OpenSQLite(file)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	vec, err := vector.OpenSQLiteVec(vector.SQLiteVecConfig{Path: file, Dimensions: 8})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = vec.Close() })
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutManifest(ctx, deprecatedRow("L", "a")); err != nil {
		t.Fatal(err)
	}
	if err := vec.Put(ctx, "t", "L", "a", "1.0.0", make([]float32, 8)); err != nil {
		t.Fatal(err)
	}
	storeRetention{st: st, vec: vec, deprecatedWindow: 90 * 24 * time.Hour}.runOnce(ctx)
	copyRow := deprecatedRow("M", "a")
	copyRow.Deprecated = false
	putErr := st.PutManifest(ctx, copyRow)
	vecErr := vec.Put(ctx, "t", "M", "a", "1.0.0", make([]float32, 8))
	_, _, oldErr := vec.StoredVector(ctx, "t", "L", "a", "1.0.0")
	if putErr != nil || vecErr != nil || !errors.Is(oldErr, vector.ErrNotFound) {
		t.Errorf("after the purge: put %v, vector of the copy %v, purged vector %v; want both writes and no purged vector", putErr, vecErr, oldErr)
	}
}

// Spec: §8.4, §8.1, §13.4 (Key migrations) — on a managed backend the purge
// of deprecated versions deletes each version's per-layer vector and the
// vector under the old ID of its re-key entry, and removes the entry with the
// row; when the backend does not confirm a deletion, the tenant's deprecated
// versions stay, the deferral is counted, and a layer.purge_deferred event
// names the purge deprecated_versions.
func TestStoreRetention_DeprecatedPurgeOnAManagedBackend(t *testing.T) {
	ctx := context.Background()
	for _, fail := range []bool{false, true} {
		st := store.NewMemory()
		if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
			t.Fatal(err)
		}
		vec := vectortest.NewManaged(8)
		if err := st.PutManifest(ctx, deprecatedRow("L", "a")); err != nil {
			t.Fatal(err)
		}
		vec.PutOld("t", "a", "1.0.0", make([]float32, 8))
		if _, err := st.MigrateKeys(ctx, true, store.VectorKeyTarget{}); err != nil {
			t.Fatal(err)
		}
		if err := vec.Put(ctx, "t", "L", "a", "1.0.0", make([]float32, 8)); err != nil {
			t.Fatal(err)
		}
		if fail {
			vec.Fail["delete"] = errors.New("backend down")
		}
		sink := &recordingSink{}
		deferred := 0
		storeRetention{st: st, vec: vec, sink: sink, onDeferred: func() { deferred++ }, deprecatedWindow: 90 * 24 * time.Hour}.runOnce(ctx)
		_, _, newErr := vec.StoredVector(ctx, "t", "L", "a", "1.0.0")
		entry, _ := st.VectorRekeyPending(ctx, "t", "L", "a", "1.0.0")
		rows, _ := st.ListManifestsIncludingDeleted(ctx, "t")
		purge := ""
		for _, e := range sink.all() {
			if e.Type == audit.EventLayerPurgeDeferred {
				purge = e.Context["purge"]
			}
		}
		got := fmt.Sprintf("new=%v old=%v entry=%v row=%v deferred=%d purge=%q", newErr == nil, vec.HasOld("t", "a", "1.0.0"), entry, len(rows) == 1, deferred, purge)
		want := `new=false old=false entry=false row=false deferred=0 purge=""`
		if fail {
			want = `new=true old=true entry=true row=true deferred=1 purge="deprecated_versions"`
		}
		if got != want {
			t.Errorf("failing delete %v: %s, want %s", fail, got, want)
		}
	}
}
