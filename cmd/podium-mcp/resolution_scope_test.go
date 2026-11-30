package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/identity"
	"github.com/lennylabs/podium/pkg/sign"
)

// scopeTestToken returns an unsigned JWT whose payload carries the claims.
// The MCP server never verifies the token; it reads the issuer and subject to
// scope its resolution cache.
func scopeTestToken(t *testing.T, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"none"}`)) + "." + enc(payload) + "." + enc([]byte("sig"))
}

// scopeRegistry is a stub registry that serves team/secret to a request that
// carries a token naming alice and answers every other request as a registry
// that withholds it.
type scopeRegistry struct {
	ts    *httptest.Server
	calls atomic.Int32
}

func newScopeRegistry(t *testing.T) *scopeRegistry {
	t.Helper()
	body := loadArtifactJSON(t, map[string]any{
		"id": "team/secret", "type": "agent", "version": "1.0.0",
		"manifest_body": "acquisition plan", "frontmatter": "---\ntype: agent\nversion: 1.0.0\n---\n",
	})
	r := &scopeRegistry{}
	r.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.calls.Add(1)
		tok := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
		if claims, ok := tokenClaims(tok); ok && claims.Sub == "alice" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"registry.not_found","message":"artifact team/secret"}`))
	}))
	t.Cleanup(r.ts.Close)
	return r
}

// scopeServer builds a bridge through newServer over the shared cache
// directory, so the resolution-cache scope is wired as in the shipped binary.
func scopeServer(t *testing.T, registry, cacheDir, mode, token string) *mcpServer {
	t.Helper()
	srv, err := newServer(&config{
		registry: registry, cacheDir: cacheDir, cacheMode: mode, harness: "none",
		identityProvider: "injected-session-token", sessionToken: token,
		verifyPolicy: sign.PolicyNever, resolutionTTL: 30 * time.Second,
	})
	if err != nil {
		t.Fatalf("newServer: %v", err)
	}
	srv.http = &http.Client{}
	t.Cleanup(func() { _ = srv.resolutions.Close() })
	return srv
}

func servedBody(out any) (string, bool) {
	m, ok := out.(map[string]any)
	if !ok {
		return "", false
	}
	body, ok := m["manifest_body"].(string)
	return body, ok
}

// Spec: §6.5 (Resolution cache) — a resolution is scoped to the registry and
// the identity that resolved it. After alice loads an artifact that bob cannot
// see, a bridge that runs as bob over the same cache directory does not serve
// it from her resolution: offline-first asks the registry, which refuses bob,
// and the degraded-network fallback has nothing to serve. A new token for
// alice herself still hits her resolutions.
func TestResolutionCache_ScopedToIdentity(t *testing.T) {
	t.Setenv("PODIUM_SESSION_TOKEN", "")
	t.Setenv("PODIUM_SESSION_TOKEN_ENV", "")
	reg := newScopeRegistry(t)
	dir := t.TempDir()
	alice := scopeTestToken(t, map[string]any{"iss": "https://idp.acme.com", "sub": "alice", "exp": 4102444800})
	aliceRefreshed := scopeTestToken(t, map[string]any{"iss": "https://idp.acme.com", "sub": "alice", "exp": 4102448400})
	bob := scopeTestToken(t, map[string]any{"iss": "https://idp.acme.com", "sub": "bob", "exp": 4102444800})
	args := map[string]any{"id": "team/secret"}

	a := scopeServer(t, reg.ts.URL, dir, "offline-first", alice)
	if body, ok := servedBody(a.loadArtifact(args)); !ok || body != "acquisition plan" {
		t.Fatalf("alice's first load was not served: %v", a.loadArtifact(args))
	}
	_ = a.resolutions.Close()

	// alice with a refreshed token hits her own resolution offline.
	before := reg.calls.Load()
	a2 := scopeServer(t, reg.ts.URL, dir, "offline-first", aliceRefreshed)
	if body, ok := servedBody(a2.loadArtifact(args)); !ok || body != "acquisition plan" {
		t.Errorf("alice's refreshed token missed her own resolution")
	}
	if reg.calls.Load() != before {
		t.Errorf("alice's refreshed token called the registry; offline-first should serve her cached resolution")
	}
	_ = a2.resolutions.Close()

	// bob over the same cache directory, offline-first: the registry decides.
	b := scopeServer(t, reg.ts.URL, dir, "offline-first", bob)
	before = reg.calls.Load()
	out := b.loadArtifact(args)
	if body, ok := servedBody(out); ok {
		t.Errorf("bob was served alice's cached artifact in offline-first: %q", body)
	}
	if reg.calls.Load() == before {
		t.Errorf("bob's load made no registry call; it was answered from alice's resolution: %v", out)
	}
	_ = b.resolutions.Close()

	// bob with the registry unreachable: the degraded-network fallback has no
	// resolution of his to serve.
	reg.ts.Close()
	b2 := scopeServer(t, reg.ts.URL, dir, "always-revalidate", bob)
	if body, ok := servedBody(b2.loadArtifact(args)); ok {
		t.Errorf("bob was served alice's cached artifact by the degraded-network fallback: %q", body)
	}
	_ = b2.resolutions.Close()

	// bob in offline-only never reaches a registry and finds nothing.
	b3 := scopeServer(t, reg.ts.URL, dir, "offline-only", bob)
	if body, ok := servedBody(b3.loadArtifact(args)); ok {
		t.Errorf("bob was served alice's cached artifact in offline-only: %q", body)
	}
}

// Spec: §6.5 (Resolution cache) — the scope carries the registry: a
// resolution recorded against one registry URL is a miss against another
// that shares the cache directory, even for the same identity.
func TestResolutionCache_ScopedToRegistry(t *testing.T) {
	t.Setenv("PODIUM_SESSION_TOKEN", "")
	t.Setenv("PODIUM_SESSION_TOKEN_ENV", "")
	reg := newScopeRegistry(t)
	other := newScopeRegistry(t)
	dir := t.TempDir()
	alice := scopeTestToken(t, map[string]any{"iss": "https://idp.acme.com", "sub": "alice"})
	args := map[string]any{"id": "team/secret"}

	a := scopeServer(t, reg.ts.URL, dir, "offline-first", alice)
	if _, ok := servedBody(a.loadArtifact(args)); !ok {
		t.Fatal("alice's first load was not served")
	}
	_ = a.resolutions.Close()
	other.ts.Close()
	b := scopeServer(t, other.ts.URL, dir, "offline-only", alice)
	if body, ok := servedBody(b.loadArtifact(args)); ok {
		t.Errorf("a resolution of one registry was served for another: %q", body)
	}
}

// Spec: §6.5 (Resolution cache) — the scope is read from the credential's
// issuer, subject, and organization claims, so a refreshed token keeps it; a
// credential that is not a JWT is scoped by its own digest, and no credential
// has a scope of its own.
func TestCredentialScope(t *testing.T) {
	t.Parallel()
	base := map[string]any{"iss": "https://idp.acme.com", "sub": "alice", "exp": 1}
	same := map[string]any{"iss": "https://idp.acme.com", "sub": "alice", "exp": 2}
	org := map[string]any{"iss": "https://idp.acme.com", "sub": "alice", "org_id": "acme"}
	iss := map[string]any{"iss": "https://other.example", "sub": "alice"}
	s := func(tok string) string { return credentialScope(tok) }
	if s(scopeTestToken(t, base)) != s(scopeTestToken(t, same)) {
		t.Error("a refreshed token changed the scope")
	}
	for name, c := range map[string]map[string]any{"org": org, "issuer": iss} {
		if s(scopeTestToken(t, base)) == s(scopeTestToken(t, c)) {
			t.Errorf("a token with another %s kept the scope", name)
		}
	}
	if s("opaque-a") == s("opaque-b") || s("opaque-a") != credentialScope("opaque-"+"a") {
		t.Error("opaque tokens are not scoped by their digest")
	}
	if s("") == s("opaque-a") || s("") != "anonymous" {
		t.Errorf("no credential scope = %q", s(""))
	}
	if s(scopeTestToken(t, map[string]any{"exp": 1})) == s(scopeTestToken(t, map[string]any{"exp": 2})) {
		t.Error("a JWT with no subject is not scoped by its digest")
	}
}

// Spec: §6.5 (Resolution cache) — under oauth-device-code the scope reads the
// keychain token without starting the device flow, so a cache-only load stays
// offline; a missing token or store scopes the call as anonymous, and two
// accounts in the keychain scope apart.
func TestStoredCredential_DeviceCode(t *testing.T) {
	t.Parallel()
	cfg := &config{identityProvider: "oauth-device-code", oauthAuthEndpoint: "https://idp.acme.com/device", registry: "https://reg.acme.com"}
	s := newTestServer(t, cfg)
	s.tokens = nil
	if got := s.storedCredential(); got != "" {
		t.Errorf("no token store: credential %q", got)
	}
	store := identity.NewMemoryStore()
	s.tokens = store
	if got := s.storedCredential(); got != "" {
		t.Errorf("empty token store: credential %q", got)
	}
	empty := s.resolutionScope()
	alice := scopeTestToken(t, map[string]any{"iss": "https://idp.acme.com", "sub": "alice", "exp": 1})
	_ = store.Save("https://reg.acme.com", alice)
	if got := s.storedCredential(); got != alice {
		t.Errorf("credential = %q, want the expired keychain token, read without a refresh", got)
	}
	aliceScope := s.resolutionScope()
	_ = store.Save("https://reg.acme.com", scopeTestToken(t, map[string]any{"iss": "https://idp.acme.com", "sub": "bob"}))
	if bobScope := s.resolutionScope(); bobScope == aliceScope || aliceScope == empty || len(aliceScope) != 32 {
		t.Errorf("scopes: anonymous %q, alice %q, bob %q", empty, aliceScope, bobScope)
	}
}
