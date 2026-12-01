package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
)

// TestLayerWrite_ReorderWithManyDeclaredLayers seeds eleven declared layers
// with the orders 1..11 an earlier release wrote, the tenth visible to group
// hr alone. alice's reorder of her own two layers names no declared layer and
// applies. An admin's reorder that names a declared layer at another order is
// refused, and the message names that layer and no layer the request did not
// name. An admin's reorder that writes a declared layer the order it stores
// applies.
//
// Spec: §7.3.1 (Declared layers)
func TestLayerWrite_ReorderWithManyDeclaredLayers(t *testing.T) {
	ctx := context.Background()
	for name, st := range lifecycleStores(t) {
		t.Run(name, func(t *testing.T) {
			declared := map[string]bool{}
			for i := 1; i <= 11; i++ {
				cfg := store.LayerConfig{TenantID: "t", ID: fmt.Sprintf("org-%02d", i), SourceType: "local", LocalPath: "/x", Order: i, Organization: true, Declared: true}
				if i == 10 {
					cfg.ID, cfg.Organization, cfg.Groups = "hr-restricted", false, []string{"hr"}
				}
				declared[cfg.ID] = true
				if err := st.PutLayerConfig(ctx, cfg); err != nil {
					t.Fatal(err)
				}
			}
			e := server.NewLayerEndpoint(st, "t", server.NewModeTracker()).
				WithIdentityResolver(func(r *http.Request) (layer.Identity, error) {
					sub := r.Header.Get("X-Sub")
					return layer.Identity{Sub: sub, IsAuthenticated: sub != ""}, nil
				}).
				WithAdminAuth(func(r *http.Request) error {
					if r.Header.Get("X-Admin") == "1" {
						return nil
					}
					return errors.New("not an admin")
				}).
				WithDeclaredLayers(func(tenantID, id string) bool { return tenantID == "t" && declared[id] })
			ts := httptest.NewServer(e.Handler())
			t.Cleanup(ts.Close)
			registerGitLayer(t, ts.URL, "alice", "a1")
			registerGitLayer(t, ts.URL, "alice", "a2")
			var got []string
			reorder := func(what, sub string, admin bool, order ...string) {
				code, body := lifecycleCall(t, http.MethodPost, ts.URL+"/v1/layers/reorder", sub, admin, map[string]any{"order": order})
				var env struct {
					Message string `json:"message"`
				}
				_ = json.Unmarshal(body, &env)
				got = append(got, fmt.Sprintf("%s=%d hr-restricted-named=%v", what, code, strings.Contains(env.Message, "hr-restricted")))
			}
			reorder("alice-own", "alice", false, "a2", "a1")
			reorder("admin-moves-declared", "root", true, "a1", "org-03")
			// A start rewrites org-01 on the reorder's scale, order 10, which a
			// reorder naming it first writes again.
			if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "org-01", SourceType: "local", LocalPath: "/x", Order: store.LayerOrderStep, Organization: true, Declared: true}); err != nil {
				t.Fatal(err)
			}
			reorder("admin-declared-at-its-order", "root", true, "org-01", "a1")
			if s, want := strings.Join(got, "\n"), strings.Join([]string{
				"alice-own=200 hr-restricted-named=false",
				"admin-moves-declared=400 hr-restricted-named=false",
				"admin-declared-at-its-order=200 hr-restricted-named=false",
			}, "\n"); s != want {
				t.Errorf("reorders on a tenant with eleven declared layers:\n%s\nwant:\n%s", s, want)
			}
		})
	}
}
