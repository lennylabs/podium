package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lennylabs/podium/pkg/layer/webhook"
	"github.com/lennylabs/podium/pkg/store"
)

// readCountingStore counts the tenant and layer reads a request makes.
type readCountingStore struct {
	store.Store
	reads atomic.Int64
}

func (s *readCountingStore) GetLayerConfig(ctx context.Context, tenantID, id string) (store.LayerConfig, error) {
	s.reads.Add(1)
	return s.Store.GetLayerConfig(ctx, tenantID, id)
}

func (s *readCountingStore) GetTenant(ctx context.Context, id string) (store.Tenant, error) {
	s.reads.Add(1)
	return s.Store.GetTenant(ctx, id)
}

// lengthless hides the length of r, so the handler finds the size of the
// body only as it reads it.
type lengthless struct{ io.Reader }

// oversizedRequest builds a request whose body is n bytes of JSON white space
// after an object head, with or without a declared Content-Length.
func oversizedRequest(method, target string, n int, declared bool) *http.Request {
	body := `{"user_id":"alice"` + strings.Repeat(" ", n) + `}`
	if declared {
		return httptest.NewRequest(method, target, strings.NewReader(body))
	}
	req := httptest.NewRequest(method, target, lengthless{strings.NewReader(body)})
	req.ContentLength = -1
	return req
}

// Spec: §7.3.1 (Inbound webhook refusals), §7.2.1 (Request body limit) — a
// delivery larger than the limit is refused with 413
// registry.request_too_large before the registry reads the named layer or
// tenant or computes a hash, so the refusal is byte-identical for an existing
// git layer, a missing layer, and an unknown tenant, with or without a
// declared Content-Length. A delivery at the limit is verified as before.
func TestWebhook_OversizedDeliveryRefusedBeforeLayerRead(t *testing.T) {
	t.Parallel()
	const limit = 512
	for _, multi := range []bool{false, true} {
		mem := store.NewMemory()
		ctx := context.Background()
		if err := mem.CreateTenant(ctx, store.Tenant{ID: "acme", Name: "acme", Active: true}); err != nil {
			t.Fatal(err)
		}
		if err := mem.PutLayerConfig(ctx, store.LayerConfig{TenantID: "acme", ID: "vendor", SourceType: "git",
			GitProvider: "github", WebhookSecret: "s"}); err != nil {
			t.Fatal(err)
		}
		st := &readCountingStore{Store: mem}
		e := NewLayerEndpoint(st, "acme", NewModeTracker()).WithMaxRequestBodyBytes(limit)
		var hashes atomic.Int64
		e.webhookMAC = func([]byte) { hashes.Add(1) }
		prefix := "/v1/ingest/webhook/"
		if multi {
			e = e.WithTenantRouting()
		}
		h := e.WebhookHandler()
		targets := []string{"vendor", "missing"}
		if multi {
			targets = []string{"acme/vendor", "acme/missing", "nobody/vendor"}
		}
		var want string
		for _, target := range targets {
			for _, declared := range []bool{true, false} {
				rec := httptest.NewRecorder()
				req := oversizedRequest(http.MethodPost, prefix+target, 2*limit, declared)
				req.Header.Set("X-Hub-Signature-256", "sha256=00")
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), `"registry.request_too_large"`) {
					t.Fatalf("multi=%v %s declared=%v: %d %s, want 413", multi, target, declared, rec.Code, rec.Body.String())
				}
				if want == "" {
					want = rec.Body.String()
				}
				if rec.Body.String() != want {
					t.Errorf("multi=%v %s: body %s differs from %s", multi, target, rec.Body.String(), want)
				}
			}
		}
		if n, m := st.reads.Load(), hashes.Load(); n != 0 || m != 0 {
			t.Errorf("multi=%v: oversized deliveries made %d store reads and %d hashes, want none", multi, n, m)
		}

		body := `{"ref":"refs/heads/main"}` + strings.Repeat(" ", limit-25)
		sig, err := webhook.Sign("github", []byte(body), "s")
		if err != nil {
			t.Fatal(err)
		}
		target := prefix + "vendor"
		if multi {
			target = prefix + "acme/vendor"
		}
		req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
		req.Header.Set("X-Hub-Signature-256", sig)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if len(body) != limit || rec.Code != http.StatusOK {
			t.Errorf("multi=%v: a %d-byte delivery = %d %s, want 200", multi, len(body), rec.Code, rec.Body.String())
		}
	}
}

// Spec: §7.2.1 (Request body limit) — the layer register, update, reorder,
// and reingest routes and the erase route read their bodies under the limit
// and refuse a larger body with 413 before they read or write a layer.
func TestLayerEndpoint_OversizedBodies(t *testing.T) {
	t.Parallel()
	const limit = 256
	mem := store.NewMemory()
	if err := mem.CreateTenant(context.Background(), store.Tenant{ID: "acme", Name: "acme"}); err != nil {
		t.Fatal(err)
	}
	st := &readCountingStore{Store: mem}
	e := NewLayerEndpoint(st, "acme", NewModeTracker()).WithMaxRequestBodyBytes(limit)
	layers, erase := e.Handler(), e.EraseHandler()
	for _, c := range []struct {
		method, target string
		h              http.Handler
	}{
		{http.MethodPost, "/v1/layers", layers},
		{http.MethodPut, "/v1/layers/update?id=team", layers},
		{http.MethodPost, "/v1/layers/reorder", layers},
		{http.MethodPost, "/v1/layers/reingest?id=team", layers},
		{http.MethodPost, "/v1/admin/erase", erase},
	} {
		for _, declared := range []bool{true, false} {
			rec := httptest.NewRecorder()
			c.h.ServeHTTP(rec, oversizedRequest(c.method, c.target, 2*limit, declared))
			var env ErrorResponse
			_ = json.Unmarshal(rec.Body.Bytes(), &env)
			if rec.Code != http.StatusRequestEntityTooLarge || env.Code != requestTooLargeCode || env.Details["limit_bytes"] != float64(limit) {
				t.Errorf("%s %s declared=%v: %d %s, want 413 with limit_bytes 256", c.method, c.target, declared, rec.Code, rec.Body.String())
			}
		}
	}
	if n := st.reads.Load(); n != 0 {
		t.Errorf("refused requests made %d layer reads, want none", n)
	}
	if cfgs, err := mem.ListLayerConfigs(context.Background(), "acme"); err != nil || len(cfgs) != 0 {
		t.Errorf("layers after the refused requests = %v, %v; want none", cfgs, err)
	}
}

// Spec: §7.2.1 (Request body limit) — the reingest route still treats an
// empty body as a plain reingest, and a body that does not decode as a 400.
func TestLayerEndpoint_ReingestBodyWithinLimit(t *testing.T) {
	t.Parallel()
	mem := store.NewMemory()
	if err := mem.CreateTenant(context.Background(), store.Tenant{ID: "acme", Name: "acme"}); err != nil {
		t.Fatal(err)
	}
	h := NewLayerEndpoint(mem, "acme", NewModeTracker()).Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/layers/reingest?id=team", strings.NewReader("{")))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "registry.invalid_argument") {
		t.Errorf("malformed reingest body: %d %s, want 400", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/layers/reingest?id=team", nil))
	if rec.Code == http.StatusBadRequest || rec.Code == http.StatusRequestEntityTooLarge {
		t.Errorf("empty reingest body: %d %s, want it read as a plain reingest", rec.Code, rec.Body.String())
	}
}

// Spec: §7.2.1 (Request body limit), §13.12 — a limit that is not positive
// is the 4 MiB default, and a request with no body reads as empty.
func TestBodyLimit_DefaultAndNilBody(t *testing.T) {
	t.Parallel()
	if got := bodyLimit(0).bytes(); got != DefaultMaxRequestBodyBytes {
		t.Errorf("bodyLimit(0) = %d", got)
	}
	if got := bodyLimit(-3).bytes(); got != DefaultMaxRequestBodyBytes {
		t.Errorf("bodyLimit(-3) = %d", got)
	}
	if got := bodyLimit(10).bytes(); got != 10 {
		t.Errorf("bodyLimit(10) = %d", got)
	}
	req := &http.Request{Method: http.MethodPost}
	raw, ok := readBody(httptest.NewRecorder(), req, 0)
	if !ok || len(raw) != 0 {
		t.Errorf("nil body = %q, %v; want empty and ok", raw, ok)
	}
}

// Spec: §7.2.1 (Request body limit), §13.2.1, §7.3.1 (Operator token in
// public mode), §6.3.1 — a refusal the registry makes before it reads the
// body keeps its answer for an oversized body: the read-only refusal on the
// webhook route and on a layer registration, the missing operator token on a
// public-mode registration, and the no-tenant refusal on a multi-tenant
// registration. Each case sends a body over the limit with a declared length
// and one without.
func TestRequestBodyLimit_EarlierRefusalsWin(t *testing.T) {
	t.Parallel()
	const limit = 128
	newEndpoint := func(t *testing.T) *LayerEndpoint {
		mem := store.NewMemory()
		if err := mem.CreateTenant(context.Background(), store.Tenant{ID: "acme", Name: "acme", Active: true}); err != nil {
			t.Fatal(err)
		}
		return NewLayerEndpoint(mem, "acme", NewModeTracker()).WithMaxRequestBodyBytes(limit)
	}
	for _, c := range []struct {
		name   string
		setup  func(*LayerEndpoint) *LayerEndpoint
		target string
		status int
		code   string
	}{
		{"read-only webhook", func(e *LayerEndpoint) *LayerEndpoint { e.mode.Set(ModeReadOnly); return e },
			"/v1/ingest/webhook/team", http.StatusServiceUnavailable, "registry.read_only"},
		{"read-only register", func(e *LayerEndpoint) *LayerEndpoint { e.mode.Set(ModeReadOnly); return e },
			"/v1/layers", http.StatusServiceUnavailable, "registry.read_only"},
		{"operator token register", func(e *LayerEndpoint) *LayerEndpoint { return e.WithPublicMode(strings.Repeat("t", 32)) },
			"/v1/layers", http.StatusForbidden, "auth.forbidden"},
		{"no tenant register", func(e *LayerEndpoint) *LayerEndpoint { return e.WithTenantRouting() },
			"/v1/layers", http.StatusForbidden, "auth.forbidden"},
	} {
		for _, declared := range []bool{true, false} {
			e := c.setup(newEndpoint(t))
			h := e.Handler()
			if strings.HasPrefix(c.target, "/v1/ingest/") {
				h = e.WebhookHandler()
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, oversizedRequest(http.MethodPost, c.target, 4*limit, declared))
			var env ErrorResponse
			_ = json.Unmarshal(rec.Body.Bytes(), &env)
			if rec.Code != c.status || env.Code != c.code {
				t.Errorf("%s declared=%v: %d %s, want %d %s", c.name, declared, rec.Code, rec.Body.String(), c.status, c.code)
			}
		}
	}
}
