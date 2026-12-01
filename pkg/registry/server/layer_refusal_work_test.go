package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/layer/webhook"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §7.3.1 (Write refusals for a layer the caller cannot see) — a write
// that names no layer costs the lookups a withheld layer with a group entry
// costs: one admin check and one group resolution, on every write route that
// names a stored layer.
func TestLayerWrites_MissingIDCostsTheLookupsOfAHiddenLayer(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []store.LayerConfig{
		{TenantID: "t", ID: "hidden", SourceType: "local", LocalPath: "/tmp/x", Groups: []string{"m-and-a"}},
		{TenantID: "t", ID: "hidden-gone", SourceType: "local", LocalPath: "/tmp/x", Groups: []string{"m-and-a"}},
	} {
		if err := st.PutLayerConfig(ctx, cfg); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.DeleteLayerConfig(ctx, "t", "hidden-gone"); err != nil {
		t.Fatal(err)
	}
	var admin, groups atomic.Int32
	e := NewLayerEndpoint(st, "t", NewModeTracker()).
		WithIdentityResolver(func(*http.Request) (layer.Identity, error) {
			return layer.Identity{Sub: "bob", IsAuthenticated: true}, nil
		}).
		WithAdminAuth(func(*http.Request) error { admin.Add(1); return ErrAdminRequired }).
		WithGroupResolver(func(context.Context, string, string) []string { groups.Add(1); return nil })
	h := e.Handler()
	type route struct {
		name, method string
		path         func(id string) string
		body         func(id string) string
	}
	routes := []route{
		{"unregister", http.MethodDelete, func(id string) string { return "/v1/layers?id=" + id }, nil},
		{"update", http.MethodPut, func(id string) string { return "/v1/layers/update?id=" + id }, func(string) string { return `{"ref":"main"}` }},
		{"reingest", http.MethodPost, func(id string) string { return "/v1/layers/reingest?id=" + id }, nil},
		{"reorder", http.MethodPost, func(string) string { return "/v1/layers/reorder" }, func(id string) string { return `{"order":["` + id + `"]}` }},
		{"restore", http.MethodPost, func(id string) string { return "/v1/layers/restore?id=" + id }, nil},
	}
	for _, rt := range routes {
		hiddenID := "hidden"
		if rt.name == "restore" {
			hiddenID = "hidden-gone"
		}
		work := func(id string) (int, int32, int32) {
			admin.Store(0)
			groups.Store(0)
			var body *strings.Reader
			if rt.body != nil {
				body = strings.NewReader(rt.body(id))
			} else {
				body = strings.NewReader("")
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(rt.method, rt.path(id), body))
			return rec.Code, admin.Load(), groups.Load()
		}
		hs, ha, hg := work(hiddenID)
		ms, ma, mg := work("no-such")
		if hs != http.StatusNotFound || ms != http.StatusNotFound {
			t.Fatalf("%s: statuses %d and %d, want 404", rt.name, hs, ms)
		}
		if ha != ma || hg != mg || ma != 1 || mg != 1 {
			t.Errorf("%s: hidden layer cost %d admin and %d group lookups, missing ID %d and %d; want 1 and 1 for both",
				rt.name, ha, hg, ma, mg)
		}
	}
}

// failingLayerStore fails every layer read with a store error.
type failingLayerStore struct{ store.Store }

var errLayerStore = errors.New("dial tcp 10.0.0.5:5432: connection refused")

func (failingLayerStore) GetLayerConfig(context.Context, string, string) (store.LayerConfig, error) {
	return store.LayerConfig{}, errLayerStore
}

// Spec: §7.3.1 (Write refusals for a layer the caller cannot see, Inbound
// webhook refusals) — a store failure while the layer is read answers 500
// registry.unavailable on update, unregister, reingest, and the webhook route,
// and is never reported as a missing layer.
func TestLayerWrites_StoreFailureIsUnavailable(t *testing.T) {
	t.Parallel()
	mem := store.NewMemory()
	if err := mem.CreateTenant(context.Background(), store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	e := NewLayerEndpoint(failingLayerStore{mem}, "t", NewModeTracker())
	for _, c := range []struct {
		name, method, path, body string
		h                        http.Handler
	}{
		{"update", http.MethodPut, "/v1/layers/update?id=x", `{"ref":"main"}`, e.Handler()},
		{"unregister", http.MethodDelete, "/v1/layers?id=x", "", e.Handler()},
		{"reingest", http.MethodPost, "/v1/layers/reingest?id=x", "", e.Handler()},
		{"webhook", http.MethodPost, "/v1/ingest/webhook/x", "{}", e.WebhookHandler()},
	} {
		rec := httptest.NewRecorder()
		c.h.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, strings.NewReader(c.body)))
		if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), `"registry.unavailable"`) {
			t.Errorf("%s: %d %s, want 500 registry.unavailable", c.name, rec.Code, rec.Body.String())
		}
	}
}

// countForgeHashes counts the body hashes countForge computes.
var countForgeHashes atomic.Int32

// countForge is a provider registered for the test that declares
// webhook.ConstantWork and hashes the body exactly once per check, counting
// each hash, so the test counts the provider's own HMAC work too.
type countForge struct{}

func (countForge) ID() string    { return "count-forge" }
func (countForge) ConstantWork() {}
func (countForge) Verify(body []byte, signature, secret string) error {
	countForgeHashes.Add(1)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	if signature == "" || !hmac.Equal([]byte(signature), mac.Sum(nil)) {
		return webhook.ErrInvalidSignature
	}
	return nil
}

// plainForge is a registered provider that declares no constant work.
type plainForge struct{}

func (plainForge) ID() string                         { return "plain-forge" }
func (plainForge) Verify(_ []byte, _, _ string) error { return webhook.ErrInvalidSignature }

// Spec: §7.3.1 (Inbound webhook refusals) — every delivery costs two HMAC
// computations over the whole body, counting the provider's own: two under
// the placeholder secret for a missing layer, a local layer, an unregistered
// provider, and a provider that declares no constant work; one under the
// placeholder secret and the provider's single hash for a built-in provider,
// whatever its secret state (the webhook package pins that each built-in
// hashes exactly once), and for the counting provider, whose hash the test
// counts directly.
func TestWebhook_EveryDeliveryCostsTheSameHMACs(t *testing.T) {
	for _, p := range []webhook.Provider{countForge{}, plainForge{}} {
		if _, ok := webhook.Default.Get(p.ID()); !ok {
			if err := webhook.Default.Register(p); err != nil {
				t.Fatal(err)
			}
		}
	}
	st := store.NewMemory()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []store.LayerConfig{
		{TenantID: "t", ID: "gh", SourceType: "git", GitProvider: "github", WebhookSecret: "gh-secret"},
		{TenantID: "t", ID: "gl", SourceType: "git", GitProvider: "gitlab", WebhookSecret: "gl-secret"},
		{TenantID: "t", ID: "bb", SourceType: "git", GitProvider: "bitbucket", WebhookSecret: "bb-secret"},
		{TenantID: "t", ID: "unknown", SourceType: "git", GitProvider: "no-such-forge", WebhookSecret: "s"},
		{TenantID: "t", ID: "nosecret", SourceType: "git", GitProvider: "github"},
		{TenantID: "t", ID: "cf", SourceType: "git", GitProvider: "count-forge", WebhookSecret: "cf-secret"},
		{TenantID: "t", ID: "cf-nosecret", SourceType: "git", GitProvider: "count-forge"},
		{TenantID: "t", ID: "plain", SourceType: "git", GitProvider: "plain-forge", WebhookSecret: "s"},
		{TenantID: "t", ID: "loc", SourceType: "local", LocalPath: "/tmp/x"},
	} {
		if err := st.PutLayerConfig(ctx, cfg); err != nil {
			t.Fatal(err)
		}
	}
	e := NewLayerEndpoint(st, "t", NewModeTracker())
	var placeholder atomic.Int32
	inner := e.webhookMAC
	e.webhookMAC = func(body []byte) {
		placeholder.Add(1)
		inner(body)
	}
	h := e.WebhookHandler()
	body := bytes.Repeat([]byte("a"), 4096)
	builtIn := map[string]bool{"gh": true, "gl": true, "bb": true, "nosecret": true}
	for _, id := range []string{"no-such", "loc", "gh", "gl", "bb", "unknown", "nosecret", "cf", "cf-nosecret", "plain"} {
		placeholder.Store(0)
		countForgeHashes.Store(0)
		req := httptest.NewRequest(http.MethodPost, "/v1/ingest/webhook/"+id, bytes.NewReader(body))
		req.Header.Set("X-Hub-Signature-256", "sha256="+strings.Repeat("0", 64))
		req.Header.Set("X-Gitlab-Token", "wrong")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", id, rec.Code)
		}
		provider := countForgeHashes.Load()
		if builtIn[id] {
			provider = 1
		}
		if total := placeholder.Load() + provider; total != 2 {
			t.Errorf("%s: %d placeholder and %d provider hashes, want 2 in all", id, placeholder.Load(), provider)
		}
	}
}

// Spec: §7.3.1 (Write refusals for a layer the caller cannot see) — the
// placeholder layer of a missing ID is evaluated without the caller's own
// groups, so a caller whose identity names the placeholder group still costs
// one group lookup on a missing ID, as on a withheld layer with a group entry.
func TestLayerWrites_PlaceholderIgnoresTheCallersGroups(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "hidden", SourceType: "local",
		LocalPath: "/tmp/x", Groups: []string{"m-and-a"}}); err != nil {
		t.Fatal(err)
	}
	var groups atomic.Int32
	e := NewLayerEndpoint(st, "t", NewModeTracker()).
		WithIdentityResolver(func(*http.Request) (layer.Identity, error) {
			return layer.Identity{Sub: "bob", IsAuthenticated: true, Groups: []string{placeholderGroup}}, nil
		}).
		WithAdminAuth(func(*http.Request) error { return ErrAdminRequired }).
		WithGroupResolver(func(context.Context, string, string) []string { groups.Add(1); return nil })
	h := e.Handler()
	lookups := func(id string) (int, int32) {
		groups.Store(0)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/v1/layers?id="+id, nil))
		return rec.Code, groups.Load()
	}
	hs, hg := lookups("hidden")
	ms, mg := lookups("no-such")
	if hs != http.StatusNotFound || ms != http.StatusNotFound || hg != 1 || mg != 1 {
		t.Errorf("hidden layer: %d with %d group lookups; missing ID: %d with %d; want 404 with 1 for both", hs, hg, ms, mg)
	}
}

// Spec: §7.3.1 (Inbound webhook refusals) — a github layer accepts only the
// sha256 signature in X-Hub-Signature-256: a delivery signed correctly with
// sha1 in the legacy X-Hub-Signature header, or with a sha1 value in the
// sha256 header, gets the same 401 as a delivery naming no layer, and the
// sha256 signature is accepted.
func TestWebhook_GithubRefusesSha1(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "gh", SourceType: "git", GitProvider: "github",
		WebhookSecret: "gh-secret", Repo: "https://github.com/acme/x.git"}); err != nil {
		t.Fatal(err)
	}
	h := NewLayerEndpoint(st, "t", NewModeTracker()).WebhookHandler()
	body := []byte(`{"ref":"refs/heads/main"}`)
	mac := hmac.New(sha1.New, []byte("gh-secret"))
	_, _ = mac.Write(body)
	sha1Sig := "sha1=" + hex.EncodeToString(mac.Sum(nil))
	deliver := func(id string, hdr map[string]string) (int, string) {
		req := httptest.NewRequest(http.MethodPost, "/v1/ingest/webhook/"+id, bytes.NewReader(body))
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	_, missing := deliver("no-such", map[string]string{"X-Hub-Signature": sha1Sig})
	for name, hdr := range map[string]map[string]string{
		"legacy header": {"X-Hub-Signature": sha1Sig},
		"sha1 value":    {"X-Hub-Signature-256": sha1Sig},
	} {
		if status, body := deliver("gh", hdr); status != http.StatusUnauthorized || body != missing {
			t.Errorf("%s: %d %s, want the 401 a missing layer gets", name, status, body)
		}
	}
	sig, err := webhook.Sign("github", body, "gh-secret")
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := deliver("gh", map[string]string{"X-Hub-Signature-256": sig}); status == http.StatusUnauthorized {
		t.Error("a correct sha256 delivery was refused")
	}
}

// shaForgeAlgorithms records the digest size of every hash shaForge computes.
var shaForgeAlgorithms struct {
	sync.Mutex
	sizes []int
}

// shaForge is a GitHub-style plugin provider that declares ConstantWork and
// hashes the body once, with SHA-1 when the signature it receives says sha1=
// and with SHA-256 otherwise, recording the algorithm of each hash.
type shaForge struct{}

func (shaForge) ID() string    { return "sha-forge" }
func (shaForge) ConstantWork() {}
func (shaForge) Verify(body []byte, signature, secret string) error {
	h := sha256.New
	if strings.HasPrefix(signature, "sha1=") {
		h = sha1.New
	}
	mac := hmac.New(h, []byte(secret))
	_, _ = mac.Write(body)
	shaForgeAlgorithms.Lock()
	shaForgeAlgorithms.sizes = append(shaForgeAlgorithms.sizes, mac.Size())
	shaForgeAlgorithms.Unlock()
	return webhook.ErrInvalidSignature
}

// Spec: §7.3.1 (Inbound webhook refusals) — a plugin layer whose provider
// declares ConstantWork costs the same as a missing ID, counting both the
// number of hashes and their algorithm: two HMAC-SHA256 computations. The
// registry reads a custom provider's signature from X-Hub-Signature-256
// alone, so a delivery that carries a sha1= value in the legacy
// X-Hub-Signature header cannot steer the provider's check to SHA-1.
func TestWebhook_ConstantWorkPluginCostsAsMissingID(t *testing.T) {
	if _, ok := webhook.Default.Get("sha-forge"); !ok {
		if err := webhook.Default.Register(shaForge{}); err != nil {
			t.Fatal(err)
		}
	}
	st := store.NewMemory()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "plugin", SourceType: "git",
		GitProvider: "sha-forge", WebhookSecret: "s"}); err != nil {
		t.Fatal(err)
	}
	e := NewLayerEndpoint(st, "t", NewModeTracker())
	var placeholder atomic.Int32
	inner := e.webhookMAC
	e.webhookMAC = func(body []byte) {
		placeholder.Add(1)
		inner(body)
	}
	h := e.WebhookHandler()
	body := bytes.Repeat([]byte("a"), 4096)
	// cost returns the digest sizes of every hash a delivery costs; the
	// placeholder hash is HMAC-SHA256.
	cost := func(id string, hdr map[string]string) []int {
		placeholder.Store(0)
		shaForgeAlgorithms.Lock()
		shaForgeAlgorithms.sizes = nil
		shaForgeAlgorithms.Unlock()
		req := httptest.NewRequest(http.MethodPost, "/v1/ingest/webhook/"+id, bytes.NewReader(body))
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		h.ServeHTTP(httptest.NewRecorder(), req)
		var out []int
		for i := int32(0); i < placeholder.Load(); i++ {
			out = append(out, sha256.Size)
		}
		shaForgeAlgorithms.Lock()
		out = append(out, shaForgeAlgorithms.sizes...)
		shaForgeAlgorithms.Unlock()
		return out
	}
	want := fmt.Sprint([]int{sha256.Size, sha256.Size})
	for name, c := range map[string]struct {
		id  string
		hdr map[string]string
	}{
		"missing ID":            {"no-such", map[string]string{"X-Hub-Signature": "sha1=" + strings.Repeat("0", 40)}},
		"plugin, legacy header": {"plugin", map[string]string{"X-Hub-Signature": "sha1=" + strings.Repeat("0", 40)}},
		"plugin, sha256 header": {"plugin", map[string]string{"X-Hub-Signature-256": "sha256=" + strings.Repeat("0", 64)}},
	} {
		if got := fmt.Sprint(cost(c.id, c.hdr)); got != want {
			t.Errorf("%s: hash digest sizes %s, want %s (two HMAC-SHA256)", name, got, want)
		}
	}
}
