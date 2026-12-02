package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lennylabs/podium/pkg/identity"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
)

// floorReadPath is the §7.3.1 trust floor read.
const floorReadPath = "/v1/layers/trust_floor"

// floorRead sends GET floorReadPath to handler with the operator token
// header when token is not empty, routed to tenant when tenant is not
// empty, and returns the status and the body.
func floorRead(t *testing.T, h http.Handler, token, tenant string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, floorReadPath, nil)
	if token != "" {
		req.Header.Set(server.OperatorTokenHeader, token)
	}
	if tenant != "" {
		req = req.WithContext(core.ContextWithTenant(req.Context(), tenant))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	body, _ := io.ReadAll(rec.Result().Body)
	var compact bytes.Buffer
	if json.Compact(&compact, body) == nil {
		body = compact.Bytes()
	}
	return rec.Code, body
}

// floorEnvelopeCode returns the §6.10 code of an error body.
func floorEnvelopeCode(body []byte) string {
	var env struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &env)
	return env.Code
}

// floorFixtureStore holds, in tenant t, the layers the read cases name:
// low (explicit none), raised (empty mode, no requirement), ok (warn with a
// requirement), the user-defined layer mine of alice, and gone, which is
// soft-deleted.
func floorFixtureStore(t *testing.T) store.Store {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemory()
	signer := store.TrustSigner{Issuer: "https://accounts.google.com", Identity: "alice@acme.com"}
	for _, lc := range []store.LayerConfig{
		{TenantID: "t", ID: "low", Order: 3, SourceType: "local", TrustMode: "none"},
		{TenantID: "t", ID: "ok", Order: 1, SourceType: "local", TrustMode: "warn", TrustRequirements: []store.TrustRequirement{{Signers: []store.TrustSigner{signer}}}},
		{TenantID: "t", ID: "raised", Order: 2, SourceType: "local"},
		{TenantID: "t", ID: "mine", Order: 4, SourceType: "local", UserDefined: true, Owner: "alice", TrustMode: "none"},
		{TenantID: "t", ID: "gone", Order: 5, SourceType: "local", TrustMode: "none"},
	} {
		if err := st.PutLayerConfig(ctx, lc); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.DeleteLayerConfig(ctx, "t", "gone"); err != nil {
		t.Fatal(err)
	}
	return st
}

// staticFloor returns a floor source that answers floor and counts reads.
func staticFloor(floor store.TrustFloor, err error, reads *atomic.Int64) layer.TrustFloors {
	return func(context.Context, string) (store.TrustFloor, error) {
		if reads != nil {
			reads.Add(1)
		}
		return floor, err
	}
}

// Spec: §7.3.1 (Trust floor read) — an admitted caller reads the floor in
// force with the tenant object's member names and the live layers whose
// policy it makes invalid, in the order of the list read, each with
// declared and its reasons; a layer that meets the floor and a soft-deleted
// layer are absent, and a single-tenant endpoint reports the source
// deployment.
func TestTrustFloorRead_Response(t *testing.T) {
	t.Parallel()
	st := floorFixtureStore(t)
	floor := store.TrustFloor{Mode: "warn", RequireTypes: []string{"hook"}}
	e := server.NewLayerEndpoint(st, "t", server.NewModeTracker()).
		WithTrustFloors(staticFloor(floor, nil, nil)).
		WithDeclaredLayers(func(tenantID, id string) bool { return tenantID == "t" && id == "low" })
	status, body := floorRead(t, e.Handler(), "", "")
	want := `{"source":"deployment","trust_floor_mode":"warn","trust_floor_require_types":["hook"],"trust_floor_signers":null,"layers_invalid_under_floor":[` +
		`{"id":"ok","declared":false,"reasons":[{"constraint":"missing_required_type","type":"hook"}]},` +
		`{"id":"raised","declared":false,"reasons":[{"constraint":"no_requirements"},{"constraint":"missing_required_type","type":"hook"}]},` +
		`{"id":"low","declared":true,"reasons":[{"constraint":"below_floor","trust_mode":"none"},{"constraint":"missing_required_type","type":"hook"}]},` +
		`{"id":"mine","declared":false,"reasons":[{"constraint":"below_floor","trust_mode":"none"},{"constraint":"missing_required_type","type":"hook"}]}]}`
	if status != http.StatusOK || strings.TrimSpace(string(body)) != want {
		t.Fatalf("read = %d:\n%s\nwant\n%s", status, body, want)
	}

	// The entries follow the list read's order.
	rec := httptest.NewRecorder()
	e.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/layers", nil))
	var listed struct {
		Layers []struct {
			ID string `json:"id"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, l := range listed.Layers {
		order = append(order, l.ID)
	}
	if strings.Join(order, ",") != "ok,raised,low,mine" {
		t.Errorf("list order = %v, which the read must follow", order)
	}
}

// Spec: §7.3.1 (Trust floor read) — a tenant with no floor is answered with
// the mode "", null lists, and layers_invalid_under_floor as [], on an
// endpoint with no floor source and on one whose source answers the zero
// floor; a multi-tenant endpoint reports the source tenant.
func TestTrustFloorRead_NoFloor(t *testing.T) {
	t.Parallel()
	st := floorFixtureStore(t)
	for _, tc := range []struct {
		name string
		e    *server.LayerEndpoint
		want string
	}{
		{"no floor source", server.NewLayerEndpoint(st, "t", server.NewModeTracker()), "deployment"},
		{"zero floor, multi-tenant", server.NewLayerEndpoint(st, "unrouted", server.NewModeTracker()).WithTenantRouting().
			WithTrustFloors(staticFloor(store.TrustFloor{RequireTypes: []string{}}, nil, nil)), "tenant"},
	} {
		status, body := floorRead(t, tc.e.Handler(), "", "t")
		want := `{"source":"` + tc.want + `","trust_floor_mode":"","trust_floor_require_types":null,"trust_floor_signers":null,"layers_invalid_under_floor":[]}`
		if status != http.StatusOK || strings.TrimSpace(string(body)) != want {
			t.Errorf("%s: read = %d %s, want %s", tc.name, status, body, want)
		}
	}
}

// Spec: §7.3.1 (Trust floor read), §6.10 (Internal failures) — a stored
// floor the registry cannot read, a failed floor read, and a failed layer
// read are answered with 500 registry.unavailable, carrying no floor, no
// layer, and no store text.
func TestTrustFloorRead_Unavailable(t *testing.T) {
	t.Parallel()
	st := floorFixtureStore(t)
	for _, tc := range []struct {
		name  string
		st    store.Store
		floor layer.TrustFloors
	}{
		{"unreadable stored floor", st, staticFloor(store.TrustFloor{Mode: "REQUIRE"}, nil, nil)},
		{"failed floor read", st, staticFloor(store.TrustFloor{}, errors.New("db host 10.0.0.7 refused"), nil)},
		{"failed layer read", listFailingStore{st}, staticFloor(store.TrustFloor{Mode: "warn"}, nil, nil)},
	} {
		e := server.NewLayerEndpoint(tc.st, "t", server.NewModeTracker()).WithTrustFloors(tc.floor)
		status, body := floorRead(t, e.Handler(), "", "")
		if status != http.StatusInternalServerError || floorEnvelopeCode(body) != "registry.unavailable" ||
			strings.Contains(string(body), "10.0.0.7") || strings.Contains(string(body), "list refused") ||
			strings.Contains(string(body), "trust_floor_mode") || strings.Contains(string(body), "REQUIRE") || strings.Contains(string(body), "low") {
			t.Errorf("%s: read = %d %s", tc.name, status, body)
		}
	}
}

// listFailingStore fails every layer list.
type listFailingStore struct{ store.Store }

func (listFailingStore) ListLayerConfigs(context.Context, string) ([]store.LayerConfig, error) {
	return nil, errors.New("list refused")
}

// Spec: §7.3.1 (Trust floor read, Tenant selection, Operator token in public
// mode), §7.3.4 — the read admits the admin arm alone: a tenant admin,
// every caller where the admin callback admits every caller (no identity
// provider), and in public mode a request with the operator token, even on
// an endpoint whose callback admits everyone. The owner of a user-defined
// layer, another authenticated caller, an anonymous caller, and a public-mode
// request without the token are refused with 403 auth.forbidden before the
// floor is read. A request routed to no tenant is refused with 403 before
// the floor is read, including where the callback admits every caller. A
// credential that fails verification is refused with its own envelope. In
// every case the posture read's manage_any_layer is true exactly where the
// read answers 200.
func TestTrustFloorRead_Authorization(t *testing.T) {
	t.Parallel()
	st := floorFixtureStore(t)
	deny := func(*http.Request) error { return server.ErrAdminRequired }
	admit := func(*http.Request) error { return nil }
	alice := layer.Identity{Sub: "alice", IsAuthenticated: true}
	bob := layer.Identity{Sub: "bob", IsAuthenticated: true}
	anon := layer.Identity{IsPublic: true}
	for _, tc := range []struct {
		name         string
		caller       layer.Identity
		identityErr  error
		auth         func(*http.Request) error
		public       bool
		token        string
		multi        bool
		tenant       string
		status       int
		code         string
		floorIsRead  bool
		manageLayers bool
	}{
		{name: "tenant admin", caller: bob, auth: admit, status: 200, floorIsRead: true, manageLayers: true},
		{name: "owner of a user-defined layer", caller: alice, auth: deny, status: 403, code: "auth.forbidden"},
		{name: "another authenticated caller", caller: bob, auth: deny, status: 403, code: "auth.forbidden"},
		{name: "anonymous caller", caller: anon, auth: deny, status: 403, code: "auth.forbidden"},
		{name: "no identity provider", caller: anon, status: 200, floorIsRead: true, manageLayers: true},
		{name: "expired credential", identityErr: identity.ErrTokenExpired, auth: admit, status: 401, code: "auth.token_expired"},
		{name: "public mode without the token", caller: anon, auth: admit, public: true, status: 403, code: "auth.forbidden"},
		{name: "public mode with another token", caller: anon, auth: admit, public: true, token: strings.Repeat("x", 32), status: 403, code: "auth.forbidden"},
		{name: "public mode with the token", caller: anon, auth: admit, public: true, token: testOperatorToken, status: 200, floorIsRead: true, manageLayers: true},
		{name: "multi-tenant routed admin", caller: bob, auth: admit, multi: true, tenant: "t", status: 200, floorIsRead: true, manageLayers: true},
		{name: "multi-tenant unrouted, callback admits", caller: anon, auth: admit, multi: true, status: 403, code: "auth.forbidden"},
		{name: "multi-tenant unrouted, no identity provider", caller: anon, multi: true, status: 403, code: "auth.forbidden"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads atomic.Int64
			e := server.NewLayerEndpoint(st, "t", server.NewModeTracker()).
				WithIdentityResolver(func(*http.Request) (layer.Identity, error) { return tc.caller, tc.identityErr }).
				WithTrustFloors(staticFloor(store.TrustFloor{Mode: "warn"}, nil, &reads))
			if tc.auth != nil {
				e = e.WithAdminAuth(tc.auth)
			}
			if tc.public {
				e = e.WithPublicMode(testOperatorToken)
			}
			if tc.multi {
				e = e.WithTenantRouting()
			}
			status, body := floorRead(t, e.Handler(), tc.token, tc.tenant)
			if status != tc.status || (tc.code != "" && floorEnvelopeCode(body) != tc.code) {
				t.Fatalf("read = %d %s, want %d %s", status, body, tc.status, tc.code)
			}
			if got := reads.Load() > 0; got != tc.floorIsRead {
				t.Errorf("floor read = %v, want %v", got, tc.floorIsRead)
			}
			if tc.status == 403 && strings.Contains(string(body), "low") {
				t.Errorf("a refusal names a layer: %s", body)
			}
			if tc.identityErr != nil {
				// The posture read applies no credential refusal, and this
				// harness's admin callback ignores the credential. The
				// callback serverboot installs resolves the caller through
				// the same verifier and denies a failed one.
				return
			}
			req := httptest.NewRequest(http.MethodGet, "/v1/ui/session", nil)
			if tc.token != "" {
				req.Header.Set(server.OperatorTokenHeader, tc.token)
			}
			if tc.tenant != "" {
				req = req.WithContext(core.ContextWithTenant(req.Context(), tc.tenant))
			}
			if got := e.Capabilities(req).ManageAnyLayer; got != tc.manageLayers {
				t.Errorf("manage_any_layer = %v, want %v", got, tc.manageLayers)
			}
			if (status == http.StatusOK) != tc.manageLayers {
				t.Errorf("manage_any_layer %v disagrees with the read's status %d", tc.manageLayers, status)
			}
		})
	}
}

// Spec: §7.3.1 (Trust floor read), §13.2.1 — the read changes no state, so a
// read-only registry serves it; another method is refused with 405.
func TestTrustFloorRead_ReadOnlyAndMethod(t *testing.T) {
	t.Parallel()
	mode := server.NewModeTracker()
	mode.Set(server.ModeReadOnly)
	e := server.NewLayerEndpoint(floorFixtureStore(t), "t", mode).WithTrustFloors(staticFloor(store.TrustFloor{Mode: "warn"}, nil, nil))
	if status, body := floorRead(t, e.Handler(), "", ""); status != http.StatusOK || !strings.Contains(string(body), `"id":"low"`) {
		t.Errorf("read on a read-only registry = %d %s", status, body)
	}
	rec := httptest.NewRecorder()
	e.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, floorReadPath, nil))
	if rec.Code != http.StatusMethodNotAllowed || floorEnvelopeCode(rec.Body.Bytes()) != "registry.invalid_argument" {
		t.Errorf("POST = %d %s", rec.Code, rec.Body.Bytes())
	}
}
