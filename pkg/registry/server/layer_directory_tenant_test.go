package server

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §4.7.1, §6.3.1, §7.3.1 — the layer read expands a groups: filter
// against the directory of the tenant the request is routed to. Before the
// fix the expander took no tenant, so a group of one tenant's directory
// decided another tenant's layer read.
func TestLayerEndpoint_GroupExpansionUsesRoutedTenant(t *testing.T) {
	t.Parallel()
	f := newTenantFixture(t)
	ctx := context.Background()
	if err := f.st.PutLayerConfig(ctx, store.LayerConfig{
		TenantID: "acme", ID: "fin", SourceType: "local", LocalPath: "/srv/fin", Order: 90,
		Groups: []string{"finance"},
	}); err != nil {
		t.Fatalf("PutLayerConfig: %v", err)
	}
	var mu sync.Mutex
	var asked []string
	bob := layer.Identity{Sub: "bob@acme.com", IsAuthenticated: true}
	ep := f.ep.
		WithAdminAuth(func(*http.Request) error { return ErrAdminRequired }).
		WithIdentityResolver(func(*http.Request) (layer.Identity, error) { return bob, nil }).
		WithGroupResolver(func(_ context.Context, tenant, group string) []string {
			mu.Lock()
			asked = append(asked, tenant)
			mu.Unlock()
			if tenant == bootTenant && group == "finance" {
				return []string{"bob@acme.com"}
			}
			return nil
		})
	rec := serveLayer(ep.Handler(), http.MethodGet, "/v1/layers", nil, "acme")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	var resp struct {
		Layers []struct{ ID string } `json:"layers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, l := range resp.Layers {
		if l.ID == "fin" {
			t.Errorf("acme read lists fin through a group of the %s directory", bootTenant)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) == 0 || slices.ContainsFunc(asked, func(tenant string) bool { return tenant != "acme" }) {
		t.Errorf("expander asked for tenants %v, want acme only", asked)
	}
}
