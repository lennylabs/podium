package serverboot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// downEmbedder is an embedding provider that is unreachable.
type downEmbedder struct{ fakeEmbedder }

func (downEmbedder) Embed(context.Context, []string) ([][]float32, error) {
	return nil, errors.New("embedding provider down")
}

// layersOfRows maps each row of tenant t, as id@version, to its layer.
func layersOfRows(t *testing.T, vec vector.Provider) map[string]string {
	t.Helper()
	probe := make([]float32, 8)
	probe[0] = 1
	got, err := vec.Query(context.Background(), "t", probe, 100, vector.AnyLayer())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, m := range got {
		out[m.ArtifactID+"@"+m.Version] = m.Layer
	}
	return out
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
		batch: 50, layers: st, lagDepth: 1, lagAge: time.Minute, lag: st, onLagging: func(int, time.Duration) { lagged++ }}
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
		batch: 50, layers: st, lagAge: 300 * time.Second, lagDepth: 100, lag: st,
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
