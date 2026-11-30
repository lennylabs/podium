package server

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §7.3.1 (Write refusals for a layer the caller cannot see) — a write
// that names no layer costs the lookups a withheld layer with a group entry
// costs: one admin check and one group resolution, on every write route that
// names a stored layer.
func TestLayerWrites_MissingIDCostsTheLookupsOfAHiddenLayer(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []store.LayerConfig{
		{TenantID: "t", ID: "hidden", SourceType: "local", LocalPath: "/tmp/x", Groups: []string{"m-and-a"}},
		{TenantID: "t", ID: "hidden-gone", SourceType: "local", LocalPath: "/tmp/x", Groups: []string{"m-and-a"}},
	} {
		if err := st.PutLayerConfig(ctx, cfg); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.DeleteLayerConfig(ctx, "t", "hidden-gone"); err != nil {
		t.Fatal(err)
	}
	var admin, groups atomic.Int32
	e := NewLayerEndpoint(st, "t", NewModeTracker()).
		WithIdentityResolver(func(*http.Request) (layer.Identity, error) {
			return layer.Identity{Sub: "bob", IsAuthenticated: true}, nil
		}).
		WithAdminAuth(func(*http.Request) error { admin.Add(1); return ErrAdminRequired }).
		WithGroupResolver(func(string) []string { groups.Add(1); return nil })
	h := e.Handler()
	type route struct {
		name, method string
		path         func(id string) string
		body         func(id string) string
	}
	routes := []route{
		{"unregister", http.MethodDelete, func(id string) string { return "/v1/layers?id=" + id }, nil},
		{"update", http.MethodPut, func(id string) string { return "/v1/layers/update?id=" + id }, func(string) string { return `{"ref":"main"}` }},
		{"reingest", http.MethodPost, func(id string) string { return "/v1/layers/reingest?id=" + id }, nil},
		{"reorder", http.MethodPost, func(string) string { return "/v1/layers/reorder" }, func(id string) string { return `{"order":["` + id + `"]}` }},
		{"restore", http.MethodPost, func(id string) string { return "/v1/layers/restore?id=" + id }, nil},
	}
	for _, rt := range routes {
		hiddenID := "hidden"
		if rt.name == "restore" {
			hiddenID = "hidden-gone"
		}
		work := func(id string) (int, int32, int32) {
			admin.Store(0)
			groups.Store(0)
			var body *strings.Reader
			if rt.body != nil {
				body = strings.NewReader(rt.body(id))
			} else {
				body = strings.NewReader("")
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(rt.method, rt.path(id), body))
			return rec.Code, admin.Load(), groups.Load()
		}
		hs, ha, hg := work(hiddenID)
		ms, ma, mg := work("no-such")
		if hs != http.StatusNotFound || ms != http.StatusNotFound {
			t.Fatalf("%s: statuses %d and %d, want 404", rt.name, hs, ms)
		}
		if ha != ma || hg != mg || ma != 1 || mg != 1 {
			t.Errorf("%s: hidden layer cost %d admin and %d group lookups, missing ID %d and %d; want 1 and 1 for both",
				rt.name, ha, hg, ma, mg)
		}
	}
}

// failingLayerStore fails every layer read with a store error.
type failingLayerStore struct{ store.Store }

var errLayerStore = errors.New("dial tcp 10.0.0.5:5432: connection refused")

func (failingLayerStore) GetLayerConfig(context.Context, string, string) (store.LayerConfig, error) {
	return store.LayerConfig{}, errLayerStore
}

// Spec: §7.3.1 (Write refusals for a layer the caller cannot see, Inbound
// webhook refusals) — a store failure while the layer is read answers 500
// registry.unavailable on update, unregister, reingest, and the webhook route,
// and is never reported as a missing layer.
func TestLayerWrites_StoreFailureIsUnavailable(t *testing.T) {
	t.Parallel()
	mem := store.NewMemory()
	if err := mem.CreateTenant(context.Background(), store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	e := NewLayerEndpoint(failingLayerStore{mem}, "t", NewModeTracker())
	for _, c := range []struct {
		name, method, path, body string
		h                        http.Handler
	}{
		{"update", http.MethodPut, "/v1/layers/update?id=x", `{"ref":"main"}`, e.Handler()},
		{"unregister", http.MethodDelete, "/v1/layers?id=x", "", e.Handler()},
		{"reingest", http.MethodPost, "/v1/layers/reingest?id=x", "", e.Handler()},
		{"webhook", http.MethodPost, "/v1/ingest/webhook/x", "{}", e.WebhookHandler()},
	} {
		rec := httptest.NewRecorder()
		c.h.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, strings.NewReader(c.body)))
		if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), `"registry.unavailable"`) {
			t.Errorf("%s: %d %s, want 500 registry.unavailable", c.name, rec.Code, rec.Body.String())
		}
	}
}

// Spec: §7.3.1 (Inbound webhook refusals) — every delivery hashes its whole
// body under the placeholder secret exactly once, whatever the layer's
// provider and secret state, so a refusal for a missing layer, a local layer,
// a gitlab layer, an unregistered provider, a layer with no secret, and a bad
// github signature all do the same hashing work, as does an accepted delivery.
func TestWebhook_EveryDeliveryHashesTheBody(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []store.LayerConfig{
		{TenantID: "t", ID: "gh", SourceType: "git", GitProvider: "github", WebhookSecret: "gh-secret"},
		{TenantID: "t", ID: "gl", SourceType: "git", GitProvider: "gitlab", WebhookSecret: "gl-secret"},
		{TenantID: "t", ID: "unknown", SourceType: "git", GitProvider: "no-such-forge", WebhookSecret: "s"},
		{TenantID: "t", ID: "nosecret", SourceType: "git", GitProvider: "github"},
		{TenantID: "t", ID: "loc", SourceType: "local", LocalPath: "/tmp/x"},
	} {
		if err := st.PutLayerConfig(ctx, cfg); err != nil {
			t.Fatal(err)
		}
	}
	e := NewLayerEndpoint(st, "t", NewModeTracker())
	var hashed atomic.Int32
	var hashedBytes atomic.Int64
	inner := e.webhookMAC
	e.webhookMAC = func(body []byte) {
		hashed.Add(1)
		hashedBytes.Add(int64(len(body)))
		inner(body)
	}
	h := e.WebhookHandler()
	body := bytes.Repeat([]byte("a"), 4096)
	for _, id := range []string{"no-such", "loc", "gh", "gl", "unknown", "nosecret"} {
		hashed.Store(0)
		hashedBytes.Store(0)
		req := httptest.NewRequest(http.MethodPost, "/v1/ingest/webhook/"+id, bytes.NewReader(body))
		req.Header.Set("X-Hub-Signature-256", "sha256="+strings.Repeat("0", 64))
		req.Header.Set("X-Gitlab-Token", "wrong")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", id, rec.Code)
		}
		if hashed.Load() != 1 || hashedBytes.Load() != int64(len(body)) {
			t.Errorf("%s: placeholder hash ran %d times over %d bytes, want once over %d", id, hashed.Load(), hashedBytes.Load(), len(body))
		}
	}
}
