package serverboot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/embedding"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// downEmbedder is an embedding provider that is unreachable.
type downEmbedder struct{ fakeEmbedder }

func (downEmbedder) Embed(context.Context, []string) ([][]float32, error) {
	return nil, errors.New("embedding provider down")
}

// idKeyed is the in-memory backend seen as a managed backend whose row ID
// ignores the layer (Qdrant, Weaviate): it records no model per row, and
// DeleteLayerless deletes the key's row only when it records no layer.
type idKeyed struct {
	vector.Provider
	mem *vector.Memory
}

func newIDKeyed(dim int) idKeyed {
	mem := vector.NewMemory(dim)
	return idKeyed{Provider: mem, mem: mem}
}

func (k idKeyed) DeleteLayerless(ctx context.Context, tenant, id, version string) error {
	return layerlessManaged{k.mem}.DeleteLayerless(ctx, tenant, id, version)
}

func (idKeyed) LayerlessKeySeparate() bool { return false }

// separateKeys is the in-memory backend standing in for Pinecone: a
// layerless row has a key of its own, so it records the order of the writes
// and the layerless deletes.
type separateKeys struct {
	vector.Provider
	mu  sync.Mutex
	ops []string
}

func newSeparateKeys(dim int) *separateKeys {
	return &separateKeys{Provider: vector.NewMemory(dim)}
}

func (s *separateKeys) Put(ctx context.Context, tenant, layerID, id, version string, vec []float32) error {
	s.mu.Lock()
	s.ops = append(s.ops, "put "+id+"@"+version)
	s.mu.Unlock()
	return s.Provider.Put(ctx, tenant, layerID, id, version, vec)
}

func (s *separateKeys) DeleteLayerless(_ context.Context, _, id, version string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ops = append(s.ops, "delete-layerless "+id+"@"+version)
	return nil
}

func (*separateKeys) LayerlessKeySeparate() bool { return true }

func (s *separateKeys) recorded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.ops...)
}

// reembedFixture holds tenant t with layer pub, the artifact pub/x, and the
// DOMAIN.md of path pub.
func reembedFixture(t *testing.T) *store.Memory {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: "pub/x", Version: "1.0.0",
		ContentHash: "sha256:x", Type: "agent", Description: "d", Layer: "pub"}); err != nil {
		t.Fatal(err)
	}
	return st
}

func reembedRegistry(st store.Store, vec vector.Provider, emb embedding.Provider) *core.Registry {
	return core.New(st, "t", []layer.Layer{{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).
		WithVectorSearch(vec, emb)
}

// Spec: §4.7 — on a backend whose row ID ignores the layer (Qdrant,
// Weaviate), a re-embed whose embedding fails keeps the artifact's current
// vector. Before the fix the re-embed deleted the row under the artifact's
// key, which is the live, layered row on those backends, before it embedded.
func TestReembed_KeepsCurrentVectorOnLayerIndependentIDs(t *testing.T) {
	ctx := core.ContextWithTenant(context.Background(), "t")
	st := reembedFixture(t)
	vec := newIDKeyed(8)
	v := make([]float32, 8)
	v[0] = 1
	if err := vec.mem.Put(ctx, "t", "pub", "pub/x", "1.0.0", v); err != nil {
		t.Fatal(err)
	}
	reg := reembedRegistry(st, vec, downEmbedder{fakeEmbedder{dim: 8}})
	res, err := reg.Reembed(ctx, core.ReembedOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := vec.mem.Query(ctx, "t", v, 10, vector.Layers("pub")); len(got) != 1 {
		t.Errorf("after a re-embed whose embedding failed (%d failures), the artifact's vector is gone", len(res.Failed))
	}
}

// Spec: §4.7 — on a backend whose layerless rows have keys of their own
// (Pinecone), a re-embed deletes the artifact's layerless row only after it
// wrote the new row, and not at all when the embedding fails.
func TestReembed_DeletesSeparateLayerlessKeyAfterTheWrite(t *testing.T) {
	ctx := core.ContextWithTenant(context.Background(), "t")
	st := reembedFixture(t)
	down := newSeparateKeys(8)
	if _, err := reembedRegistry(st, down, downEmbedder{fakeEmbedder{dim: 8}}).Reembed(ctx, core.ReembedOptions{}); err != nil {
		t.Fatal(err)
	}
	if ops := down.recorded(); len(ops) != 0 {
		t.Errorf("operations with the embedder down = %v, want none", ops)
	}
	up := newSeparateKeys(8)
	res, err := reembedRegistry(st, up, fakeEmbedder{dim: 8}).Reembed(ctx, core.ReembedOptions{})
	if err != nil || len(res.Failed) != 0 {
		t.Fatalf("re-embed = %+v, %v", res, err)
	}
	want := []string{"put pub/x@1.0.0", "delete-layerless pub/x@1.0.0"}
	if ops := up.recorded(); strings.Join(ops, ",") != strings.Join(want, ",") {
		t.Errorf("operations = %v, want %v", ops, want)
	}
}

// Spec: §4.7 — a re-embed deletes the layerless domain embedding of a path
// after it wrote the path's embedding, on every backend that deletes such
// rows by key, because its version differs from the one the write records.
func TestReembed_DeletesLayerlessDomainKey(t *testing.T) {
	ctx := core.ContextWithTenant(context.Background(), "t")
	st := reembedFixture(t)
	if err := st.PutDomain(ctx, store.DomainRecord{TenantID: "t", Layer: "pub", Path: "pub",
		Raw: []byte("---\ndescription: d\n---\n")}, ""); err != nil {
		t.Fatal(err)
	}
	vec := newIDKeyed(8)
	v := make([]float32, 8)
	v[0] = 1
	if err := vec.mem.Put(ctx, "t", "", "pub", legacyDomainVersion, v); err != nil {
		t.Fatal(err)
	}
	res, err := reembedRegistry(st, vec, fakeEmbedder{dim: 8}).Reembed(ctx, core.ReembedOptions{})
	if err != nil || len(res.Failed) != 0 {
		t.Fatalf("re-embed = %+v, %v", res, err)
	}
	got := layersOfRows(t, vec.mem)
	if _, ok := got["pub@"+legacyDomainVersion]; ok {
		t.Errorf("the layerless domain embedding survived a full re-embed: %v", got)
	}
	if got["pub@"+core.DomainVectorVersion("pub")] != "pub" {
		t.Errorf("the domain embedding was not written: %v", got)
	}
}

// deleterFails is a separate-key backend whose layerless delete fails.
type deleterFails struct{ *separateKeys }

func (deleterFails) DeleteLayerless(context.Context, string, string, string) error {
	return errors.New("backend down")
}

// Spec: §4.7 — a layerless delete that fails after the write is a failure of
// the re-embed, so the tenant's degraded mark is kept.
func TestReembed_FailedLayerlessDeleteIsAFailure(t *testing.T) {
	ctx := core.ContextWithTenant(context.Background(), "t")
	st := reembedFixture(t)
	if err := st.SetVectorLayerMark(ctx, "t", true); err != nil {
		t.Fatal(err)
	}
	vec := deleterFails{newSeparateKeys(8)}
	res, err := reembedRegistry(st, vec, fakeEmbedder{dim: 8}).Reembed(ctx, core.ReembedOptions{})
	if err != nil || len(res.Failed) != 1 {
		t.Fatalf("re-embed = %+v, %v; want one failure", res, err)
	}
	if marked, _ := st.VectorLayerMark(ctx, "t"); !marked {
		t.Errorf("a re-embed with a failed layerless delete cleared the mark")
	}
}

// drainFixture queues the row of team/a@1.0.0 in layer team and returns the
// store.
func drainFixture(t *testing.T, now time.Time) *store.Memory {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "team", SourceType: "local", LocalPath: "/x"}); err != nil {
		t.Fatal(err)
	}
	rec := store.ManifestRecord{TenantID: "t", ArtifactID: "team/a", Version: "1.0.0",
		ContentHash: "sha256:x", Type: "agent", Description: "d", Layer: "team"}
	if err := st.PutManifestWithVectorPending(ctx, rec, store.VectorPending{TenantID: "t", ArtifactID: "team/a",
		Version: "1.0.0", Layer: "team", Text: "embed", EnqueuedAt: now, NextRetryAt: now}, ""); err != nil {
		t.Fatal(err)
	}
	return st
}

// Spec: §4.7, §8.4 — the drain holds the row of a layer that is unregistered
// but not purged, so a restore within the recovery window writes the vector.
// Before the fix the drain marked the row done unwritten, and the restored
// artifact had no vector until a full re-embed.
func TestVectorOutbox_HoldsRowOfRestorableLayer(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	st := drainFixture(t, now)
	if err := st.DeleteLayerConfig(ctx, "t", "team"); err != nil {
		t.Fatal(err)
	}
	vec := vector.NewMemory(8)
	w := &vectorDrainWorker{outbox: st, vec: vec, embedder: fakeEmbedder{dim: 8}, interval: time.Second, batch: 50, layers: st}
	w.runOnce(ctx, now.Add(time.Minute))
	pending, _ := st.ListVectorPending(ctx, 10, now.Add(time.Hour))
	if len(pending) != 1 || !strings.Contains(pending[0].LastError, "unregistered") {
		t.Fatalf("outbox while the layer is unregistered = %+v, want the row held", pending)
	}
	if got := layersOfRows(t, vec); len(got) != 0 {
		t.Fatalf("the drain wrote a vector of an unregistered layer: %v", got)
	}
	if err := st.RestoreLayerConfig(ctx, "t", "team"); err != nil {
		t.Fatal(err)
	}
	w.runOnce(ctx, now.Add(time.Hour))
	if got := layersOfRows(t, vec); got["team/a@1.0.0"] != "team" {
		t.Errorf("restored layer team: vectors %v, want team/a written", got)
	}
	if left, _ := st.ListVectorPending(ctx, 10, now.Add(48*time.Hour)); len(left) != 0 {
		t.Errorf("outbox after the restore = %+v, want empty", left)
	}
}

// Spec: §4.7 — the drain drops the row of a layer that was never registered.
func TestVectorOutbox_DropsRowOfUnknownLayer(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	st := drainFixture(t, now)
	if err := st.PutManifestWithVectorPending(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: "ghost/a", Version: "1.0.0",
		ContentHash: "sha256:g", Type: "agent", Description: "d", Layer: "ghost"},
		store.VectorPending{TenantID: "t", ArtifactID: "ghost/a", Version: "1.0.0", Layer: "ghost", Text: "embed",
			EnqueuedAt: now, NextRetryAt: now}, ""); err != nil {
		t.Fatal(err)
	}
	vec := vector.NewMemory(8)
	w := &vectorDrainWorker{outbox: st, vec: vec, embedder: fakeEmbedder{dim: 8}, interval: time.Second, batch: 50, layers: st}
	w.runOnce(ctx, now.Add(time.Minute))
	if left, _ := st.ListVectorPending(ctx, 10, now.Add(48*time.Hour)); len(left) != 0 {
		t.Errorf("outbox = %+v, want both rows drained", left)
	}
	if got := layersOfRows(t, vec); got["team/a@1.0.0"] != "team" || len(got) != 1 {
		t.Errorf("vectors = %v, want team/a only", got)
	}
}

// Spec: §4.7 — a row held for an unregistered layer does not raise
// vector.outbox_lagging, however long it waits. Before the fix the held row
// counted toward the outbox depth and age and fired the lag event.
func TestVectorOutbox_HeldRowDoesNotRaiseLag(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	st := drainFixture(t, now)
	if err := st.DeleteLayerConfig(ctx, "t", "team"); err != nil {
		t.Fatal(err)
	}
	lagged := 0
	w := &vectorDrainWorker{outbox: st, vec: vector.NewMemory(8), embedder: fakeEmbedder{dim: 8}, interval: time.Second,
		batch: 50, layers: st, lagDepth: 1, lagAge: time.Minute, onLagging: func(int, time.Duration) { lagged++ }}
	w.runOnce(ctx, now.Add(24*time.Hour))
	w.runOnce(ctx, now.Add(48*time.Hour))
	if pending, _ := st.ListVectorPending(ctx, 10, now.Add(72*time.Hour)); len(pending) != 1 {
		t.Fatalf("outbox = %+v, want the row held", pending)
	}
	if lagged != 0 {
		t.Errorf("vector.outbox_lagging raised %d time(s) for a held row", lagged)
	}
}

// Spec: §4.7 — while a row is held, a real backlog that starts later in the
// recovery window still raises vector.outbox_lagging. Before the fix the held
// row raised the event at once and kept the outbox in the lagging state, so
// the later backlog raised nothing.
func TestVectorOutbox_LaterBacklogRaisesLagBesideHeldRow(t *testing.T) {
	ctx := context.Background()
	t0 := time.Now().UTC()
	st := drainFixture(t, t0)
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "live", SourceType: "local", LocalPath: "/x/live"}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteLayerConfig(ctx, "t", "team"); err != nil {
		t.Fatal(err)
	}
	var events []int
	w := &vectorDrainWorker{outbox: st, vec: vector.NewMemory(8), embedder: fakeEmbedder{dim: 8}, interval: time.Second,
		batch: 50, layers: st, lagAge: 300 * time.Second, lagDepth: 100,
		onLagging: func(depth int, _ time.Duration) { events = append(events, depth) }}
	w.runOnce(ctx, t0.Add(10*time.Minute))
	if len(events) != 0 {
		t.Fatalf("the held row alone raised vector.outbox_lagging: %v", events)
	}
	later := t0.Add(48 * time.Hour)
	for _, id := range []string{"live/a", "live/b", "live/c"} {
		if err := st.PutManifestWithVectorPending(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: id, Version: "1.0.0",
			ContentHash: "sha256:" + id, Type: "agent", Description: "d", Layer: "live"},
			store.VectorPending{TenantID: "t", ArtifactID: id, Version: "1.0.0", Layer: "live", Text: "embed",
				EnqueuedAt: later, NextRetryAt: later}, ""); err != nil {
			t.Fatal(err)
		}
	}
	w.embedder = downEmbedder{fakeEmbedder{dim: 8}}
	w.runOnce(ctx, later.Add(time.Hour))
	if len(events) != 1 || events[0] != 3 {
		t.Errorf("lagging events = %v, want one for the backlog of 3 rows", events)
	}
}

// checkFails is a managed backend whose layerless check cannot answer, as on
// a Weaviate collection without null-state indexing, and which deletes
// layerless rows by key.
type checkFails struct{ layerlessManaged }

func (checkFails) HasRowsWithoutLayer(context.Context, string) (bool, error) {
	return false, errors.New("weaviate: graphql: Nullstate must be indexed to be filterable")
}

// Spec: §8.4 — the purge deletes the layer's layerless rows by key whether or
// not the backend can answer a layerless check. Before the fix a check that
// could not answer deferred the purge of every layer, sweep after sweep.
func TestStoreRetention_PurgeDoesNotNeedTheLayerlessCheck(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	mem := vector.NewMemory(8)
	v := make([]float32, 8)
	v[0] = 1
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "gone", SourceType: "local", LocalPath: "/x"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: "gone/a", Version: "1.0.0",
		ContentHash: "sha256:g", Type: "agent", Description: "d", Layer: "gone"}); err != nil {
		t.Fatal(err)
	}
	if err := mem.Put(ctx, "t", "", "gone/a", "1.0.0", v); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteLayerConfig(ctx, "t", "gone"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	deferred := 0
	r := storeRetention{st: st, vec: checkFails{layerlessManaged{mem}}, onDeferred: func() { deferred++ }, layerWindow: time.Nanosecond}
	r.runOnce(ctx)
	if d, _ := st.ListDeletedLayerConfigs(ctx, "t"); len(d) != 0 || deferred != 0 {
		t.Errorf("layer unpurged after a sweep (%d deferrals)", deferred)
	}
	if got := layersOfRows(t, mem); len(got) != 0 {
		t.Errorf("layerless rows of the purged layer survived: %v", got)
	}
}

// secretError fails DeleteLayer with an error that quotes credentials.
type secretError struct{ *vector.Memory }

func (secretError) DeleteLayer(context.Context, string, string) error {
	return fmt.Errorf("post https://alice:hunter2@vectors.acme.com/delete?api_key=k3y with token tok-0123456789: %w", vector.ErrUnreachable)
}

// Spec: §8.1, §8.4 — layer.purge_deferred belongs to the tenant's audit
// stream, and its reason carries the backend error with credentials removed,
// as the outbox records it.
func TestStoreRetention_DeferralNamesTenantAndRedacts(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	vec := secretError{vector.NewMemory(8)}
	expiredLayers(t, st, vec, "gone")
	sink := &recordingSink{}
	r := storeRetention{st: st, vec: vec, sink: sink, layerWindow: time.Nanosecond,
		redact: newOutboxRedactor("tok-0123456789")}
	r.runOnce(ctx)
	events := sink.all()
	if len(events) != 1 {
		t.Fatalf("audit events = %+v, want one layer.purge_deferred", events)
	}
	if events[0].Tenant != "t" {
		t.Errorf("event tenant = %q, want t", events[0].Tenant)
	}
	reason := events[0].Context["reason"]
	for _, secret := range []string{"hunter2", "k3y", "tok-0123456789"} {
		if strings.Contains(reason, secret) {
			t.Errorf("reason %q carries the secret %q", reason, secret)
		}
	}
	if !strings.Contains(reason, "vectors.acme.com") {
		t.Errorf("reason %q lost the backend host", reason)
	}
}
