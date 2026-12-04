package serverboot

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector/vectortest"
)

// putHookVec is a managed backend whose Put runs afterPut once the vector is
// written, so a test can hold one replica's outbox attempt between its
// backend write and its completion.
type putHookVec struct {
	*vectortest.Managed
	afterPut func()
}

func (v putHookVec) Put(ctx context.Context, tenantID, layerID, artifactID, version string, vec []float32) error {
	if err := v.Managed.Put(ctx, tenantID, layerID, artifactID, version, vec); err != nil {
		return err
	}
	if v.afterPut != nil {
		v.afterPut()
	}
	return nil
}

// replicaStore is a store with the vector outbox, as the SQL stores and the
// memory store are.
type replicaStore interface {
	store.Store
	store.VectorOutbox
}

// sharedListLimit bounds the listings tenantScoped reads before it narrows
// them, well above what the tests sharing a database hold at once.
const sharedListLimit = 100000

// tenantScoped narrows the outbox and the re-key work list of a shared store
// to one tenant. A drain worker and a re-key drain take the eligible rows of
// every tenant, as one deployment does. The store of the two-replica sequence
// can hold other tenants' rows: the Postgres database is shared with the
// tests of other packages and with this package's parallel tests. Without the
// narrowing, replica A's outbox pass also wrote another tenant's row, its Put
// hook ran a second time and closed its channel again, and both replicas
// changed rows that other tests own.
type tenantScoped struct {
	replicaStore
	tenant string
}

// ListVectorPending lists the tenant's eligible outbox rows, up to limit.
func (s tenantScoped) ListVectorPending(ctx context.Context, limit int, now time.Time) ([]store.VectorPending, error) {
	rows, err := s.replicaStore.ListVectorPending(ctx, sharedListLimit, now)
	out := make([]store.VectorPending, 0, len(rows))
	for _, p := range rows {
		if p.TenantID == s.tenant && len(out) < limit {
			out = append(out, p)
		}
	}
	return out, err
}

// ListVectorRekey lists the tenant's re-key entries after after, up to limit,
// or all of them when limit is below 1.
func (s tenantScoped) ListVectorRekey(ctx context.Context, after *store.VectorRekeyEntry, limit int) ([]store.VectorRekeyEntry, error) {
	entries, err := s.replicaStore.ListVectorRekey(ctx, after, 0)
	out := make([]store.VectorRekeyEntry, 0, len(entries))
	for _, e := range entries {
		if e.TenantID == s.tenant && (limit < 1 || len(out) < limit) {
			out = append(out, e)
		}
	}
	return out, err
}

// twoReplicas runs the two-replica sequence over the rows of tenant in
// shared, whose tenant holds the
// row team/team/a at 1.0.0 with a re-key entry and a vector under its old ID
// on vec, and an outbox row for it: replica B's re-key drain reads no vector
// under the row's new ID, replica A's outbox attempt marks the entry and
// writes the current vector, B's move then writes the old vector over it,
// and B's last step queues the row again before A completes. It returns what
// the sequence left.
func twoReplicas(t *testing.T, shared replicaStore, tenant string, vec *vectortest.Managed) string {
	t.Helper()
	ctx := context.Background()
	st := tenantScoped{replicaStore: shared, tenant: tenant}
	emb := fakeEmbedder{dim: 8}
	regB := core.New(st, tenant, []layer.Layer{{ID: "team", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).WithVectorSearch(vec, emb)
	putDone, bDone, aDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	vecA := putHookVec{Managed: vec, afterPut: func() { close(putDone); <-bDone }}
	replicaA := &vectorDrainWorker{outbox: st, vec: vecA, embedder: emb, interval: time.Second, batch: 50, layers: st, rekey: st}
	now := time.Now().UTC().Add(time.Minute)
	vec.BeforeMove = func() {
		vec.BeforeMove = nil
		go func() {
			replicaA.runOnce(ctx, now)
			close(aDone)
		}()
		<-putDone
	}
	rekeyDrain(regB, 50, vectorCallTimeout)(ctx)
	close(bDone)
	<-aDone
	pending := func(at time.Time) int {
		rows, _ := st.ListVectorPending(ctx, 100, at)
		n := 0
		for _, p := range rows {
			if p.TenantID == tenant {
				n++
			}
		}
		return n
	}
	afterFirst := pending(now.Add(time.Hour))
	second := &vectorDrainWorker{outbox: st, vec: vec, embedder: emb, interval: time.Second, batch: 50, layers: st, rekey: st}
	second.runOnce(ctx, now.Add(time.Hour))
	got, _, err := vec.StoredVector(ctx, tenant, "team", "team/a", "1.0.0")
	current := make([]float32, 8)
	current[0] = 1
	return fmt.Sprintf("kept after A=%d current=%v %v left=%d", afterFirst, slices.Equal(got, current), err, pending(now.Add(2*time.Hour)))
}

// seedReplicaRow stores the row of twoReplicas in tenant, its vector under
// the old ID on vec, and its outbox row.
func seedReplicaRow(t *testing.T, st replicaStore, tenant string, vec *vectortest.Managed) {
	t.Helper()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: tenant}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: tenant, ID: "team", SourceType: "local", LocalPath: "/x/team"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: tenant, Layer: "team", ArtifactID: "team/a", Version: "1.0.0",
		ContentHash: "sha256:team/a", Type: "agent", Description: "team/a"}); err != nil {
		t.Fatal(err)
	}
	old := make([]float32, 8)
	old[1] = 1
	vec.PutOld(tenant, "team/a", "1.0.0", old)
	if err := st.EnqueueVectorPending(ctx, store.VectorPending{TenantID: tenant, Layer: "team", ArtifactID: "team/a", Version: "1.0.0", Text: "a"}); err != nil {
		t.Fatal(err)
	}
}

const twoReplicasWant = "kept after A=1 current=true <nil> left=0"

// Spec: §4.7, §13.4 (Key migrations) — two replicas share one store. A's
// completion, which lands after B's drain queued the row again, removes no
// row, because the row is no longer the enqueue A read, so A's next pass
// writes the current vector again and empties the outbox.
func TestVectorOutbox_CompletionKeepsARowTheDrainQueuedAgain(t *testing.T) {
	vec := vectortest.NewManaged(8)
	st := rekeyStore(t, vec, [2]string{"team", "team/a"})
	if err := st.EnqueueVectorPending(context.Background(), store.VectorPending{TenantID: "t", Layer: "team", ArtifactID: "team/a", Version: "1.0.0", Text: "a"}); err != nil {
		t.Fatal(err)
	}
	if got := twoReplicas(t, st, "t", vec); got != twoReplicasWant {
		t.Errorf("memory store: %s, want %s", got, twoReplicasWant)
	}
}

// Spec: §4.7, §13.4 (Key migrations) — the two-replica sequence on the SQL
// stores, whose completion compares the enqueue identity in its DELETE: on
// SQLite, and on Postgres when PODIUM_POSTGRES_DSN names a database the test
// may write. Each store also holds another tenant's row with an outbox row
// and a re-key entry, as the shared Postgres database does while other tests
// run, and the sequence acts on its own tenant's row alone.
func TestVectorOutbox_CompletionKeepsARowTheDrainQueuedAgainOnSQL(t *testing.T) {
	ctx := context.Background()
	sq, err := store.OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sq.Close() })
	vec := vectortest.NewManaged(8)
	seedReplicaRow(t, sq, "t", vec)
	seedReplicaRow(t, sq, "other", vectortest.NewManaged(8))
	if _, err := sq.MigrateKeys(ctx, true, store.VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	if got := twoReplicas(t, sq, "t", vec); got != twoReplicasWant {
		t.Errorf("SQLite: %s, want %s", got, twoReplicasWant)
	}
	dsn := os.Getenv("PODIUM_POSTGRES_DSN")
	if dsn == "" {
		return
	}
	pg, err := store.OpenPostgres(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.Close() })
	tenant := fmt.Sprintf("replicas-%d", time.Now().UnixNano())
	pvec := vectortest.NewManaged(8)
	// The database is shared with the other packages' tests, some of which
	// read every tenant's rows, so the tenant goes with the test.
	t.Cleanup(func() { _ = pg.DropOrg(context.Background(), tenant) })
	seedReplicaRow(t, pg, tenant, pvec)
	other := tenant + "-other"
	t.Cleanup(func() { _ = pg.DropOrg(context.Background(), other) })
	seedReplicaRow(t, pg, other, vectortest.NewManaged(8))
	// A new tenant's schema records vector-keys-1, so its entry is written
	// as the capture writes it.
	if _, err := pg.DB().Exec(`INSERT INTO public.vector_rekey (tenant_id, layer, artifact_id, version, content_hash)
		VALUES ($1, 'team', 'team/a', '1.0.0', 'sha256:team/a')`, tenant); err != nil {
		t.Fatal(err)
	}
	if got := twoReplicas(t, pg, tenant, pvec); got != twoReplicasWant {
		t.Errorf("Postgres: %s, want %s", got, twoReplicasWant)
	}
}
