package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
)

// quotaUsageFixture serves /v1/quota over a memory store whose one public
// layer holds finance/x (20 bytes) and eng/secret (10000 bytes), with carol
// granted admin, for the caller id.
func quotaUsageFixture(t *testing.T, st store.Store, id layer.Identity) *httptest.Server {
	t.Helper()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "default"}); err != nil {
		t.Fatal(err)
	}
	if err := st.GrantAdmin(ctx, store.AdminGrant{UserID: "carol", OrgID: "default"}); err != nil {
		t.Fatal(err)
	}
	for id, n := range map[string]int{"finance/x": 10, "eng/secret": 5000} {
		body := []byte(strings.Repeat("b", n))
		if err := st.PutManifest(ctx, store.ManifestRecord{
			TenantID: "default", ArtifactID: id, Version: "1.0.0", ContentHash: "sha256:" + id,
			Type: "agent", Layer: "L", Frontmatter: body, Body: body,
		}); err != nil {
			t.Fatal(err)
		}
	}
	srv := server.New(core.New(st, "default", []layer.Layer{{ID: "L", Visibility: layer.Visibility{Public: true}}}),
		server.WithIdentityResolver(func(*http.Request) layer.Identity { return id }))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func readQuota(t *testing.T, ts *httptest.Server) (int, map[string]any) {
	t.Helper()
	resp, err := http.Get(ts.URL + "/v1/quota")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, out
}

// Spec: §4.7.8, §6.3.1 — a tenant admin reads the tenant's storage usage only
// with a token that carries no read scope. An admin token narrowed to
// finance/* reads the usage of its own view, which applies the scope.
func TestQuota_ScopedAdminTokenReadsItsOwnView(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		scopes    []string
		wantScope string
		wantBytes float64
	}{
		{"unscoped admin", nil, "tenant", 10020},
		{"scoped admin", []string{"podium:read:finance/*"}, "visible", 20},
	} {
		ts := quotaUsageFixture(t, store.NewMemory(), layer.Identity{Sub: "carol", IsAuthenticated: true, Scopes: c.scopes})
		status, body := readQuota(t, ts)
		usage, _ := body["usage"].(map[string]any)
		if status != http.StatusOK || usage["scope"] != c.wantScope || usage["storage_bytes"] != c.wantBytes {
			t.Errorf("%s: %d usage = %v, want scope %s and %v bytes", c.name, status, usage, c.wantScope, c.wantBytes)
		}
	}
}

// errManifestList is the store failure quotaFailStore injects.
var errManifestList = errors.New("dial tcp 10.0.0.5:5432: connection refused")

// quotaFailStore fails the manifest list.
type quotaFailStore struct{ store.Store }

func (quotaFailStore) ListManifests(context.Context, string) ([]store.ManifestRecord, error) {
	return nil, errManifestList
}

// Spec: §4.7.8 — a quota read whose usage cannot be read answers 503
// registry.unavailable with no detail of the failing store, for the
// visible-view read and for the tenant-wide read alike.
func TestQuota_FailedUsageReadIsUnavailable(t *testing.T) {
	t.Parallel()
	for name, id := range map[string]layer.Identity{
		"anonymous": {IsPublic: true},
		"admin":     {Sub: "carol", IsAuthenticated: true},
	} {
		st := quotaFailStore{store.NewMemory()}
		ts := quotaUsageFixture(t, st.Store, id)
		srv := server.New(core.New(st, "default", []layer.Layer{{ID: "L", Visibility: layer.Visibility{Public: true}}}),
			server.WithIdentityResolver(func(*http.Request) layer.Identity { return id }))
		ts.Config.Handler = srv.Handler()
		status, body := readQuota(t, ts)
		msg, _ := body["message"].(string)
		if status != http.StatusServiceUnavailable || body["code"] != "registry.unavailable" || strings.Contains(msg, "10.0.0.5") {
			t.Errorf("%s: %d %v, want 503 registry.unavailable without the store error", name, status, body)
		}
	}
}

// Spec: §4.7.8 — a quota read for a tenant the store does not hold answers
// 404 registry.not_found.
func TestQuota_UnknownTenantIsNotFound(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	srv := server.New(core.New(st, "absent", nil),
		server.WithIdentityResolver(func(*http.Request) layer.Identity { return layer.Identity{IsPublic: true} }))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	status, body := readQuota(t, ts)
	if status != http.StatusNotFound || body["code"] != "registry.not_found" {
		t.Errorf("unknown tenant: %d %v, want 404 registry.not_found", status, body)
	}
}
