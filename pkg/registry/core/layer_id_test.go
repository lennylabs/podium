package core_test

import (
	"context"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §4.6 (Stored layers whose ID breaks the rule, Layer-qualified reads)
// — a layer an earlier release stored under an ID the layer ID rule refuses
// is left out of every caller's resolution order: a load that names the ID
// alone is served from the next layer, a read that names the layer is
// answered registry.not_found, the admin diagnostic override does not reach
// it, and search and load_domain carry none of its content.
func TestResolution_StoredLayerWithInvalidID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: resTenant}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	if err := st.GrantAdmin(ctx, store.AdminGrant{UserID: "erin", OrgID: resTenant}); err != nil {
		t.Fatalf("GrantAdmin: %v", err)
	}
	resLayer(t, st, store.LayerConfig{ID: "org-defaults", Order: 1, Organization: true})
	resLayer(t, st, store.LayerConfig{ID: "Team Finance", Order: 2, Organization: true})
	resLayer(t, st, store.LayerConfig{ID: "overlay", Order: 3, Organization: true})
	resRow(t, st, "org-defaults", resID, "1.0.0", 0)
	resRow(t, st, "Team Finance", resID, "2.0.0", 1)
	resRow(t, st, "overlay", resID, "3.0.0", 2)
	resRow(t, st, "Team Finance", "finance/hidden-only", "1.0.0", 1, func(m *store.ManifestRecord) {
		m.Description = "hidden payroll export"
	})
	reg, err := core.New(st, resTenant, []layer.Layer{{ID: "Team Finance", Visibility: layer.Visibility{Public: true}}}).WithLayerRows(ctx, resTenant)
	if err != nil {
		t.Fatalf("WithLayerRows: %v", err)
	}
	for _, c := range []struct {
		caller string
		opts   core.LoadArtifactOptions
		want   string
	}{
		{"carol", core.LoadArtifactOptions{}, "org-defaults 1.0.0 []"},
		{"carol", core.LoadArtifactOptions{Layer: "Team Finance"}, "-"},
		{"carol", core.LoadArtifactOptions{Layer: "overlay"}, "-"},
		{"erin", core.LoadArtifactOptions{AsAdmin: true}, "org-defaults 1.0.0 []"},
		{"erin", core.LoadArtifactOptions{AsAdmin: true, Layer: "Team Finance"}, "-"},
	} {
		if got := resServed(t, reg, c.caller, c.opts); got != c.want {
			t.Errorf("%s %+v = %q, want %q", c.caller, c.opts, got, c.want)
		}
	}
	for _, asAdmin := range []bool{false, true} {
		caller := resCallers["carol"]
		if asAdmin {
			caller = resCallers["erin"]
		}
		res, err := reg.SearchArtifacts(ctx, caller, core.SearchArtifactsOptions{Query: "payroll", AsAdmin: asAdmin})
		if err != nil {
			t.Fatalf("SearchArtifacts: %v", err)
		}
		for _, d := range res.Results {
			if d.ID == "finance/hidden-only" {
				t.Errorf("search (admin %v) returned an artifact of the layer whose ID breaks the rule", asAdmin)
			}
		}
	}
	dom, err := reg.LoadDomain(ctx, resCallers["carol"], "finance", core.LoadDomainOptions{})
	if err != nil {
		t.Fatalf("LoadDomain: %v", err)
	}
	for _, n := range dom.Notable {
		if n.ID == "finance/hidden-only" {
			t.Error("load_domain listed an artifact of the layer whose ID breaks the rule")
		}
	}
}
