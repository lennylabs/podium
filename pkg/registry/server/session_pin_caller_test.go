package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
)

// sessionCallerHeader carries the fixture caller as "<subject>@<org>". A
// request without it is anonymous, and routing leaves it unrouted.
const sessionCallerHeader = "X-Test-Caller"

// pinSession is the session_id every request of these tests sends.
const pinSession = "11111111-2222-4333-8444-555555555555"

// sessionPinFixture is a multi-tenant registry over a memory store whose
// tenants acme and globex each hold a public layer L.
type sessionPinFixture struct {
	url string
	st  store.Store
}

func newSessionPinFixture(t *testing.T) *sessionPinFixture {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemory()
	for _, tenant := range []string{"acme", "globex"} {
		if err := st.CreateTenant(ctx, store.Tenant{ID: tenant, Name: tenant, Active: true}); err != nil {
			t.Fatalf("CreateTenant %s: %v", tenant, err)
		}
		if err := st.PutLayerConfig(ctx, store.LayerConfig{
			TenantID: tenant, ID: "L", SourceType: "local", Order: 1, Public: true,
		}); err != nil {
			t.Fatalf("PutLayerConfig %s: %v", tenant, err)
		}
	}
	reg, err := core.New(st, "acme", nil).WithLayerRows(ctx, "acme")
	if err != nil {
		t.Fatalf("WithLayerRows: %v", err)
	}
	resolveID := func(r *http.Request) layer.Identity {
		sub, org, ok := strings.Cut(r.Header.Get(sessionCallerHeader), "@")
		if !ok {
			return layer.Identity{}
		}
		return layer.Identity{Sub: sub, OrgID: org, IsAuthenticated: true}
	}
	route := func(ctx context.Context, org string) (store.Tenant, bool) {
		tn, err := st.GetTenant(ctx, org)
		return tn, err == nil
	}
	srv := server.New(reg, server.WithIdentityResolver(resolveID), server.WithTenantRouter(route, true))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &sessionPinFixture{url: ts.URL, st: st}
}

// put stores x@ver in tenant's layer L, ingested offset minutes after a fixed
// base so later puts are the newer latest.
func (f *sessionPinFixture) put(t *testing.T, tenant, ver string, offset int) {
	t.Helper()
	if err := f.st.PutManifest(context.Background(), storetest.Seal(t, store.ManifestRecord{
		TenantID: tenant, ArtifactID: "x", Version: ver,
		ContentHash: "sha256:" + tenant + ver, Type: "agent", Layer: "L",
		IngestedAt: time.Date(2026, 3, 1, 9, offset, 0, 0, time.UTC),
	}, nil, nil)); err != nil {
		t.Fatalf("PutManifest %s x@%s: %v", tenant, ver, err)
	}
}

// load issues GET /v1/load_artifact for x as caller under pinSession and
// returns the served version.
func (f *sessionPinFixture) load(t *testing.T, caller string) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, f.url+"/v1/load_artifact?id=x&session_id="+pinSession, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if caller != "" {
		req.Header.Set(sessionCallerHeader, caller)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET load_artifact as %q: %v", caller, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET load_artifact as %q: status %d", caller, resp.StatusCode)
	}
	var out struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return out.Version
}

// batchLoad issues POST /v1/artifacts:batchLoad for x as caller under
// pinSession and returns the served version.
func (f *sessionPinFixture) batchLoad(t *testing.T, caller string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"ids": []string{"x"}, "session_id": pinSession})
	req, err := http.NewRequest(http.MethodPost, f.url+"/v1/artifacts:batchLoad", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if caller != "" {
		req.Header.Set(sessionCallerHeader, caller)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST batchLoad as %q: %v", caller, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out []server.BatchLoadEnvelope
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out) != 1 || out[0].Status != "ok" {
		t.Fatalf("batchLoad as %q = %+v, want one ok entry", caller, out)
	}
	return out[0].Version
}

// Spec: §4.7.6 — over HTTP, a session_id is scoped to the routed tenant and the
// caller. alice in acme pins x@1.0.0 through load_artifact. globex's alice,
// acme's bob, and an anonymous caller present the same session_id after a
// newer version lands, through load_artifact and the bulk load, and each is
// served its own latest. alice's session in acme stays pinned on both routes.
func TestLoadArtifact_SessionPinScopedToTenantAndCallerOverHTTP(t *testing.T) {
	t.Parallel()
	f := newSessionPinFixture(t)
	f.put(t, "acme", "1.0.0", 1)
	f.put(t, "globex", "1.0.0", 1)
	f.put(t, "globex", "2.0.0", 2)
	if got := f.load(t, "alice@acme"); got != "1.0.0" {
		t.Fatalf("alice@acme first load = %s, want 1.0.0", got)
	}
	f.put(t, "acme", "2.0.0", 3)

	for _, tc := range []struct {
		caller string
		route  func(*testing.T, string) string
		name   string
	}{
		{"alice@globex", f.load, "load_artifact"},
		{"bob@acme", f.load, "load_artifact"},
		{"", f.load, "load_artifact"},
		{"carol@acme", f.batchLoad, "batchLoad"},
	} {
		if got := tc.route(t, tc.caller); got != "2.0.0" {
			t.Errorf("%s as %q under alice@acme's session_id = %s, want 2.0.0", tc.name, tc.caller, got)
		}
	}
	if got := f.load(t, "alice@acme"); got != "1.0.0" {
		t.Errorf("alice@acme load_artifact = %s, want the pin 1.0.0", got)
	}
	if got := f.batchLoad(t, "alice@acme"); got != "1.0.0" {
		t.Errorf("alice@acme batchLoad = %s, want the pin 1.0.0", got)
	}
}
