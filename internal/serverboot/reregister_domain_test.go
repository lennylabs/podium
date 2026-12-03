package serverboot

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// managedLikeBackend is the in-memory backend seen as a managed backend: the
// ingest wiring embeds no DOMAIN.md for it.
type managedLikeBackend struct{ *vector.Memory }

// LayerlessKeySeparate makes the fake a managed backend for the purge.
func (managedLikeBackend) LayerlessKeySeparate() bool { return false }

// DeleteLayerless deletes nothing: the fake holds no layerless vector.
func (managedLikeBackend) DeleteLayerless(context.Context, string, string, string) error { return nil }

// registerOverHTTP registers layerID through the layer endpoint, as an admin.
func registerOverHTTP(t *testing.T, base, layerID string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"id": layerID, "source_type": "local", "local_path": "/x/" + layerID, "public": true})
	resp, err := http.Post(base+"/v1/layers", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("register %s: HTTP %d", layerID, resp.StatusCode)
	}
}

// managedIngest runs an ingest cycle with the managed wiring: no embedder,
// and the deletion of stale DOMAIN.md embeddings.
func managedIngest(t *testing.T, st store.Store, vec vector.Provider, layerID string, files fstest.MapFS) {
	t.Helper()
	ctx := context.Background()
	claim, _, _, err := ingest.ClaimLayer(ctx, st, "t", layerID)
	if err != nil {
		t.Fatalf("ClaimLayer: %v", err)
	}
	if _, err := ingest.Ingest(ctx, st, ingest.Request{TenantID: "t", LayerID: layerID, Files: files, IngestClaim: claim,
		DomainVectorDelete: buildDomainVectorDelete(vec)}); err != nil {
		t.Fatalf("ingest %s: %v", layerID, err)
	}
}

// Spec: §8.4, §4.7 — a layer ID registered again over an unregistered row
// starts with no vector of the earlier registration: the registration
// deletes the layer's vectors, and the new registration's ingest of a
// DOMAIN.md at the same path, which revives the earlier record, deletes the
// path's stale embedding on a backend whose ingest embeds no DOMAIN.md.
// Before the fix the earlier registration's DOMAIN.md text kept ranking the
// path for the new registration's readers.
func TestReregistration_SameDOMAINmdLeavesNoEarlierEmbedding(t *testing.T) {
	for name, st := range reregStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			vec := managedLikeBackend{vector.NewMemory(8)}
			reset := registrationVectorReset(storeRetention{st: st, vec: vec})
			e := server.NewLayerEndpoint(st, "t", server.NewModeTracker()).WithLayerVectorReset(reset)
			ts := httptest.NewServer(e.Handler())
			t.Cleanup(ts.Close)

			registerOverHTTP(t, ts.URL, "board")
			managedIngest(t, st, vec, "board", fstest.MapFS{
				"finance/DOMAIN.md":               {Data: []byte("---\ndescription: Project Nightingale acquisition of Globex\n---\n")},
				"finance/nightingale/ARTIFACT.md": {Data: []byte(domainVectorArtifact("deal room"))},
			})
			// A full re-embed writes the board registration's vectors.
			reg := core.New(st, "t", []layer.Layer{{ID: "board", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).
				WithVectorSearch(vec, topicEmbedder{})
			if _, err := reg.Reembed(core.ContextWithTenant(ctx, "t"), core.ReembedOptions{}); err != nil {
				t.Fatal(err)
			}
			if got := layersOfRows(t, vec.Memory); len(got) == 0 {
				t.Fatalf("control: the re-embed wrote no vector")
			}
			if err := st.DeleteLayerConfig(ctx, "t", "board"); err != nil {
				t.Fatal(err)
			}
			registerOverHTTP(t, ts.URL, "board")
			if got := layersOfRows(t, vec.Memory); len(got) != 0 {
				t.Errorf("vectors after the registration over board = %v, want none of the earlier registration", got)
			}
			// The earlier registration's vector comes back (a deferred
			// deletion); the new registration's ingest of the same path
			// still removes the stale domain embedding.
			v := make([]float32, 8)
			v[3] = 1
			if err := vec.Put(ctx, "t", "board", "finance", core.DomainVectorVersion("board"), v); err != nil {
				t.Fatal(err)
			}
			managedIngest(t, st, vec, "board", fstest.MapFS{
				// The same DOMAIN.md at the same path: the ingest revives the
				// earlier registration's record.
				"finance/DOMAIN.md":            {Data: []byte("---\ndescription: Project Nightingale acquisition of Globex\n---\n")},
				"finance/expenses/ARTIFACT.md": {Data: []byte(domainVectorArtifact("expense helper"))},
			})
			if _, ok := layersOfRows(t, vec.Memory)["finance@"+core.DomainVectorVersion("board")]; ok {
				t.Errorf("the earlier registration's finance embedding survived the new registration's ingest")
			}
		})
	}
}

// Spec: §8.4 — a registration whose vector deletion the vector store does
// not confirm proceeds and is reported as a deferred purge with the purge
// field registration; a registration over a live row deletes nothing.
func TestRegistrationVectorReset_DeferralAndLiveRow(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	sink := &recordingSink{}
	deferred := 0
	failing := registrationVectorReset(storeRetention{st: st, vec: layerFails{vector.NewMemory(8)}, sink: sink,
		onDeferred: func() { deferred++ }})
	failing(ctx, "t", "board")
	events := sink.all()
	if deferred != 1 || len(events) != 1 || events[0].Type != audit.EventLayerPurgeDeferred ||
		events[0].Context["purge"] != "registration" || events[0].Tenant != "t" || events[0].Target != "board" {
		t.Errorf("deferrals = %d, events = %+v; want one registration deferral for board", deferred, events)
	}
	notOpen := registrationVectorReset(storeRetention{st: st, vecOpenFailed: true, onDeferred: func() { deferred++ }})
	notOpen(ctx, "t", "board")
	if deferred != 2 {
		t.Errorf("deferrals with the backend not open = %d, want 2", deferred)
	}
	if registrationVectorReset(storeRetention{st: st}) != nil {
		t.Errorf("a registry with no vector backend got a reset")
	}
	// The start path resets an unheld layer and leaves a live one.
	mem := vector.NewMemory(8)
	v := make([]float32, 8)
	v[0] = 1
	for _, l := range []string{"live", "unheld"} {
		if err := mem.Put(ctx, "t", l, l+"/a", "1.0.0", v); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "live", SourceType: "local", LocalPath: "/x"}); err != nil {
		t.Fatal(err)
	}
	reset := registrationVectorReset(storeRetention{st: st, vec: mem})
	for _, l := range []string{"live", "unheld"} {
		if err := registerAndReset(ctx, st, reset, store.LayerConfig{TenantID: "t", ID: l, SourceType: "local", LocalPath: "/y"}); err != nil {
			t.Fatal(err)
		}
	}
	got := layersOfRows(t, mem)
	if got["live/a@1.0.0"] != "live" || len(got) != 1 {
		t.Errorf("vectors after the start registrations = %v, want live's only", got)
	}
	// The --layer-path start writes through startRegistrationStore.
	if err := mem.Put(ctx, "t", "path", "path/a", "1.0.0", v); err != nil {
		t.Fatal(err)
	}
	if _, err := (startRegistrationStore{Store: st, reset: reset}).RegisterLayerConfig(ctx,
		store.LayerConfig{TenantID: "t", ID: "path", SourceType: "local", LocalPath: "/z"}, nil, true); err != nil {
		t.Fatal(err)
	}
	if _, ok := layersOfRows(t, mem)["path/a@1.0.0"]; ok {
		t.Errorf("the --layer-path start registration left the earlier vectors of path")
	}
	if err := registerAndReset(ctx, st, nil, store.LayerConfig{TenantID: "t", ID: "fresh", SourceType: "local", LocalPath: "/f"}); err != nil {
		t.Fatal(err)
	}
}

// layerFails is the in-memory backend whose DeleteLayer fails.
type layerFails struct{ *vector.Memory }

func (layerFails) DeleteLayer(context.Context, string, string) error { return vector.ErrUnreachable }
