package serverboot

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// legacyFixture stores, in tenant t, manifests of a live layer, a layer
// unregistered within its recovery window, a configured layer with no store
// row, and a layer that no longer exists, plus a DOMAIN.md of the live
// layer, and writes every vector as a release that recorded no layer did.
func legacyFixture(t *testing.T, st store.Store, vec vector.Provider) {
	t.Helper()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"live", "unreg"} {
		if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: id, SourceType: "local", LocalPath: "/x/" + id}); err != nil {
			t.Fatal(err)
		}
	}
	v := make([]float32, 8)
	v[0] = 1
	for _, l := range []string{"live", "unreg", "declared", "vanished"} {
		if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: l + "/a", Version: "1.0.0",
			ContentHash: "sha256:" + l, Type: "agent", Description: "d " + l, Layer: l}); err != nil {
			t.Fatal(err)
		}
		if err := vec.Put(ctx, "t", "", l+"/a", "1.0.0", v); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.DeleteLayerConfig(ctx, "t", "unreg"); err != nil {
		t.Fatal(err)
	}
	if err := st.PutDomain(ctx, store.DomainRecord{TenantID: "t", Layer: "live", Path: "live",
		Raw: []byte("---\ndescription: live overview\n---\n")}); err != nil {
		t.Fatal(err)
	}
	for _, row := range []vector.RowKey{{ArtifactID: "ghost/a", Version: "1.0.0"}, {ArtifactID: "live", Version: legacyDomainVersion}} {
		if err := vec.Put(ctx, "t", "", row.ArtifactID, row.Version, v); err != nil {
			t.Fatal(err)
		}
	}
}

// layersOfRows maps each vector row of tenant t to the layer it records.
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

// Spec: §4.7 — at startup a collocated store gives each layerless vector the
// layer of the manifest it embeds, deletes one whose manifest or layer no
// longer exists and every layerless domain embedding, and then re-embeds the
// tenant's DOMAIN.md files. Before the fix every vector written by the
// earlier release stayed layerless and matched no search.
func TestRepairLegacyVectors_BackfillsCollocatedStores(t *testing.T) {
	for name, open := range domainVectorBackends(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			st, vec := open(t)
			legacyFixture(t, st, vec)
			reg := core.New(st, "t", []layer.Layer{{ID: "live", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).
				WithVectorSearch(vec, topicEmbedder{})

			repairLegacyVectors(ctx, st, vec, reg, []string{"live", "declared"})

			want := map[string]string{"live/a@1.0.0": "live", "unreg/a@1.0.0": "unreg", "declared/a@1.0.0": "declared"}
			deadline := time.Now().Add(5 * time.Second)
			var got map[string]string
			for {
				got = layersOfRows(t, vec)
				if got["live@"+core.DomainVectorVersion("live")] == "live" || time.Now().After(deadline) {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			for k, l := range want {
				if got[k] != l {
					t.Errorf("row %s records layer %q after the repair, want %q", k, got[k], l)
				}
			}
			for _, k := range []string{"vanished/a@1.0.0", "ghost/a@1.0.0", "live@" + legacyDomainVersion} {
				if _, ok := got[k]; ok {
					t.Errorf("row %s survived the repair", k)
				}
			}
			if got["live@"+core.DomainVectorVersion("live")] != "live" {
				t.Errorf("the live layer's DOMAIN.md was not re-embedded after the repair: %v", got)
			}
		})
	}
}

// legacyDetector is a managed-backend stand-in that reports, per tenant,
// whether it holds layerless vectors, and records Prepare.
type legacyDetector struct {
	has      map[string]bool
	err      error
	prepared bool
	prepErr  error
}

func (d *legacyDetector) HasRowsWithoutLayer(_ context.Context, tenant string) (bool, error) {
	return d.has[tenant], d.err
}

func (d *legacyDetector) Prepare(context.Context) error {
	d.prepared = true
	return d.prepErr
}

// detectOnly is the in-memory backend seen through vector.Provider alone, plus
// the detection and preparation of a legacyDetector.
type detectOnly struct {
	vector.Provider
	*legacyDetector
}

// Spec: §4.7 — on a backend that can only detect layerless vectors, the
// registry prepares the backend, and a tenant that holds such vectors reports
// its searches as degraded; a failed check marks nothing.
func TestRepairLegacyVectors_DetectsOnManagedBackends(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	for _, id := range []string{"t", "u"} {
		if err := st.CreateTenant(ctx, store.Tenant{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	mem := vector.NewMemory(8)
	det := &legacyDetector{has: map[string]bool{"t": true}, prepErr: errors.New("schema warning")}
	vec := detectOnly{Provider: mem, legacyDetector: det}
	reg := core.New(st, "t", []layer.Layer{{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).
		WithVectorSearch(vec, topicEmbedder{})
	repairLegacyVectors(ctx, st, vec, reg, nil)
	if !det.prepared {
		t.Errorf("Prepare was not called at startup")
	}
	degraded := func(tenant string) bool {
		res, err := reg.SearchArtifacts(core.ContextWithTenant(ctx, tenant), publicIdentity, core.SearchArtifactsOptions{Query: "x"})
		if err != nil {
			t.Fatal(err)
		}
		return res.Degraded
	}
	if !degraded("t") || degraded("u") {
		t.Errorf("degraded: t=%v u=%v, want only t", degraded("t"), degraded("u"))
	}

	failing := &legacyDetector{err: errors.New("unreachable")}
	reg2 := core.New(st, "t", nil).WithVectorSearch(detectOnly{Provider: mem, legacyDetector: failing}, topicEmbedder{})
	repairLegacyVectors(ctx, st, detectOnly{Provider: mem, legacyDetector: failing}, reg2, nil)
	if res, _ := reg2.SearchArtifacts(ctx, publicIdentity, core.SearchArtifactsOptions{Query: "x"}); res.Degraded {
		t.Errorf("a failed check marked the tenant degraded")
	}
}

var publicIdentity = layer.Identity{IsPublic: true}

// Spec: §4.7 — the repair reports a store that cannot list its tenants or
// layers, and leaves the rows unchanged.
func TestRepairLegacyVectors_StoreErrors(t *testing.T) {
	ctx := context.Background()
	mem := vector.NewMemory(8)
	v := make([]float32, 8)
	v[0] = 1
	if err := mem.Put(ctx, "t", "", "a", "1.0.0", v); err != nil {
		t.Fatal(err)
	}
	reg := core.New(store.NewMemory(), "t", nil).WithVectorSearch(mem, topicEmbedder{})
	repairLegacyVectors(ctx, tenantListFails{store.NewMemory()}, mem, reg, nil)
	st := layerListFails{store.NewMemory()}
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	repairLegacyVectors(ctx, st, mem, reg, nil)
	if rows, _ := mem.RowsWithoutLayer(ctx, "t"); len(rows) != 1 {
		t.Errorf("rows without a layer after failed repairs = %v, want the row unchanged", rows)
	}
	if _, err := backfillVectorLayers(ctx, manifestListFails{store.NewMemory()}, mem, mem, "t", nil); err == nil {
		t.Errorf("backfill with a failing manifest listing returned no error")
	}
}

type tenantListFails struct{ store.Store }

func (tenantListFails) ListTenants(context.Context) ([]store.Tenant, error) {
	return nil, errors.New("db down")
}

type layerListFails struct{ store.Store }

func (layerListFails) ListLayerConfigs(context.Context, string) ([]store.LayerConfig, error) {
	return nil, errors.New("db down")
}

type manifestListFails struct{ store.Store }

func (manifestListFails) ListManifestsIncludingDeleted(context.Context, string) ([]store.ManifestRecord, error) {
	return nil, errors.New("db down")
}
