package serverboot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/identity"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
)

// storedLayerServers stands up the meta-tool server and the layer endpoint of
// one oidc-jwt single-tenant registry whose layers are the given stored
// configs, each holding one artifact "<layer>/doc". No caller is an admin.
func storedLayerServers(t *testing.T, idp *jwksIdP, cfgs ...store.LayerConfig) (meta, layers *httptest.Server) {
	t.Helper()
	const tenant = "t"
	st := store.NewMemory()
	if err := st.CreateTenant(t.Context(), store.Tenant{ID: tenant, Name: tenant}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	for i, c := range cfgs {
		c.TenantID, c.SourceType, c.LocalPath, c.Order = tenant, "local", "/x", i+1
		if err := st.PutLayerConfig(t.Context(), c); err != nil {
			t.Fatalf("PutLayerConfig(%s): %v", c.ID, err)
		}
		if err := st.PutManifest(t.Context(), storetest.Seal(t, store.ManifestRecord{
			TenantID: tenant, ArtifactID: c.ID + "/doc", Version: "1.0.0", Type: "agent",
			Description: c.ID, Layer: c.ID, IngestedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		}, nil, nil)); err != nil {
			t.Fatalf("PutManifest(%s): %v", c.ID, err)
		}
	}
	reg, err := core.New(st, tenant, nil).WithLayerRows(t.Context(), tenant)
	if err != nil {
		t.Fatalf("WithLayerRows: %v", err)
	}
	verify := oidcJWTVerifier(identity.NewOIDCVerifier(idp.issuer(), gwAudiences, 0), "", nil, false)
	meta = httptest.NewServer(server.New(reg, server.WithIdentityVerifier(verify)).Handler())
	t.Cleanup(meta.Close)
	endpoint := server.NewLayerEndpoint(st, tenant, server.NewModeTracker()).
		WithIdentityResolver(verify).
		WithAdminAuth(func(*http.Request) error { return core.ErrForbidden })
	layers = httptest.NewServer(endpoint.Handler())
	t.Cleanup(layers.Close)
	return meta, layers
}

// listedLayerIDs returns the layer IDs GET /v1/layers reports to the caller.
func listedLayerIDs(t *testing.T, base string, headers map[string]string) []string {
	t.Helper()
	code, body := gwGet(t, base+"/v1/layers", headers)
	if code != http.StatusOK {
		t.Fatalf("GET /v1/layers = %d: %s", code, body)
	}
	var resp struct {
		Layers []struct {
			ID string `json:"id"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode /v1/layers: %v: %s", err, body)
	}
	ids := make([]string, 0, len(resp.Layers))
	for _, l := range resp.Layers {
		ids = append(ids, l.ID)
	}
	return ids
}

// subjectEmailToken signs an oidc-jwt access token carrying sub and a verified
// email. The email is marked verified because the registry records only a
// verified email (§4.6), and the admin-defined case below matches on it.
func subjectEmailToken(t *testing.T, idp *jwksIdP, sub, email string) map[string]string {
	t.Helper()
	c := gwClaims(idp.issuer(), sub, nil)
	c["email"] = email
	c["email_verified"] = true
	return bearer(idp.sign(t, c))
}

// Spec: §4.6, §7.3.1 — a user-defined layer's implicit `users: [<registrant>]`
// entry matches a verified caller's subject alone. A caller whose email claim
// equals the registrant's subject reads neither the layer's artifacts nor its
// entry on the layer list, while the registrant reads both. An admin-defined
// layer's users entry still matches the email.
func TestPersonalLayer_MatchesRegistrantSubjectOnly(t *testing.T) {
	t.Parallel()
	idp := newJWKSIdP(t)
	meta, layers := storedLayerServers(t, idp,
		store.LayerConfig{ID: "bob-personal", UserDefined: true, Owner: "bob", Users: []string{"bob"}},
		store.LayerConfig{ID: "bob-admin", Users: []string{"bob"}},
	)
	impostor := subjectEmailToken(t, idp, "u-999", "bob")
	if code, body := loadArtifact(t, meta.URL, "bob-personal/doc", impostor); code != http.StatusNotFound {
		t.Errorf("email=bob loads bob's personal layer: %d, want 404: %s", code, body)
	}
	if got := listedLayerIDs(t, layers.URL, impostor); len(got) != 1 || got[0] != "bob-admin" {
		t.Errorf("email=bob lists %v, want only the admin-defined layer [bob-admin]", got)
	}
	if code, _ := loadArtifact(t, meta.URL, "bob-admin/doc", impostor); code != http.StatusOK {
		t.Errorf("email=bob loads the admin-defined users:[bob] layer: %d, want 200", code)
	}
	owner := subjectEmailToken(t, idp, "bob", "bob@acme.com")
	if code, body := loadArtifact(t, meta.URL, "bob-personal/doc", owner); code != http.StatusOK {
		t.Errorf("the registrant loads its own layer: %d, want 200: %s", code, body)
	}
	if got := listedLayerIDs(t, layers.URL, owner); len(got) != 2 {
		t.Errorf("the registrant lists %v, want both layers", got)
	}
}
