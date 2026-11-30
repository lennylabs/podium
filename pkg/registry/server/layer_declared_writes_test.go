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

// TestLayerWrite_DeclaredLayerVisibilityAndUnregisterRefused pins the writes
// on a layer declared in registry.yaml that the next start would undo: an
// update that changes its visibility, a registration under its ID with
// another visibility, and an unregister are refused with
// registry.invalid_argument and change nothing, while a restatement and an
// update of another member are admitted, and a layer that is not declared is
// unaffected.
//
// Spec: §7.3.1 (Declared layers)
func TestLayerWrite_DeclaredLayerVisibilityAndUnregisterRefused(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"org-defaults", "registered"} {
		if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: id, SourceType: "git",
			Repo: "https://example.invalid/acme/" + id + ".git", Ref: "main", Organization: true}); err != nil {
			t.Fatal(err)
		}
	}
	e := server.NewLayerEndpoint(st, "t", server.NewModeTracker()).
		WithIdentityResolver(func(*http.Request) (layer.Identity, error) {
			return layer.Identity{Sub: "root", IsAuthenticated: true}, nil
		}).
		WithAdminAuth(func(*http.Request) error { return nil }).
		WithDeclaredLayers(func(tenantID, id string) bool { return tenantID == "t" && id == "org-defaults" })
	ts := httptest.NewServer(e.Handler())
	t.Cleanup(ts.Close)

	var got []string
	call := func(what, method, path string, body any) {
		code, resp := lifecycleCall(t, method, ts.URL+path, "root", true, body)
		var env struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(resp, &env)
		got = append(got, fmt.Sprintf("%s=%d %s yaml=%v", what, code, env.Code, strings.Contains(env.Message, "registry.yaml")))
	}
	call("narrow", http.MethodPost, "/v1/layers/update?id=org-defaults", map[string]any{"organization": false, "groups": []string{"sec"}})
	call("restate", http.MethodPost, "/v1/layers/update?id=org-defaults", map[string]any{"organization": true})
	call("ref", http.MethodPost, "/v1/layers/update?id=org-defaults", map[string]any{"ref": "dev"})
	call("register", http.MethodPost, "/v1/layers", map[string]any{
		"id": "org-defaults", "source_type": "git", "repo": "https://example.invalid/acme/org-defaults.git", "ref": "main",
		"groups": []string{"sec"},
	})
	call("unregister", http.MethodDelete, "/v1/layers?id=org-defaults", nil)
	call("other-narrow", http.MethodPost, "/v1/layers/update?id=registered", map[string]any{"organization": false, "groups": []string{"sec"}})
	call("other-unregister", http.MethodDelete, "/v1/layers?id=registered", nil)
	cfg, err := st.GetLayerConfig(ctx, "t", "org-defaults")
	got = append(got, fmt.Sprintf("declared organization=%v groups=%v live=%v", cfg.Organization, cfg.Groups, err == nil))
	_, err = st.GetLayerConfig(ctx, "t", "registered")
	got = append(got, fmt.Sprintf("registered unregistered=%v", errors.Is(err, store.ErrNotFound)))
	want := strings.Join([]string{
		"narrow=400 registry.invalid_argument yaml=true",
		"restate=200  yaml=false",
		"ref=200  yaml=false",
		"register=400 registry.invalid_argument yaml=true",
		"unregister=400 registry.invalid_argument yaml=true",
		"other-narrow=200  yaml=false",
		"other-unregister=200  yaml=false",
		"declared organization=true groups=[] live=true",
		"registered unregistered=true",
	}, "\n")
	if s := strings.Join(got, "\n"); s != want {
		t.Errorf("writes on a declared layer:\n%s\nwant:\n%s", s, want)
	}
}
