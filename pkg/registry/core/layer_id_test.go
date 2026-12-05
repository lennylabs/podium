package core_test

import (
	"context"
	"strings"
	gosync "sync"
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

// putDomain stores a DOMAIN.md record of layerID at path.
func putDomain(t *testing.T, st store.Store, layerID, path, description string) {
	t.Helper()
	raw := []byte("---\ndescription: " + description + "\n---\n\n" + description + "\n")
	if err := st.PutDomain(context.Background(), store.DomainRecord{TenantID: resTenant, Layer: layerID, Path: path, Raw: raw}, ""); err != nil {
		t.Fatalf("PutDomain %s %s: %v", layerID, path, err)
	}
}

// Spec: §4.6 (Stored layers whose ID breaks the rule) — no load_domain or
// search_domains call carries a DOMAIN.md of a layer whose ID breaks the
// layer ID rule, for a public caller, whose view filters no layer, and for an
// authenticated caller the layer's visibility admits: neither the requested
// domain's description, nor the root's subdomain entry, nor a domain search
// names it.
func TestDomains_StoredLayerWithInvalidID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: resTenant}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	resLayer(t, st, store.LayerConfig{ID: "org-defaults", Order: 1, Organization: true, Public: true})
	resLayer(t, st, store.LayerConfig{ID: "Team Finance", Order: 2, Organization: true, Public: true})
	resRow(t, st, "org-defaults", resID, "1.0.0", 0)
	putDomain(t, st, "Team Finance", "finance", "SECRET domain text")
	putDomain(t, st, "Team Finance", "payroll", "SECRET payroll domain")
	reg, err := core.New(st, resTenant, nil).WithLayerRows(ctx, resTenant)
	if err != nil {
		t.Fatalf("WithLayerRows: %v", err)
	}
	for _, caller := range []string{"anon", "carol"} {
		id := resCallers[caller]
		dom, err := reg.LoadDomain(ctx, id, "finance", core.LoadDomainOptions{})
		if err != nil {
			t.Fatalf("%s LoadDomain(finance): %v", caller, err)
		}
		if strings.Contains(dom.Description, "SECRET") {
			t.Errorf("%s: load_domain(finance) description = %q, from the layer whose ID breaks the rule", caller, dom.Description)
		}
		root, err := reg.LoadDomain(ctx, id, "", core.LoadDomainOptions{})
		if err != nil {
			t.Fatalf("%s LoadDomain(root): %v", caller, err)
		}
		for _, sub := range root.Subdomains {
			if strings.Contains(sub.Description, "SECRET") || sub.Path == "payroll" {
				t.Errorf("%s: the root lists %+v from the layer whose ID breaks the rule", caller, sub)
			}
		}
		res, err := reg.SearchDomains(ctx, id, core.SearchDomainsOptions{Query: "SECRET"})
		if err != nil {
			t.Fatalf("%s SearchDomains: %v", caller, err)
		}
		for _, d := range res.Domains {
			if strings.Contains(d.Description, "SECRET") || d.Path == "payroll" {
				t.Errorf("%s: search_domains ranked %+v from the layer whose ID breaks the rule", caller, d)
			}
		}
	}
}

// layerAuditRecorder records the audit events a registry emits.
type layerAuditRecorder struct {
	mu     gosync.Mutex
	events []core.AuditEvent
}

func (r *layerAuditRecorder) emit(_ context.Context, e core.AuditEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

func (r *layerAuditRecorder) resolved(typ string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.events {
		if e.Type == typ {
			return e.ResolvedLayers
		}
	}
	return nil
}

// Spec: §4.6 (Stored layers whose ID breaks the rule) — the caller's
// resolution order leaves out a layer whose ID breaks the rule, whether the
// registry reads it from the stored layer rows or from the layers it was
// built with, so the layer composition a read records names none.
func TestResolution_InvalidLayerLeftOutOfTheComposition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: resTenant}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	resRow(t, st, "org-defaults", resID, "1.0.0", 0)

	// The layers the registry was built with: no layer row is stored.
	boot := &layerAuditRecorder{}
	reg := core.New(st, resTenant, []layer.Layer{
		{ID: "org-defaults", Visibility: layer.Visibility{Public: true}, Precedence: 1},
		{ID: "Team Finance", Visibility: layer.Visibility{Public: true}, Precedence: 2},
	}).WithAudit(boot.emit)
	if _, err := reg.LoadArtifact(ctx, resCallers["carol"], resID, core.LoadArtifactOptions{}); err != nil {
		t.Fatalf("LoadArtifact: %v", err)
	}
	if got := strings.Join(boot.resolved("artifact.loaded"), ","); got != "org-defaults" {
		t.Errorf("composition from the built layers = %q, want org-defaults alone", got)
	}

	// The stored layer rows, in a store of their own.
	st = store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: resTenant}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	resLayer(t, st, store.LayerConfig{ID: "org-defaults", Order: 1, Public: true})
	resLayer(t, st, store.LayerConfig{ID: "Team Finance", Order: 2, Public: true})
	resRow(t, st, "org-defaults", resID, "1.0.0", 0)
	rows := &layerAuditRecorder{}
	stored, err := core.New(st, resTenant, nil).WithLayerRows(ctx, resTenant)
	if err != nil {
		t.Fatalf("WithLayerRows: %v", err)
	}
	stored = stored.WithAudit(rows.emit)
	if _, err := stored.LoadArtifact(ctx, resCallers["carol"], resID, core.LoadArtifactOptions{}); err != nil {
		t.Fatalf("LoadArtifact: %v", err)
	}
	if got := strings.Join(rows.resolved("artifact.loaded"), ","); got != "org-defaults" {
		t.Errorf("composition from the stored rows = %q, want org-defaults alone", got)
	}
}
