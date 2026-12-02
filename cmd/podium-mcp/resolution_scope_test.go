package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/revmark"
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
		if payload, ok := decodeJWTPayload(tok); ok && strings.Contains(string(payload), `"sub":"alice"`) {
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
	base := map[string]any{"iss": "https://idp.acme.com", "sub": "alice", "email": "alice@acme.com", "groups": []string{"eng"},
		"exp": 1, "iat": 1, "nbf": 1, "jti": "a", "auth_time": 1, "nonce": "n", "at_hash": "h", "c_hash": "c", "uti": "u", "rh": "r", "aio": "o"}
	same := map[string]any{"iss": "https://idp.acme.com", "sub": "alice", "email": "alice@acme.com", "groups": []string{"eng"},
		"exp": 2, "iat": 2, "nbf": 2, "jti": "b", "auth_time": 2, "nonce": "m", "at_hash": "i", "c_hash": "d", "uti": "v", "rh": "s", "aio": "p"}
	with := func(k string, v any) map[string]any {
		out := map[string]any{}
		for key, val := range base {
			out[key] = val
		}
		out[k] = v
		return out
	}
	s := func(tok string) string { return credentialScope(tok) }
	if s(scopeTestToken(t, base)) != s(scopeTestToken(t, same)) {
		t.Error("a refreshed token, which differs only in the claims that change on refresh, changed the scope")
	}
	for name, c := range map[string]map[string]any{
		"organization": with("org_id", "acme"),
		"issuer":       with("iss", "https://other.example"),
		"email":        with("email", "bob@acme.com"),
		"read scope":   with("scope", "podium:read:finance/*"),
		"groups":       with("groups", []string{"eng", "m-and-a"}),
	} {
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
	if s("a.%%%.c") != credentialScope("a.%%%.c") || s("a.%%%.c") == s("a.%%%.d") {
		t.Error("a token whose payload does not decode is not scoped by its digest")
	}
	notObject := "e30." + base64.RawURLEncoding.EncodeToString([]byte(`["x"]`)) + ".sig"
	if !strings.HasPrefix(s(notObject), "opaque") {
		t.Errorf("a JWT whose payload is not an object scoped as %q, want its digest", s(notObject))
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
	if got, ok := s.storedCredential(); got != "" || !ok {
		t.Errorf("no token store: credential %q, %v", got, ok)
	}
	store := identity.NewMemoryStore()
	s.tokens = store
	if got, ok := s.storedCredential(); got != "" || !ok {
		t.Errorf("empty token store: credential %q, %v", got, ok)
	}
	empty, _ := s.lookupScope()
	alice := scopeTestToken(t, map[string]any{"iss": "https://idp.acme.com", "sub": "alice", "exp": 1})
	_ = store.Save("https://reg.acme.com", alice)
	if got, ok := s.storedCredential(); got != alice || !ok {
		t.Errorf("credential = %q, want the expired keychain token, read without a refresh", got)
	}
	aliceScope, _ := s.lookupScope()
	_ = store.Save("https://reg.acme.com", scopeTestToken(t, map[string]any{"iss": "https://idp.acme.com", "sub": "bob"}))
	if bobScope, _ := s.lookupScope(); bobScope == aliceScope || aliceScope == empty || len(aliceScope) != 32 {
		t.Errorf("scopes: anonymous %q, alice %q, bob %q", empty, aliceScope, bobScope)
	}
}

// review316Registry serves team/secret only to a token that is not narrowed by
// a read scope and whose email is alice@acme.com; onServe runs before it
// answers.
func review316Registry(t *testing.T, onServe func()) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	body := loadArtifactJSON(t, map[string]any{
		"id": "team/secret", "type": "agent", "version": "1.0.0",
		"manifest_body": "acquisition plan", "frontmatter": "---\ntype: agent\nversion: 1.0.0\n---\n",
	})
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		payload, _ := decodeJWTPayload(strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "))
		p := string(payload)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(p, `"alice@acme.com"`) && !strings.Contains(p, `"scope"`) {
			if onServe != nil {
				onServe()
			}
			_, _ = w.Write([]byte(body))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"registry.not_found","message":"artifact team/secret"}`))
	}))
	t.Cleanup(ts.Close)
	return ts, &calls
}

// Spec: §6.5 (Resolution cache) — the identity in the scope covers every
// claim that does not change on refresh, so a token narrowed by a read scope,
// and a token that names another user by email under a shared subject, each
// miss the resolutions a full token of alice recorded, and offline-first asks
// the registry, which refuses them.
func TestResolutionCache_ScopeCoversEveryStableClaim(t *testing.T) {
	t.Setenv("PODIUM_SESSION_TOKEN", "")
	t.Setenv("PODIUM_SESSION_TOKEN_ENV", "")
	args := map[string]any{"id": "team/secret"}
	for name, c := range map[string]struct{ first, second map[string]any }{
		"narrowed read scope": {
			first:  map[string]any{"iss": "https://idp.acme.com", "sub": "alice", "email": "alice@acme.com"},
			second: map[string]any{"iss": "https://idp.acme.com", "sub": "alice", "email": "alice@acme.com", "scope": "podium:read:finance/*"},
		},
		"another email under a shared subject": {
			first:  map[string]any{"iss": "https://idp.acme.com", "sub": "agent-runtime", "email": "alice@acme.com"},
			second: map[string]any{"iss": "https://idp.acme.com", "sub": "agent-runtime", "email": "bob@acme.com"},
		},
	} {
		ts, calls := review316Registry(t, nil)
		dir := t.TempDir()
		a := scopeServer(t, ts.URL, dir, "offline-first", scopeTestToken(t, c.first))
		if _, ok := servedBody(a.loadArtifact(args)); !ok {
			t.Fatalf("%s: the first token's load was not served", name)
		}
		_ = a.resolutions.Close()
		before := calls.Load()
		b := scopeServer(t, ts.URL, dir, "offline-first", scopeTestToken(t, c.second))
		if body, ok := servedBody(b.loadArtifact(args)); ok || calls.Load() == before {
			t.Errorf("%s: served %q from the first token's resolution with %d registry calls", name, body, calls.Load()-before)
		}
		_ = b.resolutions.Close()
	}
}

// Spec: §6.5 (Resolution cache) — a resolution is recorded under the scope of
// the credential the registry call sent, not of a credential read after the
// call: when the token file rotates from alice to bob while the registry
// answers alice, the answer is recorded for alice, and bob's next load in the
// same process asks the registry.
func TestResolutionCache_WriteScopeIsTheSentCredential(t *testing.T) {
	t.Setenv("PODIUM_SESSION_TOKEN", "")
	t.Setenv("PODIUM_SESSION_TOKEN_ENV", "")
	dir := t.TempDir()
	tokFile := filepath.Join(t.TempDir(), "token")
	alice := scopeTestToken(t, map[string]any{"iss": "https://idp.acme.com", "sub": "alice", "email": "alice@acme.com"})
	bob := scopeTestToken(t, map[string]any{"iss": "https://idp.acme.com", "sub": "bob", "email": "bob@acme.com"})
	if err := os.WriteFile(tokFile, []byte(alice), 0o600); err != nil {
		t.Fatal(err)
	}
	ts, calls := review316Registry(t, func() { _ = os.WriteFile(tokFile, []byte(bob), 0o600) })
	srv, err := newServer(&config{
		registry: ts.URL, cacheDir: dir, cacheMode: "offline-first", harness: "none",
		identityProvider: "injected-session-token", sessionTokenFile: tokFile,
		verifyPolicy: sign.PolicyNever, resolutionTTL: 30 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.http = &http.Client{}
	t.Cleanup(func() { _ = srv.resolutions.Close() })
	args := map[string]any{"id": "team/secret"}
	if _, ok := servedBody(srv.loadArtifact(args)); !ok {
		t.Fatal("alice's load was not served")
	}
	before := calls.Load()
	if body, ok := servedBody(srv.loadArtifact(args)); ok || calls.Load() == before {
		t.Errorf("after the token file rotated to bob, bob was served %q with %d registry calls", body, calls.Load()-before)
	}
	// alice's own resolution is intact: with her token back, offline-first
	// serves it without a registry call.
	if err := os.WriteFile(tokFile, []byte(alice), 0o600); err != nil {
		t.Fatal(err)
	}
	before = calls.Load()
	if _, ok := servedBody(srv.loadArtifact(args)); !ok || calls.Load() != before {
		t.Errorf("alice's resolution was not recorded under her scope: %d registry calls", calls.Load()-before)
	}
}

// failingTokenStore fails every keychain read with an error other than a
// missing entry.
type failingTokenStore struct{ identity.TokenStore }

func (failingTokenStore) Load(string) (string, error) { return "", errors.New("keychain locked") }

// Spec: §6.5 (Resolution cache) — when the credential cannot be read, as when
// the keychain refuses the read, the lookup scope is unknown and every lookup
// misses, so the call is never answered from the anonymous scope's entries.
func TestStoredCredential_UnreadableCredentialMisses(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := newTestServer(t, &config{identityProvider: "oauth-device-code", oauthAuthEndpoint: "https://idp.acme.com/device",
		registry: "https://reg.acme.com", cacheDir: dir})
	s.resolutions = newResolutionCache(dir)
	t.Cleanup(func() { _ = s.resolutions.Close() })
	s.resolutions.scope, s.resolutions.scopeOf = s.lookupScope, s.scopeForCredential
	s.tokens = identity.NewMemoryStore()
	if _, ok := s.storedCredential(); !ok {
		t.Fatal("an empty keychain is no credential to read, which is the anonymous scope")
	}
	s.resolutions.putVersionIn(s.scopeForCredential(""), "team/x", false, revmark.ReservedLayer, "1.0.0", "sha256:x", nil, time.Now())
	if _, hit := s.resolutions.Resolve("team/x", "1.0.0", time.Now(), 0, true); !hit {
		t.Fatal("control: the anonymous scope's entry is not found by an anonymous lookup")
	}
	s.tokens = failingTokenStore{}
	if _, ok := s.storedCredential(); ok {
		t.Error("a keychain read that failed reported a credential")
	}
	if _, hit := s.resolutions.Resolve("team/x", "1.0.0", time.Now(), 0, true); hit {
		t.Error("a lookup whose credential could not be read was answered from the anonymous scope")
	}
	s.resolutions.PutVersion("team/y", "1.0.0", "sha256:y", time.Now())
	s.tokens = identity.NewMemoryStore()
	if _, hit := s.resolutions.Resolve("team/y", "1.0.0", time.Now(), 0, true); hit {
		t.Error("a write whose credential could not be read was recorded under the anonymous scope")
	}
}
