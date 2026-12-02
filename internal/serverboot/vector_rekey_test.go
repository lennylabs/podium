package serverboot

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
	"github.com/lennylabs/podium/pkg/vector/vectortest"
)

// rekeyStore holds tenant t with the registered layers of rows, each row
// layer/id at 1.0.0 with a vector under its old ID on vec, and the captured
// work list.
func rekeyStore(t *testing.T, vec *vectortest.Managed, rows ...[2]string) *store.Memory {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	old := make([]float32, 8)
	old[1] = 1
	for _, r := range rows {
		if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: r[0], SourceType: "local", LocalPath: "/x/" + r[0]}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "t", Layer: r[0], ArtifactID: r[1], Version: "1.0.0",
			ContentHash: "sha256:" + r[1], Type: "agent", Description: r[1]}); err != nil {
			t.Fatal(err)
		}
		vec.PutOld("t", r[1], "1.0.0", old)
	}
	if _, err := st.MigrateKeys(ctx, true, store.VectorKeyTarget{Managed: true}); err != nil {
		t.Fatal(err)
	}
	return st
}

// Spec: §13.4 (Key migrations), §4.7 — a re-embed that runs while the drain
// moves a row's old vector leaves the row, once the outbox worker's passes
// finish, holding the vector the re-embed wrote: the drain queues the row,
// and the outbox writes the current vector again.
func TestRekeyDrain_ReembedDuringTheDrainEndsWithTheNewVector(t *testing.T) {
	ctx := context.Background()
	vec := vectortest.NewManaged(8)
	st := rekeyStore(t, vec, [2]string{"team", "team/a"})
	emb := fakeEmbedder{dim: 8}
	reg := core.New(st, "t", []layer.Layer{{ID: "team", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).WithVectorSearch(vec, emb)
	vec.BeforeMove = func() {
		vec.BeforeMove = nil
		if _, err := reg.Reembed(core.ContextWithTenant(ctx, "t"), core.ReembedOptions{}); err != nil {
			t.Error(err)
		}
	}
	w := &vectorDrainWorker{outbox: st, vec: vec, embedder: emb, interval: time.Second, batch: 50, layers: st,
		rekey: st, drainRekey: rekeyDrain(reg, 50)}
	w.runOnce(ctx, time.Now().UTC())
	w.runOnce(ctx, time.Now().UTC().Add(time.Minute))
	got, _, err := vec.StoredVector(ctx, "t", "team", "team/a", "1.0.0")
	left, _ := st.ListVectorPending(ctx, 10, time.Now().Add(time.Hour))
	if err != nil || len(got) != 8 || got[0] != 1 || got[1] != 0 || len(left) != 0 || vec.HasOld("t", "team/a", "1.0.0") {
		t.Errorf("after the passes: vector %v %v, outbox %d row(s), old ID kept %v; want the re-embedded vector, an empty outbox, and no old ID",
			got, err, len(left), vec.HasOld("t", "team/a", "1.0.0"))
	}
}

// Spec: §13.4 (Key migrations) — the outbox write of a row under its new ID
// deletes the row's re-key entry and old ID; a failed old-ID delete fails the
// row, which keeps its entry and is retried.
func TestVectorOutbox_WriteReleasesTheOldID(t *testing.T) {
	ctx := context.Background()
	for _, fail := range []bool{false, true} {
		vec := vectortest.NewManaged(8)
		st := rekeyStore(t, vec, [2]string{"team", "team/a"})
		if err := st.EnqueueVectorPending(ctx, store.VectorPending{TenantID: "t", Layer: "team", ArtifactID: "team/a", Version: "1.0.0", Text: "a"}); err != nil {
			t.Fatal(err)
		}
		if fail {
			vec.Fail["delete-old"] = errors.New("backend down")
		}
		w := &vectorDrainWorker{outbox: st, vec: vec, embedder: fakeEmbedder{dim: 8}, interval: time.Second, batch: 50, layers: st, rekey: st}
		w.runOnce(ctx, time.Now().UTC().Add(time.Minute))
		pending, _ := st.VectorRekeyPending(ctx, "t", "team", "team/a", "1.0.0")
		left, _ := st.ListVectorPending(ctx, 10, time.Now().Add(time.Hour))
		got := fmt.Sprintf("entry=%v old=%v outbox=%d", pending, vec.HasOld("t", "team/a", "1.0.0"), len(left))
		want := "entry=false old=false outbox=0"
		if fail {
			want = "entry=true old=true outbox=1"
		}
		if got != want {
			t.Errorf("failing old-ID delete %v: %s, want %s", fail, got, want)
		}
	}
}

// Spec: §8.4, §13.4 (Key migrations) — a removed version whose re-key entry
// cannot be read, or whose old ID cannot be deleted, defers its tenant's
// purge, which keeps the entry for the next sweep.
func TestStoreRetention_RemovalPurgeDefersOnEntryFailures(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ name, storeFail, vecFail string }{
		{"entry read", "rekey", ""},
		{"old ID delete", "", "delete-old"},
	} {
		vec := vectortest.NewManaged(8)
		st := rekeyStore(t, vec, [2]string{"live", "live/removed"})
		if tc.vecFail != "" {
			vec.Fail[tc.vecFail] = errors.New("backend down")
		}
		if err := st.SoftDeleteArtifacts(ctx, "t", "live", []string{"live/removed"}, time.Now().Add(-2*time.Hour), ""); err != nil {
			t.Fatal(err)
		}
		deferred := 0
		now := time.Now().UTC().Add(time.Hour)
		storeRetention{st: retentionFaults{Store: st, fail: tc.storeFail}, vec: vec, layerWindow: time.Minute,
			onDeferred: func() { deferred++ }, now: func() time.Time { return now }}.runOnce(ctx)
		pending, _ := st.VectorRekeyPending(ctx, "t", "live", "live/removed", "1.0.0")
		if deferred != 1 || !pending {
			t.Errorf("%s: deferrals %d, entry kept %v; want the purge deferred and the entry kept", tc.name, deferred, pending)
		}
	}
}

// Spec: §8.4, §13.4 (Key migrations) — the purge of an unregistered layer
// deletes the old IDs of its own entries and removes those entries, and
// deletes no other old ID; the purge of a removed artifact deletes the old
// ID of that row's entry alone.
func TestStoreRetention_PurgesDeleteTheirEntriesOldIDs(t *testing.T) {
	ctx := context.Background()
	vec := vectortest.NewManaged(8)
	st := rekeyStore(t, vec, [2]string{"gone", "gone/a"}, [2]string{"live", "live/removed"}, [2]string{"live", "live/kept"})
	if err := st.DeleteLayerConfig(ctx, "t", "gone"); err != nil {
		t.Fatal(err)
	}
	if err := st.SoftDeleteArtifacts(ctx, "t", "live", []string{"live/removed"}, time.Now().Add(-2*time.Hour), ""); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(time.Hour)
	storeRetention{st: st, vec: vec, layerWindow: time.Minute, now: func() time.Time { return now }}.runOnce(ctx)
	var got []string
	for _, r := range [][2]string{{"gone", "gone/a"}, {"live", "live/removed"}, {"live", "live/kept"}} {
		pending, err := st.VectorRekeyPending(ctx, "t", r[0], r[1], "1.0.0")
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s:old=%v,entry=%v", r[1], vec.HasOld("t", r[1], "1.0.0"), pending))
	}
	want := "[gone/a:old=false,entry=false live/removed:old=false,entry=false live/kept:old=true,entry=true]"
	if g := fmt.Sprint(got); g != want {
		t.Errorf("after the purges: %s, want %s", g, want)
	}
}

// Spec: §13.4 (Key migrations) — the start and the migrate command reach a
// collocated backend in place, sqlite-vec in the SQLite store's file sharing
// its transactions, a managed backend through the work list whether or not
// it opened, and a collocated backend that did not open as unavailable.
func TestVectorKeyTarget(t *testing.T) {
	sqliteVec, err := vector.OpenSQLiteVec(vector.SQLiteVecConfig{Dimensions: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqliteVec.Close() })
	down := errors.New("connection refused")
	file := filepath.Join(t.TempDir(), "podium.db")
	unreachable := "postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"
	for _, tc := range []struct {
		name string
		cfg  Config
		vec  vector.Provider
		err  error
		want string
	}{
		{"sqlite-vec in the store's file", Config{storeType: "sqlite", sqlitePath: "/x/podium.db", vectorBackend: "sqlite-vec"}, sqliteVec, nil, "collocated shares=true managed=false unavailable=false"},
		{"sqlite-vec beside Postgres", Config{storeType: "postgres", vectorBackend: "sqlite-vec"}, sqliteVec, nil, "collocated shares=false managed=false unavailable=false"},
		{"managed", Config{vectorBackend: "qdrant-cloud"}, vectortest.NewManaged(4), nil, "shares=false managed=true unavailable=false"},
		{"managed that did not open", Config{vectorBackend: "pinecone"}, nil, down, "shares=false managed=true unavailable=false"},
		{"pgvector that did not open", Config{vectorBackend: "pgvector", pgvectorDSN: unreachable}, nil, down, "shares=false managed=false unavailable=true"},
		{"sqlite-vec the registry did not open", Config{storeType: "sqlite", sqlitePath: file, vectorBackend: "sqlite-vec"}, nil, down, "collocated shares=true managed=false unavailable=false"},
		{"sqlite-vec with no SQLite path", Config{storeType: "postgres", vectorBackend: "sqlite-vec"}, nil, nil, "shares=false managed=false unavailable=false"},
		{"none", Config{vectorBackend: "none"}, nil, nil, "shares=false managed=false unavailable=false"},
		{"memory", Config{vectorBackend: "memory"}, vector.NewMemory(4), nil, "shares=false managed=false unavailable=false"},
	} {
		target, closeTarget := vectorKeyTarget(&tc.cfg, tc.vec, tc.err)
		closeTarget()
		got := fmt.Sprintf("shares=%v managed=%v unavailable=%v", target.SharesDatabase, target.Managed, target.Unavailable != nil)
		if target.Collocated != nil {
			got = "collocated " + got
		}
		if got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

// Spec: §13.4 (Key migrations) — a drain pass over a work list that cannot be
// read logs the failure and returns; a pass over a backend without old IDs
// does nothing.
func TestRekeyDrain_UnreadableWorkList(t *testing.T) {
	reg := core.New(rekeyListFails{store.NewMemory()}, "t", nil).WithVectorSearch(vectortest.NewManaged(8), fakeEmbedder{dim: 8})
	rekeyDrain(reg, 10)(context.Background())
	rekeyDrain(core.New(store.NewMemory(), "t", nil).WithVectorSearch(vector.NewMemory(8), fakeEmbedder{dim: 8}), 10)(context.Background())
}

// rekeyListFails fails the read of the work list.
type rekeyListFails struct{ *store.Memory }

func (rekeyListFails) ListVectorRekey(context.Context, int) ([]store.VectorRekeyEntry, error) {
	return nil, errors.New("store down")
}
