package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §4.7.1, §6.3.1, §7.3.1 (Write refusals for a layer the caller cannot
// see) — under the per-tenant directory, a write that names a layer the list
// read withholds and a write that names no layer answer the same 404 after
// the same group lookups, and every lookup, the placeholder evaluation of the
// missing ID included, goes to the directory of the tenant the request is
// routed to. Another tenant's directory, in which bob belongs to m-and-a, is
// never consulted, so it grants nothing.
func TestLayerWriteRefusal_HiddenAndMissingUseTheRoutedTenantsDirectory(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "hidden", SourceType: "local", LocalPath: "/tmp/x", Groups: []string{"m-and-a"}}); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	lookups := map[string]int{}
	directory := layer.DirectoryResolver(func(_ context.Context, tenant, group string) []string {
		mu.Lock()
		defer mu.Unlock()
		lookups[tenant]++
		if tenant == "other" && group == "m-and-a" {
			return []string{"bob"}
		}
		return nil
	})
	h := NewLayerEndpoint(st, "t", NewModeTracker()).
		WithIdentityResolver(func(*http.Request) (layer.Identity, error) {
			return layer.Identity{Sub: "bob", IsAuthenticated: true}, nil
		}).
		WithAdminAuth(func(*http.Request) error { return ErrAdminRequired }).
		WithGroupResolver(directory).
		Handler()
	write := func(method, path, body string) (int, string, map[string]int) {
		mu.Lock()
		clear(lookups)
		mu.Unlock()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		mu.Lock()
		defer mu.Unlock()
		seen := map[string]int{}
		for k, v := range lookups {
			seen[k] = v
		}
		return rec.Code, strings.ReplaceAll(rec.Body.String(), "hidden", "<id>"), seen
	}
	for _, rt := range []struct{ name, method, hidden, missing, body string }{
		{"unregister", http.MethodDelete, "/v1/layers?id=hidden", "/v1/layers?id=no-such", ""},
		{"update", http.MethodPut, "/v1/layers/update?id=hidden", "/v1/layers/update?id=no-such", `{"ref":"main"}`},
		{"reingest", http.MethodPost, "/v1/layers/reingest?id=hidden", "/v1/layers/reingest?id=no-such", ""},
	} {
		hc, hb, hl := write(rt.method, rt.hidden, rt.body)
		mc, mb, ml := write(rt.method, rt.missing, rt.body)
		mb = strings.ReplaceAll(mb, "no-such", "<id>")
		if hc != http.StatusNotFound || mc != http.StatusNotFound || hb != mb {
			t.Errorf("%s: hidden %d %s, missing %d %s; want one 404", rt.name, hc, hb, mc, mb)
		}
		if hl["t"] != ml["t"] || hl["t"] == 0 || len(hl) != 1 || len(ml) != 1 {
			t.Errorf("%s: lookups hidden %v, missing %v; want the same count, all against tenant t", rt.name, hl, ml)
		}
	}
}
