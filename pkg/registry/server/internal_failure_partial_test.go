package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/lint"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// The tests in this file reach the §6.10 internal-failure arms that run only
// when a dependency fails after an earlier call of the same request
// succeeded, such as a transient outage between two queries. A closed store
// cannot reach them, because the earlier call fails first, so each test fails
// one store method through failStore and lets the rest of the request read
// the store. Like internal_failure_test.go, they capture the process-wide
// log and do not run in parallel.

// Spec: §6.10 (Internal failures), §7.3.1 — a user-defined layer registration
// whose cap check cannot list the tenant's layers, after the registration
// looked the layer up, answers the fixed message and a trace ID.
func TestInternalFailure_LayerCapCheckHidesTheStore(t *testing.T) {
	logs := captureLog(t)
	mem := store.NewMemory()
	if err := mem.CreateTenant(context.Background(), store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	ts := layerMux(server.NewLayerEndpoint(failStore{Store: mem, fail: map[string]bool{"ListLayerConfigs": true}}, "t", nil))
	t.Cleanup(ts.Close)
	status, raw := call(t, http.MethodPost, ts.URL+"/v1/layers",
		`{"id":"mine","source_type":"local","local_path":"/srv/mine","user_defined":true,"owner":"bob@acme.com"}`, nil)
	assertOpaque(t, "POST /v1/layers (cap check fails)", status, http.StatusInternalServerError, raw, logs, "127.0.0.1:55440")
}

// Spec: §6.10 (Internal failures), §7.3.1 — a restore whose write fails with
// an error other than not-found, after the restore read the tombstoned
// layer, answers the fixed message and a trace ID.
func TestInternalFailure_LayerRestoreWriteHidesTheStore(t *testing.T) {
	logs := captureLog(t)
	mem := store.NewMemory()
	ctx := context.Background()
	if err := mem.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "team", SourceType: "local", LocalPath: "/srv/team", Public: true}); err != nil {
		t.Fatal(err)
	}
	if err := mem.DeleteLayerConfig(ctx, "t", "team"); err != nil {
		t.Fatal(err)
	}
	ts := layerMux(server.NewLayerEndpoint(failStore{Store: mem, fail: map[string]bool{"RestoreLayerConfig": true}}, "t", nil))
	t.Cleanup(ts.Close)
	status, raw := call(t, http.MethodPost, ts.URL+"/v1/layers/restore?id=team", "", nil)
	assertOpaque(t, "POST /v1/layers/restore (RestoreLayerConfig fails)", status, http.StatusInternalServerError, raw, logs, "127.0.0.1:55440")
}

// Spec: §6.10 (Internal failures), §7.3.1 — an overlap rebuild whose listing
// of the served artifacts fails, with the check on and a search index
// configured, answers the fixed message and a trace ID rather than the
// registry.overlap_rebuild_unavailable refusal.
func TestInternalFailure_OverlapRebuildHidesTheStore(t *testing.T) {
	logs := captureLog(t)
	mem := store.NewMemory()
	if err := mem.CreateTenant(context.Background(), store.Tenant{ID: "default"}); err != nil {
		t.Fatal(err)
	}
	reg := core.New(failStore{Store: mem, fail: map[string]bool{"ListManifests": true}}, "default", nil).
		WithVectorSearch(vector.NewMemory(8), leakingEmbedder{}).
		WithOverlapChecks(lint.Thresholds{}, lint.SemanticConfig{Enabled: true})
	ts := httptest.NewServer(server.New(reg, server.WithUnauthenticatedReembed()).Handler())
	t.Cleanup(ts.Close)
	status, raw := call(t, http.MethodPost, ts.URL+"/v1/admin/overlap/rebuild", "", nil)
	assertOpaque(t, "POST /v1/admin/overlap/rebuild (ListManifests fails)", status, http.StatusInternalServerError, raw, logs, "127.0.0.1:55440")
}

// rereadFailStore refuses every conditional tenant write as changed and fails
// every tenant read after the first refusal, so a PATCH whose first read
// succeeded reaches the re-read of its retry loop and finds the store down.
type rereadFailStore struct {
	changingTenantStore
	refused atomic.Bool
}

func (s *rereadFailStore) UpdateTenantIf(ctx context.Context, t, expect store.Tenant) error {
	s.refused.Store(true)
	return s.changingTenantStore.UpdateTenantIf(ctx, t, expect)
}

func (s *rereadFailStore) GetTenant(ctx context.Context, id string) (store.Tenant, error) {
	if s.refused.Load() {
		return store.Tenant{}, errDriver
	}
	return s.changingTenantStore.GetTenant(ctx, id)
}

// Spec: §6.10 (Internal failures), §7.3.3, §4.7.11 (Tenant trust floor) — a
// tenant PATCH answers a store failure at each step after its first read
// with the fixed message and a trace ID: the conditional write failing with
// an error other than a changed record, the re-read after a changed record,
// and the listing of the layers the new floor makes invalid after the write
// committed.
func TestInternalFailure_TenantUpdateStepsHideTheStore(t *testing.T) {
	logs := captureLog(t)
	passCheck := func(context.Context, store.LayerConfig) (string, error) { return "", nil }
	for _, c := range []struct {
		label string
		boot  func(*store.Memory) *core.Registry
	}{
		{"UpdateTenantIf fails", func(mem *store.Memory) *core.Registry {
			return core.New(failStore{Store: mem, fail: map[string]bool{"UpdateTenantIf": true}}, "default", nil)
		}},
		{"re-read fails", func(mem *store.Memory) *core.Registry {
			return core.New(&rereadFailStore{changingTenantStore: changingTenantStore{mem}}, "default", nil)
		}},
		{"InvalidTrustLayers fails", func(mem *store.Memory) *core.Registry {
			return core.New(failStore{Store: mem, fail: map[string]bool{"ListLayerConfigs": true}}, "default", nil).
				WithAttestationPolicyCheck(passCheck)
		}},
	} {
		mem := store.NewMemory()
		url := floorTenantServerOver(t, c.boot(mem), mem)
		status, raw := call(t, http.MethodPatch, url, `{"trust_floor_mode":"require"}`, nil)
		assertOpaque(t, "PATCH /v1/admin/tenants/{id} ("+c.label+")", status, http.StatusInternalServerError, raw, logs, "127.0.0.1:55440")
	}
}

// Spec: §6.10 (Internal failures), §4.6 (Fallback list) — show-effective whose
// layer listing fails after the admin check read the grant answers from the
// fallback list and carries no store text. core.ShowEffective resolves the
// layers as a read does and returns no error, so the handler's
// registry.unavailable arm does not run; this test fails when a store error
// starts to reach that arm, which then needs the internal-failure assertions.
func TestInternalFailure_ShowEffectiveFallsBackWithoutTheStore(t *testing.T) {
	mem := store.NewMemory()
	ctx := context.Background()
	if err := mem.CreateTenant(ctx, store.Tenant{ID: "default"}); err != nil {
		t.Fatal(err)
	}
	const admin = "alice@acme.com"
	if err := mem.GrantAdmin(ctx, store.AdminGrant{UserID: admin, OrgID: "default"}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutLayerConfig(ctx, store.LayerConfig{TenantID: "default", ID: "team", SourceType: "local", Organization: true}); err != nil {
		t.Fatal(err)
	}
	// The registry keeps layer rows, as serverboot builds it, so a failed
	// read answers from the fallback list that the start seeded. The boot
	// list names a layer the store does not hold, so an answer from it is
	// told apart from an answer from the fallback list.
	fail := map[string]bool{}
	boot := []layer.Layer{{ID: "boot-only", Visibility: layer.Visibility{Public: true}}}
	reg, err := core.New(failStore{Store: mem, fail: fail}, "default", boot).WithLayerRows(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	// A layer registered after the start is in the store and absent from
	// the fallback list, so a read that reached the store would report it.
	if err := mem.PutLayerConfig(ctx, store.LayerConfig{TenantID: "default", ID: "added-later", SourceType: "local", Organization: true}); err != nil {
		t.Fatal(err)
	}
	fail["ListLayerConfigs"] = true
	srv := server.New(reg,
		server.WithIdentityResolver(func(*http.Request) layer.Identity {
			return layer.Identity{Sub: admin, IsAuthenticated: true}
		}))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	label := "GET /v1/admin/show-effective (ListLayerConfigs fails)"
	status, raw := call(t, http.MethodGet, ts.URL+"/v1/admin/show-effective?user_id=bob@acme.com", "", nil)
	if status != http.StatusOK {
		t.Fatalf("%s: status = %d, want 200 from the fallback list: %s", label, status, raw)
	}
	assertNoLeak(t, label, raw)
	var got struct {
		Layers []core.EffectiveLayer `json:"layers"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("%s: decode %s: %v", label, raw, err)
	}
	if len(got.Layers) != 1 || got.Layers[0].LayerID != "team" || !got.Layers[0].Visible {
		t.Errorf("%s: layers = %+v, want only the fallback list's visible layer team", label, got.Layers)
	}
}
