package core_test

import (
	"context"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// tenantDirectoryRegistry seeds tenants acme and globex, each with a layer
// "eng" whose groups: filter names eng and one artifact in it, and returns a
// registry bound to an unrouted tenant whose directory places bob in eng in
// globex's directory alone.
func tenantDirectoryRegistry(t *testing.T) *core.Registry {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemory()
	for _, tenant := range []string{"acme", "globex"} {
		if err := st.CreateTenant(ctx, store.Tenant{ID: tenant, Name: tenant}); err != nil {
			t.Fatalf("CreateTenant: %v", err)
		}
		if err := st.PutLayerConfig(ctx, store.LayerConfig{
			TenantID: tenant, ID: "eng", SourceType: "local", Order: 1, Groups: []string{"eng"},
		}); err != nil {
			t.Fatalf("PutLayerConfig: %v", err)
		}
		if err := st.PutManifest(ctx, store.ManifestRecord{
			TenantID: tenant, ArtifactID: tenant + "/runbook", Version: "1.0.0",
			ContentHash: "sha256:" + tenant, Type: "agent", Layer: "eng",
		}); err != nil {
			t.Fatalf("PutManifest: %v", err)
		}
	}
	reg, err := core.New(st, "unrouted", nil).WithLayerRows(ctx, "acme")
	if err != nil {
		t.Fatalf("WithLayerRows: %v", err)
	}
	return reg.WithGroupResolver(func(_ context.Context, tenant, group string) []string {
		if tenant == "globex" && group == "eng" {
			return []string{"bob"}
		}
		return nil
	})
}

// Spec: §4.7.1, §6.3.1 — the composed view and the §7.6 event audience
// expand a layer's groups: filter against the directory of the request's or
// the event's tenant. Before the fix the expander took no tenant, so one
// directory decided every tenant's groups: filters.
func TestRegistry_GroupExpansionUsesRequestTenant(t *testing.T) {
	t.Parallel()
	reg := tenantDirectoryRegistry(t)
	bob := layer.Identity{Sub: "bob", IsAuthenticated: true}
	for tenant, want := range map[string]int{"acme": 0, "globex": 1} {
		ctx := core.ContextWithTenant(context.Background(), tenant)
		res, err := reg.SearchArtifacts(ctx, bob, core.SearchArtifactsOptions{})
		if err != nil {
			t.Fatalf("%s search: %v", tenant, err)
		}
		if got := len(res.Results); got != want {
			t.Errorf("%s: bob sees %d artifacts, want %d", tenant, got, want)
		}
		a := reg.NewEventAudience(core.EventScope{TenantID: tenant, Layers: []string{"eng"}})
		if _, _, ok := a.Visible(context.Background(), bob, tenant); ok != (want == 1) {
			t.Errorf("%s: event visible = %t, want %t", tenant, ok, want == 1)
		}
	}
	eff, err := reg.ShowEffective(core.ContextWithTenant(context.Background(), "acme"), bob)
	if err != nil {
		t.Fatalf("ShowEffective: %v", err)
	}
	for _, l := range eff {
		if l.Visible {
			t.Errorf("acme ShowEffective lists %s visible to bob through globex's directory", l.LayerID)
		}
	}
}
