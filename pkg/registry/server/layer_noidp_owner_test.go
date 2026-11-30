package server_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
)

// Spec: §7.3.1 (User-defined layers), §4.6 — a registry with no identity
// provider verifies no caller, so a user-defined registration stores the
// owner the request names as the owner and the users entry. Once an identity
// provider is configured, that entry matches a caller's subject alone: an
// owner stored as an email no longer admits the account whose email it is
// and whose subject is opaque, and it admits a caller whose subject equals it.
func TestLayerRegister_NoIdentityProviderStoresRequestOwner(t *testing.T) {
	t.Parallel()
	base, st, cleanup := newLayerHarness(t)
	defer cleanup()
	resp, body := mustPost(t, base, "/v1/layers", map[string]any{
		"id": "alice-personal", "source_type": "git", "repo": "https://example.com/r.git", "ref": "main",
		"user_defined": true, "owner": "alice@acme.com",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register status = %d, want 201: %s", resp.StatusCode, body)
	}
	cfg, err := st.GetLayerConfig(context.Background(), "t", "alice-personal")
	if err != nil {
		t.Fatalf("GetLayerConfig: %v", err)
	}
	if cfg.Owner != "alice@acme.com" || len(cfg.Users) != 1 || cfg.Users[0] != "alice@acme.com" {
		t.Fatalf("stored owner %q users %v, want the request's owner in both", cfg.Owner, cfg.Users)
	}
	l := layer.Layer{ID: cfg.ID, Visibility: core.VisibilityOf(cfg), UserDefined: cfg.UserDefined}
	if layer.Visible(l, layer.Identity{Sub: "00u1opaque", Email: "alice@acme.com", IsAuthenticated: true}) {
		t.Errorf("an opaque-subject caller whose email equals the stored owner sees the layer")
	}
	if !layer.Visible(l, layer.Identity{Sub: "alice@acme.com", IsAuthenticated: true}) {
		t.Errorf("a caller whose subject equals the stored owner does not see the layer")
	}
}
