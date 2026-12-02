package serverboot

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// tenantDeleteFails is the in-memory backend whose Delete fails, with an
// error that quotes credentials, for the tenants it names.
type tenantDeleteFails struct {
	*vector.Memory
	failing map[string]bool
}

func (f tenantDeleteFails) Delete(ctx context.Context, tenant, layerID, id, version string) error {
	if f.failing[tenant] {
		return fmt.Errorf("delete https://alice:hunter2@vectors.acme.com/x?api_key=k3y: %w", vector.ErrUnreachable)
	}
	return f.Memory.Delete(ctx, tenant, layerID, id, version)
}

// Spec: §8.4, §8.5 — the purge of versions soft-deleted in a registered layer
// is deferred per tenant: a tenant whose vector deletion fails keeps its
// versions, is counted, and gets a layer.purge_deferred event in its stream
// with a redacted reason, while the other tenants purge. This covers erased
// versions under a layer ID registered again. Before the fix one failure
// stopped the purge in every tenant and was only logged.
func TestStoreRetention_RemovalsDeferredPerTenantAndReported(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	for _, tn := range []string{"t", "u"} {
		if err := st.CreateTenant(ctx, store.Tenant{ID: tn}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: tn, ID: "alice-notes", SourceType: "local", LocalPath: "/x", UserDefined: true, Owner: "alice"}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: tn, ArtifactID: "notes/secret", Version: "1.0.0",
			ContentHash: "sha256:s", Type: "agent", Description: "erased content", Layer: "alice-notes"}); err != nil {
			t.Fatal(err)
		}
	}
	// t: an erasure unregisters the layer and an admin registers the ID
	// again; u: a removal soft-deletes a version of a live layer.
	if err := st.DeleteLayerConfig(ctx, "t", "alice-notes"); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "alice-notes", SourceType: "local", LocalPath: "/y"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SoftDeleteArtifacts(ctx, "u", "alice-notes", []string{"notes/secret"}, time.Now().UTC(), ""); err != nil {
		t.Fatal(err)
	}
	rows := func(tn string) int {
		ms, _ := st.ListManifestsIncludingDeleted(ctx, tn)
		return len(ms)
	}
	vec := tenantDeleteFails{Memory: vector.NewMemory(8), failing: map[string]bool{"t": true}}
	sink := &recordingSink{}
	deferred := 0
	r := storeRetention{st: st, vec: vec, sink: sink, onDeferred: func() { deferred++ }, layerWindow: time.Nanosecond,
		redact: newOutboxRedactor()}
	time.Sleep(2 * time.Millisecond)
	var logs bytes.Buffer
	log.SetOutput(&logs)
	r.runOnce(ctx)
	log.SetOutput(os.Stderr)
	if want := "store retention: purge of the removed versions of tenant t deferred (a version of layer alice-notes kept its vector)"; !strings.Contains(logs.String(), want) {
		t.Errorf("log = %q, want a line that starts %q", logs.String(), want)
	}
	if strings.Contains(logs.String(), "purge of layer alice-notes") {
		t.Errorf("log names a purge of the registered layer alice-notes: %q", logs.String())
	}
	if rows("u") != 0 {
		t.Errorf("tenant u kept %d version(s) although its vectors were deleted", rows("u"))
	}
	if rows("t") != 1 {
		t.Errorf("tenant t has %d version(s), want the erased version kept for the next sweep", rows("t"))
	}
	events := sink.all()
	if deferred != 1 || len(events) != 1 {
		t.Fatalf("deferrals = %d, events = %+v; want one of each for tenant t", deferred, events)
	}
	e := events[0]
	if e.Type != audit.EventLayerPurgeDeferred || e.Tenant != "t" || e.Target != "alice-notes" || e.Context["tenant"] != "t" ||
		e.Context["purge"] != "removed_versions" {
		t.Errorf("event = %+v, want layer.purge_deferred for tenant t, layer alice-notes", e)
	}
	if reason := e.Context["reason"]; strings.Contains(reason, "hunter2") || strings.Contains(reason, "k3y") || reason == "" {
		t.Errorf("reason = %q, want the error with its credentials removed", reason)
	}
	// The backend recovers: the next sweep purges t.
	vec.failing["t"] = false
	r.runOnce(ctx)
	if rows("t") != 0 {
		t.Errorf("tenant t kept %d version(s) after a sweep whose deletions succeed", rows("t"))
	}
}

// drainUnregisterRace unregisters the layer right after the drain read it as
// registered: an unregister that lands between the drain's two reads.
type drainUnregisterRace struct {
	*store.Memory
	done bool
}

func (s *drainUnregisterRace) GetLayerConfig(ctx context.Context, tenantID, id string) (store.LayerConfig, error) {
	cfg, err := s.Memory.GetLayerConfig(ctx, tenantID, id)
	if err == nil && !s.done {
		s.done = true
		_ = s.DeleteLayerConfig(ctx, tenantID, id)
	}
	return cfg, err
}

// Spec: §4.7 — an unregister that lands between the drain's layer read and
// its version read holds the row, so a restore writes its vector. Before the
// fix the version read as unserved and the row was dropped.
func TestVectorOutbox_UnregisterBetweenReadsHoldsRow(t *testing.T) {
	ctx := context.Background()
	mem := store.NewMemory()
	if err := mem.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "team", SourceType: "local", LocalPath: "/x"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	rec := store.ManifestRecord{TenantID: "t", ArtifactID: "team/a", Version: "1.0.0", ContentHash: "sha256:x",
		Type: "agent", Description: "d", Layer: "team"}
	if err := mem.PutManifestWithVectorPending(ctx, rec, store.VectorPending{TenantID: "t", ArtifactID: "team/a",
		Version: "1.0.0", Layer: "team", Text: "embed", EnqueuedAt: now, NextRetryAt: now}, ""); err != nil {
		t.Fatal(err)
	}
	vec := vector.NewMemory(8)
	w := &vectorDrainWorker{outbox: mem, vec: vec, embedder: fakeEmbedder{dim: 8}, interval: time.Second, batch: 50,
		layers: &drainUnregisterRace{Memory: mem}}
	w.runOnce(ctx, now.Add(time.Minute))
	if pending, _ := mem.ListVectorPending(ctx, 10, now.Add(time.Hour)); len(pending) != 1 {
		t.Fatalf("outbox after the racing unregister = %+v, want the row held", pending)
	}
	if err := mem.RestoreLayerConfig(ctx, "t", "team"); err != nil {
		t.Fatal(err)
	}
	w.layers = mem
	w.runOnce(ctx, now.Add(2*time.Hour))
	if got := layersOfRows(t, vec); got["team/a@1.0.0"] != "team" {
		t.Errorf("restored layer: vectors %v, want team/a written", got)
	}
}
