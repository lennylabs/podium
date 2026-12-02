package e2e

// End-to-end coverage for the §7.3.1 trust floor read through the compiled
// binary: the source and the floor members of a single-tenant registry for
// PODIUM_LAYER_TRUST_FLOOR_FILE and for the registry.yaml trust_floor key,
// the empty response of a registry with no floor, the admin arm of a
// registry with no identity provider, of public mode, and of the external
// provider, and the multi-tenant read of the request's tenant. Each case
// also reads the §7.3.4 posture read, whose manage_any_layer reports whether
// the trust floor read admits the caller. The admission and the floor source
// are wired in serverboot, which runs only inside the spawned process.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/registry/core"
)

// tfrPath is the trust floor read.
const tfrPath = "/v1/layers/trust_floor"

// tfrRead sends the trust floor read with headers and returns the status and
// the compacted body.
func tfrRead(t *testing.T, srv *serverProc, headers http.Header) (int, string) {
	t.Helper()
	st, body := apiDoAs(t, http.MethodGet, srv.BaseURL+tfrPath, headers, nil)
	var compact bytes.Buffer
	if json.Compact(&compact, body) == nil {
		body = compact.Bytes()
	}
	return st, string(body)
}

// tfrManage returns manage_any_layer from the posture read with headers.
func tfrManage(t *testing.T, srv *serverProc, headers http.Header) bool {
	t.Helper()
	st, body := apiDoAs(t, http.MethodGet, srv.BaseURL+"/v1/ui/session", headers, nil)
	apiWantStatus(t, st, http.StatusOK, "posture read", body)
	var p struct {
		LayerCapabilities struct {
			ManageAnyLayer bool `json:"manage_any_layer"`
		} `json:"layer_capabilities"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatalf("decode posture: %v\nbody: %s", err, body)
	}
	return p.LayerCapabilities.ManageAnyLayer
}

// tfrWantAdmission asserts the read's status and code for headers and that
// the posture read's manage_any_layer is true exactly where the read
// answers 200.
func tfrWantAdmission(t *testing.T, srv *serverProc, who string, headers http.Header, status int, code string) string {
	t.Helper()
	st, body := tfrRead(t, srv, headers)
	if st != status || (code != "" && !strings.Contains(body, `"code":"`+code+`"`)) {
		t.Errorf("%s: read = %d %s, want %d %s\nlog:\n%s", who, st, body, status, code, srv.log())
	}
	if got := tfrManage(t, srv, headers); got != (st == http.StatusOK) {
		t.Errorf("%s: manage_any_layer = %v, read answered %d", who, got, st)
	}
	return body
}

// Spec: §7.3.1 (Trust floor read), §13.12, §4.7.11 (Tenant trust floor,
// Policy changes) — a single-tenant registry started with
// PODIUM_LAYER_TRUST_FLOOR_FILE, and separately with the registry.yaml key
// trust_floor, answers the read with the source deployment and the floor of
// the running process. With no identity provider configured every caller is
// admitted. The declared layer finance, whose explicit mode none is below
// the floor, is listed with declared true and its cases in the order a cycle
// checks them, and the start log names the same cases.
func TestTrustFloorRead_DeploymentSource(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		key  string
		file bool
	}{
		{name: "file", file: true},
		{name: "key", key: "  trust_floor:\n    mode: warn\n    require_types: [hook]\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := []string{"PODIUM_WEB_UI=true"}
			if tc.file {
				env = append(env, "PODIUM_LAYER_TRUST_FLOOR_FILE="+writeE2EFile(t, t.TempDir(), "floor.json", []byte(`{"mode":"warn","require_types":["hook"]}`)))
			}
			srv, _ := floorServer(t, tc.key, env...)
			body := tfrWantAdmission(t, srv, "uncredentialed caller", nil, http.StatusOK, "")
			want := `{"source":"deployment","trust_floor_mode":"warn","trust_floor_require_types":["hook"],"trust_floor_signers":null,"layers_invalid_under_floor":[` +
				`{"id":"finance","declared":true,"reasons":[{"constraint":"below_floor","trust_mode":"none"},{"constraint":"missing_required_type","type":"hook"}]}]}`
			if body != want {
				t.Errorf("read = %s\nwant %s", body, want)
			}
			cliContains(t, srv.log(), `the tenant trust floor makes the trust policy of layer finance (tenant `, "start log layer")
			cliContains(t, srv.log(), `invalid (below_floor (trust_mode "none"), missing_required_type (type "hook"))`, "start log cases")
		})
	}
}

// Spec: §7.3.1 (Trust floor read), §13.12 — a single-tenant registry started
// with no floor setting answers the read with the mode "", null lists, and
// layers_invalid_under_floor as [], and its start log names no layer.
func TestTrustFloorRead_NoFloor(t *testing.T) {
	t.Parallel()
	srv, _ := floorServer(t, "")
	st, body := tfrRead(t, srv, nil)
	want := `{"source":"deployment","trust_floor_mode":"","trust_floor_require_types":null,"trust_floor_signers":null,"layers_invalid_under_floor":[]}`
	if st != http.StatusOK || body != want {
		t.Errorf("read = %d %s, want %s", st, body, want)
	}
	if strings.Contains(srv.log(), "tenant trust floor makes") {
		t.Errorf("start log names a layer under no floor:\n%s", srv.log())
	}
}

// Spec: §7.3.1 (Trust floor read, Operator token in public mode), §7.3.4,
// §13.10 — on a registry started in public mode the read admits a request
// that carries the operator token and refuses one without it, or with
// another value, with 403 auth.forbidden; manage_any_layer agrees.
func TestTrustFloorRead_PublicModeOperatorToken(t *testing.T) {
	t.Parallel()
	srv, _ := floorServer(t, "  trust_floor:\n    mode: warn\n",
		"PODIUM_PUBLIC_MODE=true", "PODIUM_OPERATOR_TOKEN="+e2eOperatorToken, "PODIUM_WEB_UI=true")
	tfrWantAdmission(t, srv, "no token", nil, http.StatusForbidden, "auth.forbidden")
	tfrWantAdmission(t, srv, "another token", http.Header{"X-Podium-Operator-Token": {strings.Repeat("x", 32)}}, http.StatusForbidden, "auth.forbidden")
	body := tfrWantAdmission(t, srv, "the operator token", http.Header{"X-Podium-Operator-Token": {e2eOperatorToken}}, http.StatusOK, "")
	if !strings.Contains(body, `"id":"finance"`) || !strings.Contains(body, `"trust_floor_mode":"warn"`) {
		t.Errorf("read with the token = %s", body)
	}
}

// Spec: §7.3.1 (Trust floor read), §7.3.4, §13.10 (External authentication)
// — a registry whose identity provider is external verifies no caller, so
// the read refuses every caller with 403 auth.forbidden, and
// manage_any_layer is false.
func TestTrustFloorRead_ExternalProviderRefusesEveryCaller(t *testing.T) {
	t.Parallel()
	srv, _ := floorServer(t, "  trust_floor:\n    mode: warn\n",
		"PODIUM_IDENTITY_PROVIDER=external", "PODIUM_PUBLIC_MODE=", "PODIUM_MULTI_TENANT=", "PODIUM_WEB_UI=true")
	tfrWantAdmission(t, srv, "uncredentialed caller", nil, http.StatusForbidden, "auth.forbidden")
	tfrWantAdmission(t, srv, "caller naming a subject", http.Header{"X-Podium-User-Sub": {"alice@acme.com"}}, http.StatusForbidden, "auth.forbidden")
}

// Spec: §7.3.1 (Trust floor read, Tenant selection), §7.3.3, §7.3.4, §6.3.1
// — on a multi-tenant registry under trusted-headers, after the operator
// raises the floor of the default tenant, its admin reads the source tenant,
// the floor, and the layer the floor makes invalid. A caller with no admin
// grant, the operator with no admin grant in the tenant, a request with an
// unknown organization, and a request with no organization are refused with
// 403 auth.forbidden, and manage_any_layer agrees in every case.
func TestTrustFloorRead_MultiTenant(t *testing.T) {
	t.Parallel()
	secret := "tfr-proxy-" + randHex(8)
	srv := startServerArgs(t, []string{
		"HOME=" + t.TempDir(),
		"PODIUM_INGEST_OFFLINE=true",
		"PODIUM_IDENTITY_PROVIDER=trusted-headers",
		"PODIUM_MULTI_TENANT=true",
		"PODIUM_WEB_UI=true",
		"PODIUM_PUBLIC_MODE=",
		"PODIUM_TRUSTED_PROXY_SECRET=" + secret,
		"PODIUM_BOOTSTRAP_ADMINS=carol@acme.com",
		"PODIUM_OPERATOR_ADMINS=olivia@acme.com",
	}, "serve", "--standalone")
	as := func(sub, org string) http.Header {
		h := http.Header{"X-Podium-Proxy-Secret": {secret}}
		if sub != "" {
			h.Set("X-Podium-User-Sub", sub)
		}
		if org != "" {
			h.Set("X-Podium-User-Org", org)
		}
		return h
	}
	carol := as("carol@acme.com", "default")
	scratch := writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")})
	st, body := apiDoAs(t, http.MethodPost, srv.BaseURL+"/v1/layers", carol,
		map[string]any{"id": "low", "source_type": "local", "local_path": scratch, "trust_mode": "none"})
	apiWantStatus(t, st, http.StatusCreated, "register low", body)

	empty := tfrWantAdmission(t, srv, "tenant admin before the floor", carol, http.StatusOK, "")
	if want := `{"source":"tenant","trust_floor_mode":"","trust_floor_require_types":null,"trust_floor_signers":null,"layers_invalid_under_floor":[]}`; empty != want {
		t.Errorf("read before the floor = %s, want %s", empty, want)
	}
	st, body = apiDoAs(t, http.MethodPatch, srv.BaseURL+"/v1/admin/tenants/"+core.OrgIDForName("default"), as("olivia@acme.com", "default"),
		map[string]any{"trust_floor_mode": "warn"})
	apiWantStatus(t, st, http.StatusOK, "raise the floor", body)

	got := tfrWantAdmission(t, srv, "tenant admin", carol, http.StatusOK, "")
	want := `{"source":"tenant","trust_floor_mode":"warn","trust_floor_require_types":null,"trust_floor_signers":null,"layers_invalid_under_floor":[` +
		`{"id":"low","declared":false,"reasons":[{"constraint":"below_floor","trust_mode":"none"}]}]}`
	if got != want {
		t.Errorf("read = %s\nwant %s", got, want)
	}
	tfrWantAdmission(t, srv, "caller with no admin grant", as("bob@acme.com", "default"), http.StatusForbidden, "auth.forbidden")
	tfrWantAdmission(t, srv, "operator with no admin grant", as("olivia@acme.com", "default"), http.StatusForbidden, "auth.forbidden")
	tfrWantAdmission(t, srv, "unknown organization", as("carol@acme.com", "initech"), http.StatusForbidden, "auth.forbidden")
	tfrWantAdmission(t, srv, "no organization", as("carol@acme.com", ""), http.StatusForbidden, "auth.forbidden")
}
