package serverboot

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/identity"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
)

// scimTenantDo sends one SCIM request with the given bearer token and returns
// the status and the decoded body.
func scimTenantDo(t *testing.T, base, method, path, token string, body any) (int, map[string]any) {
	t.Helper()
	var raw []byte
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			t.Fatalf("marshal: %v", err)
		}
	}
	req, err := http.NewRequest(method, base+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/scim+json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// scimTenantServer builds a multi-tenant registry wired as Run wires it: the
// tenant router, the SCIM handler buildSCIMHandler returns for tokens, and
// the directory expander scimDirectoryResolver returns. Tenants acme and
// globex are provisioned; globex holds a layer whose groups: filter names
// finance and an artifact in it.
func scimTenantServer(t *testing.T, idp *jwksIdP, tokens string) (*httptest.Server, scim.Store) {
	t.Helper()
	st := store.NewMemory()
	for _, name := range []string{"acme", "globex"} {
		if err := st.CreateTenant(t.Context(), store.Tenant{ID: orgIDForName(name), Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	globex := orgIDForName("globex")
	if err := st.PutLayerConfig(t.Context(), store.LayerConfig{
		TenantID: globex, ID: "fin", SourceType: "local", LocalPath: "/x", Order: 1,
		Groups: []string{"finance"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutManifest(t.Context(), storetest.Seal(t, store.ManifestRecord{
		TenantID: globex, ArtifactID: "globex/payroll", Version: "1.0.0",
		Frontmatter: []byte("globex/payroll"), Type: "agent", Description: "payroll", Layer: "fin",
		IngestedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}, nil, nil)); err != nil {
		t.Fatal(err)
	}
	dir := scim.NewMemory()
	h, err := buildSCIMHandler(t.Context(), dir, tokens, true, orgIDForName(defaultOrgName), tenantResolver(st), 0)
	if err != nil || h == nil {
		t.Fatalf("buildSCIMHandler = %v, %v", h, err)
	}
	reg, err := core.New(st, multiTenantUnrouted, nil).WithLayerRows(t.Context(), globex)
	if err != nil {
		t.Fatal(err)
	}
	reg = reg.WithGroupResolver(scimDirectoryResolver(dir))
	verifier := identity.NewOIDCVerifier(idp.issuer(), gwAudiences, 0)
	srv := server.New(reg,
		server.WithIdentityVerifier(oidcJWTVerifier(verifier, "", nil, false)),
		server.WithTenantRouter(tenantResolver(st), true),
		server.WithSCIM(h),
	)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, dir
}

// Spec: §4.7.1, §6.3.1 — on a multi-tenant registry each SCIM token acts on
// its own tenant's directory, and a layer's groups: filter expands against
// the directory of the tenant the request routes to. Before the fix the
// directory was registry-wide and any listed token authorized every request:
// a token issued to acme's identity provider listed globex's users, and a
// finance group it pushed granted a globex caller globex's finance layer.
func TestSCIMDirectory_TenantBoundOnMultiTenantRegistry(t *testing.T) {
	t.Parallel()
	idp := newJWKSIdP(t)
	ts, dir := scimTenantServer(t, idp, "acme=acme-idp-scim-token, globex=globex-idp-scim-token, initech=initech-idp-scim-token")

	code, carol := scimTenantDo(t, ts.URL, http.MethodPost, "/scim/v2/Users", "globex-idp-scim-token",
		map[string]any{"userName": "carol@globex.com", "active": true})
	if code != http.StatusCreated {
		t.Fatalf("globex create carol: %d", code)
	}
	carolID := carol["id"].(string)

	// acme's token sees none of globex's directory.
	if code, body := scimTenantDo(t, ts.URL, http.MethodGet, "/scim/v2/Users", "acme-idp-scim-token", nil); code != http.StatusOK || body["totalResults"] != float64(0) {
		t.Errorf("acme list users = %d %v, want 200 with no users", code, body)
	}
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodPatch} {
		body := map[string]any{"userName": "carol@globex.com", "active": false}
		if method == http.MethodPatch {
			body = map[string]any{"Operations": []map[string]any{{"op": "replace", "path": "active", "value": false}}}
		}
		if code, _ := scimTenantDo(t, ts.URL, method, "/scim/v2/Users/"+carolID, "acme-idp-scim-token", body); code != http.StatusNotFound {
			t.Errorf("acme %s on globex's user = %d, want 404", method, code)
		}
	}
	if code, _ := scimTenantDo(t, ts.URL, http.MethodDelete, "/scim/v2/Users/"+carolID, "acme-idp-scim-token", nil); code != http.StatusNoContent {
		t.Errorf("acme DELETE of globex's user = %d, want 204 (no-op)", code)
	}
	if u, err := dir.GetUser(t.Context(), orgIDForName("globex"), carolID); err != nil || !u.Active {
		t.Fatalf("globex's carol after acme's requests = %+v, %v; want unchanged and active", u, err)
	}

	// acme's token pushes mallory into a finance group of acme's directory.
	_, mallory := scimTenantDo(t, ts.URL, http.MethodPost, "/scim/v2/Users", "acme-idp-scim-token",
		map[string]any{"userName": "mallory@globex.com", "active": true})
	code, _ = scimTenantDo(t, ts.URL, http.MethodPost, "/scim/v2/Groups", "acme-idp-scim-token",
		map[string]any{"displayName": "finance", "members": []map[string]string{{"value": mallory["id"].(string)}}})
	if code != http.StatusCreated {
		t.Fatalf("acme create finance: %d", code)
	}
	malloryCaller := bearer(orgToken(t, idp, "mallory@globex.com", "globex"))
	if code, _ := loadArtifact(t, ts.URL, "globex/payroll", malloryCaller); code != http.StatusNotFound {
		t.Errorf("globex caller in acme's finance group loads globex/payroll = %d, want 404", code)
	}

	// globex's own finance group is a separate name space, and it grants.
	_, gm := scimTenantDo(t, ts.URL, http.MethodPost, "/scim/v2/Users", "globex-idp-scim-token",
		map[string]any{"userName": "mallory@globex.com", "active": true})
	code, _ = scimTenantDo(t, ts.URL, http.MethodPost, "/scim/v2/Groups", "globex-idp-scim-token",
		map[string]any{"displayName": "finance", "members": []map[string]string{{"value": gm["id"].(string)}}})
	if code != http.StatusCreated {
		t.Fatalf("globex create finance after acme's: %d, want 201", code)
	}
	if code, _ := loadArtifact(t, ts.URL, "globex/payroll", malloryCaller); code != http.StatusOK {
		t.Errorf("globex caller in globex's finance group loads globex/payroll = %d, want 200", code)
	}
	// The same subject routed to acme does not reach globex's layer.
	if code, _ := loadArtifact(t, ts.URL, "globex/payroll", bearer(orgToken(t, idp, "mallory@globex.com", "acme"))); code != http.StatusNotFound {
		t.Errorf("acme-routed caller loads globex/payroll = %d, want 404", code)
	}

	// A token bound to an organization that names no tenant acts on none.
	if code, _ := scimTenantDo(t, ts.URL, http.MethodGet, "/scim/v2/Users", "initech-idp-scim-token", nil); code != http.StatusUnauthorized {
		t.Errorf("token of an unprovisioned org = %d, want 401", code)
	}
	if code, _ := scimTenantDo(t, ts.URL, http.MethodGet, "/scim/v2/Users", "unlisted", nil); code != http.StatusUnauthorized {
		t.Errorf("unlisted token = %d, want 401", code)
	}
}

// Spec: §6.3.1, §13.12 — PODIUM_SCIM_TOKENS is a list of tokens bound to the
// sole tenant on a single-tenant registry, and of <org>=<token> entries on a
// multi-tenant registry, where an entry that binds no tenant, and one token
// listed for two organizations, refuse the start with
// config.invalid_scim_tokens without repeating the token.
func TestParseSCIMTokens(t *testing.T) {
	t.Parallel()
	got, err := parseSCIMTokens(" tok1, tok=2 , ,tok1", false, "sole")
	if err != nil {
		t.Fatalf("single-tenant: %v", err)
	}
	if len(got) != 2 || got["tok1"] != "sole" || got["tok=2"] != "sole" {
		t.Errorf("single-tenant tokens = %v, want tok1 and tok=2 bound to sole", got)
	}
	got, err = parseSCIMTokens("acme = acme-scim-token-a==, globex=globex-scim-token-g, acme=acme-scim-token-a==", true, "sole")
	if err != nil {
		t.Fatalf("multi-tenant: %v", err)
	}
	if len(got) != 2 || got["acme-scim-token-a=="] != "acme" || got["globex-scim-token-g"] != "globex" {
		t.Errorf("multi-tenant tokens = %v", got)
	}
	// Spec: §6.3.1 — a token shorter than 16 characters refuses the start,
	// which catches a single-tenant base64 token whose padding the
	// <org>=<token> split would read as the token "=".
	for _, raw := range []string{
		"acme=acme-scim-token-a,secret-unbound-token",
		"=secret-unbound-token",
		"acme=",
		"acme=secret-shared-token,globex=secret-shared-token",
		"acme=secret-short",
		"c2VjcmV0dG9rZW4xMg==",
		"acme=secret-15-chars",
	} {
		_, err := parseSCIMTokens(raw, true, "sole")
		if err == nil || !strings.HasPrefix(err.Error(), "config.invalid_scim_tokens:") {
			t.Errorf("%q: err = %v, want config.invalid_scim_tokens", raw, err)
			continue
		}
		if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "c2Vj") {
			t.Errorf("%q: error repeats the token: %v", raw, err)
		}
	}
	if h, err := buildSCIMHandler(t.Context(), scim.NewMemory(), " , ", true, "sole", nil, 0); h != nil || err != nil {
		t.Errorf("blank tokens = %v, %v; want no handler", h, err)
	}
	if _, err := buildSCIMHandler(t.Context(), scim.NewMemory(), "unbound-scim-token", true, "sole", nil, 0); err == nil {
		t.Error("buildSCIMHandler accepted an unbound multi-tenant token")
	}
	h, err := buildSCIMHandler(t.Context(), scim.NewMemory(), "tok", false, "sole", nil, 0)
	if err != nil || h == nil || h.Tokens["tok"] != "sole" || h.ResolveTenant != nil {
		t.Errorf("single-tenant handler = %+v, %v", h, err)
	}
}

// failingDirectory is a SCIM store whose group expansion always fails.
type failingDirectory struct{ scim.Store }

func (failingDirectory) MembersOf(context.Context, string, string) ([]string, error) {
	return []string{"alice"}, context.DeadlineExceeded
}

// Spec: §6.3.1 — a directory read that fails expands to no members, so the
// groups: filter it was asked for denies.
func TestSCIMDirectoryResolver_FailedReadDenies(t *testing.T) {
	t.Parallel()
	if got := scimDirectoryResolver(failingDirectory{})(t.Context(), "acme", "eng"); got != nil {
		t.Errorf("failed read expanded to %v, want nil", got)
	}
}

// Spec: §6.3.1, §13.12 — a store record that names no tenant loads into the
// sole tenant on a single-tenant registry and refuses a multi-tenant start
// with config.scim_store_unavailable.
func TestOpenSCIMStore_RecordsWithoutTenant(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "scim.json")
	legacy := `{"users":[{"ID":"u-1","UserName":"alice","Active":true}],"groups":[{"ID":"g-1","DisplayName":"eng","MemberIDs":["u-1"]}]}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := openSCIMStore(path, scimLegacyTenant(false, "sole"))
	if err != nil {
		t.Fatalf("single-tenant open: %v", err)
	}
	if got, _ := st.MembersOf(context.Background(), "sole", "eng"); len(got) != 1 || got[0] != "alice" {
		t.Errorf("legacy group in the sole tenant = %v, want [alice]", got)
	}
	_, err = openSCIMStore(path, scimLegacyTenant(true, "sole"))
	if err == nil || !strings.HasPrefix(err.Error(), "config.scim_store_unavailable:") || !strings.Contains(err.Error(), path) {
		t.Errorf("multi-tenant open = %v, want config.scim_store_unavailable naming %s", err, path)
	}
}
