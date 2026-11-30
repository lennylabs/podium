package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §4.6 + PODIUM_DEFAULT_LAYER_VISIBILITY — when an admin-
// defined layer arrives at register time without explicit
// visibility, the configured default takes effect.
func TestLayerRegister_DefaultVisibilityPublic(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	if err := st.CreateTenant(context.Background(), store.Tenant{ID: "t"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	endpoint := server.NewLayerEndpoint(st, "t", server.NewModeTracker()).
		WithDefaultVisibility("public")
	ts := httptest.NewServer(endpoint.Handler())
	t.Cleanup(ts.Close)

	body, _ := json.Marshal(map[string]any{
		"id":          "team-shared",
		"source_type": "local",
		"local_path":  "/tmp/x",
	})
	resp, err := http.Post(ts.URL+"/v1/layers", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		buf, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d: %s", resp.StatusCode, buf)
	}
	cfg, err := st.GetLayerConfig(context.Background(), "t", "team-shared")
	if err != nil {
		t.Fatalf("GetLayerConfig: %v", err)
	}
	if !cfg.Public {
		t.Errorf("Public = false, want true (default visibility = public)")
	}
}

// Spec: §4.6 — when an admin-defined layer carries explicit
// visibility, the default does not override it.
func TestLayerRegister_ExplicitVisibilityWins(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	_ = st.CreateTenant(context.Background(), store.Tenant{ID: "t"})
	endpoint := server.NewLayerEndpoint(st, "t", server.NewModeTracker()).
		WithDefaultVisibility("public")
	ts := httptest.NewServer(endpoint.Handler())
	t.Cleanup(ts.Close)

	body, _ := json.Marshal(map[string]any{
		"id":           "team-shared",
		"source_type":  "local",
		"local_path":   "/tmp/x",
		"organization": true,
	})
	resp, err := http.Post(ts.URL+"/v1/layers", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status = %d, want 201", resp.StatusCode)
	}
	cfg, _ := st.GetLayerConfig(context.Background(), "t", "team-shared")
	if cfg.Public {
		t.Errorf("Public = true; explicit organization should win over default")
	}
	if !cfg.Organization {
		t.Errorf("Organization = false; explicit value lost")
	}
}

// Spec: §13.12, §4.6 — users is not a PODIUM_DEFAULT_LAYER_VISIBILITY value,
// so the register path stamps no registrant entry for it and the admin-defined
// layer stays private. An entry stamped from the registrant's subject would be
// matched by email as well, so a caller whose email equals that subject would
// list the layer.
func TestLayerRegister_DefaultVisibilityUsersStampsNoEntry(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	_ = st.CreateTenant(context.Background(), store.Tenant{ID: "t"})
	who := map[string]layer.Identity{
		"admin":    {Sub: "bob", Email: "bob@acme.com", IsAuthenticated: true},
		"impostor": {Sub: "u-999", Email: "bob", IsAuthenticated: true},
	}
	endpoint := server.NewLayerEndpoint(st, "t", server.NewModeTracker()).
		WithDefaultVisibility("users").
		WithIdentityResolver(func(r *http.Request) (layer.Identity, error) { return who[r.Header.Get("X-Who")], nil }).
		WithAdminAuth(func(r *http.Request) error {
			if r.Header.Get("X-Who") == "admin" {
				return nil
			}
			return errors.New("not an admin")
		})
	ts := httptest.NewServer(endpoint.Handler())
	t.Cleanup(ts.Close)

	if code, body := doAs(t, http.MethodPost, ts.URL+"/v1/layers", "admin", map[string]any{
		"id": "team-shared", "source_type": "local", "local_path": "/tmp/x",
	}); code != http.StatusCreated {
		t.Fatalf("register status = %d, want 201: %s", code, body)
	}
	cfg, _ := st.GetLayerConfig(context.Background(), "t", "team-shared")
	if cfg.Public || cfg.Organization || len(cfg.Users) != 0 || len(cfg.Groups) != 0 {
		t.Errorf("layer = %+v, want no visibility filters (private)", cfg)
	}
	_, body := doAs(t, http.MethodGet, ts.URL+"/v1/layers", "impostor", nil)
	var list struct {
		Layers []struct {
			ID string `json:"id"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode /v1/layers: %v: %s", err, body)
	}
	if len(list.Layers) != 0 {
		t.Errorf("a caller whose email equals the registrant's subject lists %v, want none", list.Layers)
	}
}

// doAs sends method to url as the caller the X-Who header names, with body
// encoded as JSON when it is not nil, and returns the status and the body.
func doAs(t *testing.T, method, url, who string, body any) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, url, rd)
	req.Header.Set("X-Who", who)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}
