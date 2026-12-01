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
// update of a member the start rewrites, a registration under its ID that
// changes one, a reorder that moves it, and an unregister are refused with
// registry.invalid_argument and change nothing. A restatement, a
// registration that restates the declared members and keeps the declared
// order, a webhook-secret rotation, and a reorder that leaves the declared
// position are admitted, and a layer that is not declared is unaffected.
//
// Spec: §7.3.1 (Declared layers)
func TestLayerWrite_DeclaredLayerVisibilityAndUnregisterRefused(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"org-defaults", "registered", "other"} {
		if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: id, SourceType: "git",
			Repo: "https://example.invalid/acme/" + id + ".git", Ref: "main", Organization: true, Order: i + 1, Declared: id == "org-defaults"}); err != nil {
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
	update := "/v1/layers/update?id=org-defaults"
	call("narrow", http.MethodPost, update, map[string]any{"organization": false, "groups": []string{"sec"}})
	call("restate", http.MethodPost, update, map[string]any{"organization": true, "ref": "main"})
	call("ref", http.MethodPost, update, map[string]any{"ref": "dev"})
	call("root", http.MethodPost, update, map[string]any{"root": "skills"})
	call("local_path", http.MethodPost, update, map[string]any{"local_path": "/srv/other"})
	call("owner", http.MethodPost, update, map[string]any{"owner": "bob"})
	call("git_provider", http.MethodPost, update, map[string]any{"git_provider": "gitlab"})
	call("force_push_policy", http.MethodPost, update, map[string]any{"force_push_policy": "strict"})
	call("repo_token", http.MethodPost, update, map[string]any{"repo_token": "tok"})
	call("rotate", http.MethodPost, update, map[string]any{"rotate_webhook_secret": true})
	declaredBody := map[string]any{"id": "org-defaults", "source_type": "git",
		"repo": "https://example.invalid/acme/org-defaults.git", "ref": "main", "organization": true}
	call("register-restated", http.MethodPost, "/v1/layers", declaredBody)
	changed := map[string]any{}
	for k, v := range declaredBody {
		changed[k] = v
	}
	changed["ref"] = "dev"
	call("register-ref", http.MethodPost, "/v1/layers", changed)
	changed["ref"], changed["groups"] = "main", []string{"sec"}
	call("register-visibility", http.MethodPost, "/v1/layers", changed)
	call("reorder-moves", http.MethodPost, "/v1/layers/reorder", map[string]any{"order": []string{"registered", "org-defaults"}})
	call("reorder-keeps", http.MethodPost, "/v1/layers/reorder", map[string]any{"order": []string{"other", "registered"}})
	call("unregister", http.MethodDelete, "/v1/layers?id=org-defaults", nil)
	call("other-narrow", http.MethodPost, "/v1/layers/update?id=registered", map[string]any{"organization": false, "groups": []string{"sec"}})
	call("other-unregister", http.MethodDelete, "/v1/layers?id=registered", nil)
	cfg, err := st.GetLayerConfig(ctx, "t", "org-defaults")
	got = append(got, fmt.Sprintf("declared ref=%s root=%q owner=%q organization=%v groups=%v order=%d live=%v marker=%v",
		cfg.Ref, cfg.Root, cfg.Owner, cfg.Organization, cfg.Groups, cfg.Order, err == nil, cfg.Declared))
	_, err = st.GetLayerConfig(ctx, "t", "registered")
	got = append(got, fmt.Sprintf("registered unregistered=%v", errors.Is(err, store.ErrNotFound)))
	want := strings.Join([]string{
		"narrow=400 registry.invalid_argument yaml=true",
		"restate=200  yaml=false",
		"ref=400 registry.invalid_argument yaml=true",
		"root=400 registry.invalid_argument yaml=true",
		"local_path=400 registry.invalid_argument yaml=true",
		"owner=400 registry.invalid_argument yaml=true",
		"git_provider=400 registry.invalid_argument yaml=true",
		"force_push_policy=400 registry.invalid_argument yaml=true",
		"repo_token=400 registry.invalid_argument yaml=true",
		"rotate=200  yaml=false",
		"register-restated=201  yaml=false",
		"register-ref=400 registry.invalid_argument yaml=true",
		"register-visibility=400 registry.invalid_argument yaml=true",
		"reorder-moves=400 registry.invalid_argument yaml=true",
		"reorder-keeps=200  yaml=false",
		"unregister=400 registry.invalid_argument yaml=true",
		"other-narrow=200  yaml=false",
		"other-unregister=200  yaml=false",
		`declared ref=main root="" owner="" organization=true groups=[] order=1 live=true marker=true`,
		"registered unregistered=true",
	}, "\n")
	if s := strings.Join(got, "\n"); s != want {
		t.Errorf("writes on a declared layer:\n%s\nwant:\n%s", s, want)
	}
}
