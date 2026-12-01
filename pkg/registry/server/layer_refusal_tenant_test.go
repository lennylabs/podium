package server

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §4.7.1, §6.3.1, §7.3.1 (Write refusals for a layer the caller cannot
// see) — on a multi-tenant endpoint, a write routed to acme that names a layer
// the acme list read withholds, and a write that names no acme layer, answer
// the same 404 after the same group lookups, and every lookup, the placeholder
// evaluation of the missing ID included, goes to acme's directory. The
// endpoint is bound to bootTenant, whose directory grants bob the hidden
// layer's group, so a refusal evaluated against the bound tenant rather than
// the routed one finds the layer visible and answers 403, or looks up the
// bound tenant's directory. Each write route that refuses a hidden layer is
// covered.
func TestLayerWriteRefusal_HiddenAndMissingUseTheRoutedTenantsDirectory(t *testing.T) {
	t.Parallel()
	f := newTenantFixture(t)
	ctx := context.Background()
	for _, cfg := range []store.LayerConfig{
		{TenantID: "acme", ID: "fin", SourceType: "local", LocalPath: "/srv/fin", Order: 90, Groups: []string{"finance"}},
		{TenantID: "acme", ID: "fin-gone", SourceType: "local", LocalPath: "/srv/fin-gone", Order: 95, Groups: []string{"finance"}},
	} {
		if err := f.st.PutLayerConfig(ctx, cfg); err != nil {
			t.Fatalf("PutLayerConfig %s: %v", cfg.ID, err)
		}
	}
	if err := f.st.DeleteLayerConfig(ctx, "acme", "fin-gone"); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	lookups := map[string]int{}
	bob := layer.Identity{Sub: "bob@acme.com", IsAuthenticated: true}
	h := f.ep.
		WithAdminAuth(func(*http.Request) error { return ErrAdminRequired }).
		WithIdentityResolver(func(*http.Request) (layer.Identity, error) { return bob, nil }).
		WithGroupResolver(func(_ context.Context, tenant, group string) []string {
			mu.Lock()
			defer mu.Unlock()
			lookups[tenant]++
			if tenant == bootTenant && group == "finance" {
				return []string{"bob@acme.com"}
			}
			return nil
		}).
		Handler()
	write := func(method, target string, body any, id string) (int, string, map[string]int) {
		mu.Lock()
		clear(lookups)
		mu.Unlock()
		rec := serveLayer(h, method, target, body, "acme")
		mu.Lock()
		defer mu.Unlock()
		seen := map[string]int{}
		for k, v := range lookups {
			seen[k] = v
		}
		return rec.Code, strings.ReplaceAll(rec.Body.String(), id, "<id>"), seen
	}
	for _, rt := range []struct {
		name, method string
		target       func(id string) string
		body         func(id string) any
		hidden       string
	}{
		{"unregister", http.MethodDelete, func(id string) string { return "/v1/layers?id=" + id }, nil, "fin"},
		{"update", http.MethodPut, func(id string) string { return "/v1/layers/update?id=" + id }, func(string) any { return map[string]string{"ref": "main"} }, "fin"},
		{"reingest", http.MethodPost, func(id string) string { return "/v1/layers/reingest?id=" + id }, nil, "fin"},
		{"reorder", http.MethodPost, func(string) string { return "/v1/layers/reorder" }, func(id string) any { return map[string][]string{"order": {id}} }, "fin"},
		{"restore", http.MethodPost, func(id string) string { return "/v1/layers/restore?id=" + id }, nil, "fin-gone"},
	} {
		body := func(id string) any {
			if rt.body == nil {
				return nil
			}
			return rt.body(id)
		}
		hc, hb, hl := write(rt.method, rt.target(rt.hidden), body(rt.hidden), rt.hidden)
		mc, mb, ml := write(rt.method, rt.target("no-such"), body("no-such"), "no-such")
		if hc != http.StatusNotFound || mc != http.StatusNotFound || hb != mb {
			t.Errorf("%s: hidden %d %s, missing %d %s; want one 404", rt.name, hc, hb, mc, mb)
		}
		if hl["acme"] == 0 || hl["acme"] != ml["acme"] || len(hl) != 1 || len(ml) != 1 {
			t.Errorf("%s: lookups hidden %v, missing %v; want the same count, all against acme", rt.name, hl, ml)
		}
	}
}
