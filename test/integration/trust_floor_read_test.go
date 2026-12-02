package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/layer/source"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// floorReadOut is the §7.3.1 trust floor read response.
type floorReadOut struct {
	Source  string            `json:"source"`
	Mode    string            `json:"trust_floor_mode"`
	Types   []string          `json:"trust_floor_require_types"`
	Signers []json.RawMessage `json:"trust_floor_signers"`
	Layers  []struct {
		ID       string           `json:"id"`
		Declared bool             `json:"declared"`
		Reasons  []map[string]any `json:"reasons"`
	} `json:"layers_invalid_under_floor"`
}

// readFloor sends the trust floor read as user of org and returns the status
// and the raw body.
func (f *floorFixture) readFloor(t *testing.T, user, org string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, f.ts.URL+"/v1/layers/trust_floor", nil)
	if err != nil {
		t.Fatal(err)
	}
	if user != "" {
		req.Header.Set(asUserHeader, user)
	}
	if org != "" {
		req.Header.Set(floorOrgHeader, org)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	return resp.StatusCode, buf.Bytes()
}

// readFloorOK sends the read as user of org and decodes a 200 answer,
// failing the test on another status.
func (f *floorFixture) readFloorOK(t *testing.T, user, org string) floorReadOut {
	t.Helper()
	status, raw := f.readFloor(t, user, org)
	var out floorReadOut
	if status != http.StatusOK || json.Unmarshal(raw, &out) != nil {
		t.Fatalf("trust floor read = %d: %s", status, raw)
	}
	return out
}

// errCode returns the §6.10 code of an error body.
func errCode(raw []byte) string {
	var env struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(raw, &env)
	return env.Code
}

// runCycle claims layer id of the default tenant and runs its ingest cycle,
// returning the details.constraint of the refusal or "" for none.
func (f *floorFixture) runCycle(t *testing.T, id string) string {
	t.Helper()
	ctx := context.Background()
	claim, _, claimed, err := ingest.ClaimLayer(ctx, f.st, "default", id)
	if err != nil {
		t.Fatalf("claim %s: %v", id, err)
	}
	_, err = ingest.Ingest(ctx, f.st, ingest.Request{TenantID: "default", LayerID: id, IngestClaim: claim,
		Files: source.ConfinedFS(claimed.LocalPath), Attestation: f.cfg.Cycle(claimed, claim)})
	var ae *ingest.AttestationError
	if !errors.As(err, &ae) {
		return ""
	}
	return ae.Constraint()
}

// Spec: §7.3.1 (Trust floor read), §7.3.3, §4.7.11 (Policy that became
// invalid, Served outcome) — on a multi-tenant registry a tenant admin reads
// the floor of the request's tenant with the source tenant. Before a floor
// is set the read holds the mode "", null lists, and []. After the operator
// raises the floor, the read lists each layer the floor alone makes invalid
// before any cycle runs, with every case in the cycle's order, and for each
// case the first reason is the constraint the tenant PATCH's invalid_layers
// reports and the constraint the layer's cycle is then refused with.
func TestTrustFloorRead_FirstReasonMatchesTheCycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFloorFixture(t)
	empty := f.readFloorOK(t, floorDave, "default")
	if empty.Source != "tenant" || empty.Mode != "" || empty.Types != nil || empty.Signers != nil || empty.Layers == nil || len(empty.Layers) != 0 {
		t.Fatalf("read with no floor = %+v", empty)
	}
	github := store.TrustSigner{Issuer: sh.DefaultIssuer, Identity: sh.DefaultSAN, Instance: "github"}
	unconfigured := github
	unconfigured.Instance = "acme-sigstore"
	outside := github
	outside.Identity = "https://other"
	req := func(signers ...store.TrustSigner) []store.TrustRequirement {
		return []store.TrustRequirement{{Signers: signers}}
	}
	for _, lc := range []store.LayerConfig{
		{ID: "c-below", TrustMode: "none", TrustRequireTypes: []string{"hook"}},
		{ID: "c-noreq"},
		{ID: "c-unknown", TrustRequirements: req(unconfigured)},
		{ID: "c-type", TrustRequirements: req(github)},
		{ID: "c-signer", TrustMode: "warn", TrustRequireTypes: []string{"hook"}, TrustRequirements: req(outside)},
		{ID: "c-policy", TrustRequireTypes: []string{"hook"}, TrustRequirements: []store.TrustRequirement{{}}},
	} {
		lc.TenantID, lc.SourceType, lc.LocalPath = "default", "local", t.TempDir()
		if err := f.st.PutLayerConfig(ctx, lc); err != nil {
			t.Fatal(err)
		}
	}
	status, patched := f.patchFloor(t, floorOlivia, `{"trust_floor_mode":"warn","trust_floor_require_types":["hook"],"trust_floor_signers":[{"issuer":"`+
		sh.DefaultIssuer+`","instance":"github","identity":"`+sh.DefaultSAN+`"}]}`)
	if status != http.StatusOK {
		t.Fatalf("floor update = %d %v", status, patched)
	}
	invalid := map[string]string{}
	for _, e := range patched["invalid_layers"].([]any) {
		m := e.(map[string]any)
		invalid[m["id"].(string)] = m["constraint"].(string)
	}

	read := f.readFloorOK(t, floorDave, "default")
	if read.Mode != "warn" || len(read.Types) != 1 || len(read.Signers) != 1 {
		t.Errorf("floor = %+v", read)
	}
	want := map[string]string{
		"team":      `[{"constraint":"missing_required_type","type":"hook"}]`,
		"c-below":   `[{"constraint":"below_floor","trust_mode":"none"}]`,
		"c-noreq":   `[{"constraint":"no_requirements"},{"constraint":"missing_required_type","type":"hook"}]`,
		"c-unknown": `[{"constraint":"unknown_instance","requirement":0,"signer":0},{"constraint":"missing_required_type","type":"hook"},{"constraint":"signer_outside_floor","requirement":0,"signer":0}]`,
		"c-type":    `[{"constraint":"missing_required_type","type":"hook"}]`,
		"c-signer":  `[{"constraint":"signer_outside_floor","requirement":0,"signer":0}]`,
		"c-policy":  `[{"constraint":"policy_rule"}]`,
	}
	if len(read.Layers) != len(want) {
		t.Errorf("listed %d layers, want %d: %+v", len(read.Layers), len(want), read.Layers)
	}
	for _, l := range read.Layers {
		got, _ := json.Marshal(l.Reasons)
		if string(got) != want[l.ID] || l.Declared {
			t.Errorf("%s: reasons %s declared %v, want %s", l.ID, got, l.Declared, want[l.ID])
			continue
		}
		first := l.Reasons[0]["constraint"]
		if invalid[l.ID] != first {
			t.Errorf("%s: first reason %v, invalid_layers %q", l.ID, first, invalid[l.ID])
		}
		if c := f.runCycle(t, l.ID); c != first {
			t.Errorf("%s: the cycle is refused with %q, first reason %v", l.ID, c, first)
		}
	}
}

// Spec: §7.3.1 (Trust floor read, Tenant selection), §7.3.3, §6.3.1 — the
// read holds the floor and the layers of the request's tenant alone; a
// repair through the layer update removes the layer; the per-tenant admin
// of another tenant, a caller with no admin grant, the operator without an
// admin grant in the tenant, and a request routed to no tenant are refused
// with 403 auth.forbidden; and a verified organization that names no
// provisioned tenant is refused with auth.tenant_unknown.
func TestTrustFloorRead_TenantIsolationAndRefusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFloorFixture(t)
	globex := store.Tenant{ID: "globex", Name: "globex", Active: true,
		TrustFloor: store.TrustFloor{Mode: "require", RequireTypes: []string{"mcp-server"}}}
	if err := f.st.CreateTenant(ctx, globex); err != nil {
		t.Fatal(err)
	}
	if err := f.st.GrantAdmin(ctx, store.AdminGrant{UserID: "erin@acme.com", OrgID: "globex"}); err != nil {
		t.Fatal(err)
	}
	if err := f.st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "globex", ID: "globex-low", SourceType: "local", TrustMode: "none"}); err != nil {
		t.Fatal(err)
	}
	if status, out := f.patchFloor(t, floorOlivia, floorBody("require", `,"instance":"github","identity":"bob@acme.com"`)); status != http.StatusOK {
		t.Fatalf("floor update = %d %v", status, out)
	}

	own := f.readFloorOK(t, floorDave, "default")
	raw, _ := json.Marshal(own)
	if own.Mode != "require" || len(own.Layers) != 1 || own.Layers[0].ID != "team" || bytes.Contains(raw, []byte("globex")) || bytes.Contains(raw, []byte("mcp-server")) {
		t.Errorf("default read = %s", raw)
	}
	other := f.readFloorOK(t, "erin@acme.com", "globex")
	raw, _ = json.Marshal(other)
	if other.Source != "tenant" || other.Mode != "require" || len(other.Layers) != 1 || other.Layers[0].ID != "globex-low" || bytes.Contains(raw, []byte("team")) {
		t.Errorf("globex read = %s", raw)
	}

	for _, tc := range []struct {
		name, user, org, code string
		status                int
	}{
		{"admin of another tenant", "erin@acme.com", "default", "auth.forbidden", http.StatusForbidden},
		{"caller with no admin grant", floorAlice, "default", "auth.forbidden", http.StatusForbidden},
		{"operator with no admin grant", floorOlivia, "default", "auth.forbidden", http.StatusForbidden},
		{"anonymous caller", "", "default", "auth.forbidden", http.StatusForbidden},
		{"routed to no tenant", floorDave, "", "auth.forbidden", http.StatusForbidden},
		{"unknown organization", floorDave, "initech", "auth.tenant_unknown", http.StatusUnauthorized},
	} {
		status, body := f.readFloor(t, tc.user, tc.org)
		if status != tc.status || errCode(body) != tc.code || bytes.Contains(body, []byte("team")) {
			t.Errorf("%s: read = %d %s, want %d %s", tc.name, status, body, tc.status, tc.code)
		}
	}

	status, body := f.call(t, http.MethodPut, "/v1/layers/update?id=team", floorDave,
		`{"trust_requirements":[{"signers":[{"issuer":"`+sh.DefaultIssuer+`","identity":"bob@acme.com","instance":"github"}]}]}`)
	if status != http.StatusOK {
		t.Fatalf("repair = %d %s", status, body)
	}
	if repaired := f.readFloorOK(t, floorDave, "default"); len(repaired.Layers) != 0 {
		t.Errorf("read after the repair lists %+v", repaired.Layers)
	}
}
