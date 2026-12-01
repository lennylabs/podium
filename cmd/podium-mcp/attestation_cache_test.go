package main

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/identity"
)

// tokenSub returns the sub claim of the bearer JWT req carries, "" for none.
func tokenSub(req *http.Request) string {
	payload, ok := decodeJWTPayload(sentCredential(req))
	if !ok {
		return ""
	}
	for _, sub := range []string{"alice", "bob"} {
		if strings.Contains(string(payload), `"sub":"`+sub+`"`) {
			return sub
		}
	}
	return ""
}

// withholdingFront serves r through a proxy that answers a bundle request
// whose credential does not name alice with the registry's not-found answer,
// as a registry does for a caller who cannot see a version the bundle names
// (§7.3.5). It counts the bundle requests each subject sends.
func withholdingFront(t *testing.T, r *attestRegistry) (string, map[string]*atomic.Int64) {
	t.Helper()
	target, err := url.Parse(r.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	hits := map[string]*atomic.Int64{"alice": {}, "bob": {}, "": {}}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasPrefix(req.URL.Path, "/v1/attestations/") {
			sub := tokenSub(req)
			hits[sub].Add(1)
			if sub != "alice" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"code":"registry.not_found","message":"not found"}`))
				return
			}
		}
		proxy.ServeHTTP(w, req)
	}))
	t.Cleanup(front.Close)
	return front.URL, hits
}

// asIdentity points s at registry and gives it the injected session token
// tok, then rebuilds its checker so the bundle source uses both.
func asIdentity(s *mcpServer, registry, tok string) *mcpServer {
	s.cfg.registry = registry
	s.cfg.identityProvider = "injected-session-token"
	s.cfg.sessionToken = tok
	s.checker = s.newAttestationChecker()
	return s
}

// Spec: §6.5 (Attestation cache), §4.7.11 (Attestation check, step 8),
// §7.3.5 — the attestation cache is scoped to the identity that fetched a
// bundle. After alice's load caches the bundle, a server that runs as bob over
// the same cache directory does not verify from alice's copy: it fetches the
// bundle under bob's credential, the registry withholds it, and bob's load is
// refused under require. A refreshed token of alice still reads her copy.
// Matrix: §6.10 (materialize.attestation_missing)
func TestAttestMCP_BundleCacheScopedToIdentity(t *testing.T) {
	t.Setenv("PODIUM_SESSION_TOKEN", "")
	t.Setenv("PODIUM_SESSION_TOKEN_ENV", "")
	r := newAttestRegistry(t)
	front, hits := withholdingFront(t, r)
	e := newConsumerEnv(t)
	requirePolicy(t, e, r, "require", sh.DefaultSAN)
	a := e.mustLoad(t)
	cacheDir := t.TempDir()
	claims := func(sub string, exp int64) map[string]any {
		return map[string]any{"iss": "https://idp.acme.com", "sub": sub, "exp": exp}
	}
	alice := scopeTestToken(t, claims("alice", 1))
	bob := scopeTestToken(t, claims("bob", 1))

	sa := asIdentity(attestServer(t, r, a, cacheDir, "always-revalidate"), front, alice)
	wantDelivered(t, sa.loadArtifact(map[string]any{"id": "finance/pay", "version": "1.0.0"}), "finance/pay")
	if hits["alice"].Load() != 1 {
		t.Fatalf("alice's load fetched the bundle %d times, want 1", hits["alice"].Load())
	}
	// One process at a time holds the index DB of a cache directory.
	_ = sa.resolutions.Close()

	sb := asIdentity(attestServer(t, r, a, cacheDir, "always-revalidate"), front, bob)
	wantRefusal(t, sb.loadArtifact(map[string]any{"id": "finance/pay", "version": "1.0.0"}), attest.CodeAttestationMissing, "")
	if hits["bob"].Load() == 0 {
		t.Error("bob's check did not ask the registry for the bundle; it read alice's cached copy")
	}
	_ = sb.resolutions.Close()

	refreshed := scopeTestToken(t, claims("alice", 2))
	sr := asIdentity(attestServer(t, r, a, cacheDir, "always-revalidate"), front, refreshed)
	wantDelivered(t, sr.loadArtifact(map[string]any{"id": "finance/pay", "version": "1.0.0"}), "finance/pay")
	if hits["alice"].Load() != 1 {
		t.Errorf("a refreshed token of alice fetched the bundle again: %d fetches", hits["alice"].Load())
	}
}

// bundleRegistry is a stub bundle endpoint that serves bundle to a credential
// naming alice and answers every other request as a registry that withholds
// it. onServe, when set, runs before it answers alice.
func bundleRegistry(t *testing.T, bundle []byte, onServe func()) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var calls atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if tokenSub(req) != "alice" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"registry.not_found","message":"not found"}`))
			return
		}
		if onServe != nil {
			onServe()
		}
		_, _ = w.Write([]byte(`{"bundle":"` + base64.StdEncoding.EncodeToString(bundle) + `"}`))
	}))
	t.Cleanup(ts.Close)
	return ts, &calls
}

// bundleServer is a server for the bundle-source tests: its checker fetches
// from registry under cfg's credential, with the cache under cacheDir ("" for
// the in-memory cache) in mode.
func bundleServer(t *testing.T, cfg *config) *mcpServer {
	t.Helper()
	s := newTestServer(t, cfg)
	s.checker = s.newAttestationChecker()
	return s
}

// Spec: §6.5 (Attestation cache) — a bundle one identity fetched is not used
// for another identity's lookup, in always-revalidate, in offline-only, and in
// the in-memory cache of a server whose token rotates. Bob's lookup asks the
// registry, which withholds the bundle, or under offline-only finds nothing.
func TestScopedBundles_AnotherIdentityMisses(t *testing.T) {
	t.Setenv("PODIUM_SESSION_TOKEN", "")
	t.Setenv("PODIUM_SESSION_TOKEN_ENV", "")
	bundle := []byte("bundle bytes of alice's layer")
	digest := attest.AttestationDigest(bundle)
	ts, calls := bundleRegistry(t, bundle, nil)
	alice := scopeTestToken(t, map[string]any{"iss": "https://idp.acme.com", "sub": "alice"})
	bob := scopeTestToken(t, map[string]any{"iss": "https://idp.acme.com", "sub": "bob"})
	dir := t.TempDir()
	cfg := func(mode, tok string) *config {
		return &config{registry: ts.URL, cacheDir: dir, cacheMode: mode,
			identityProvider: "injected-session-token", sessionToken: tok}
	}

	if b, err := bundleServer(t, cfg("always-revalidate", alice)).checker.Bundles.Bundle(t.Context(), digest); err != nil || string(b) != string(bundle) {
		t.Fatalf("alice's fetch = %q, %v", b, err)
	}
	if b, err := bundleServer(t, cfg("offline-only", alice)).checker.Bundles.Bundle(t.Context(), digest); err != nil || string(b) != string(bundle) {
		t.Fatalf("control: alice's offline-only lookup = %q, %v", b, err)
	}

	before := calls.Load()
	b, err := bundleServer(t, cfg("always-revalidate", bob)).checker.Bundles.Bundle(t.Context(), digest)
	if !errors.Is(err, attest.ErrBundleNotFound) || calls.Load() == before {
		t.Errorf("bob's lookup = %q, %v with %d registry calls; want the registry's not found", b, err, calls.Load()-before)
	}
	b, err = bundleServer(t, cfg("offline-only", bob)).checker.Bundles.Bundle(t.Context(), digest)
	var f *attest.Failure
	if !errors.As(err, &f) || f.Code != attest.CodeAttestationMissing {
		t.Errorf("bob's offline-only lookup = %q, %v; want %s", b, err, attest.CodeAttestationMissing)
	}

	// The in-memory cache of one process whose token file rotates from alice
	// to bob keeps alice's bundle out of bob's lookups.
	tokFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokFile, []byte(alice), 0o600); err != nil {
		t.Fatal(err)
	}
	mem := bundleServer(t, &config{registry: ts.URL, cacheMode: "always-revalidate",
		identityProvider: "injected-session-token", sessionTokenFile: tokFile})
	if _, err := mem.checker.Bundles.Bundle(t.Context(), digest); err != nil {
		t.Fatalf("alice's in-memory fetch: %v", err)
	}
	if err := os.WriteFile(tokFile, []byte(bob), 0o600); err != nil {
		t.Fatal(err)
	}
	before = calls.Load()
	if b, err := mem.checker.Bundles.Bundle(t.Context(), digest); !errors.Is(err, attest.ErrBundleNotFound) || calls.Load() == before {
		t.Errorf("bob's in-memory lookup = %q, %v with %d registry calls; want the registry's not found", b, err, calls.Load()-before)
	}
	if err := os.WriteFile(tokFile, []byte(alice), 0o600); err != nil {
		t.Fatal(err)
	}
	before = calls.Load()
	if _, err := mem.checker.Bundles.Bundle(t.Context(), digest); err != nil || calls.Load() != before {
		t.Errorf("alice's in-memory lookup = %v with %d registry calls; want her cached copy", err, calls.Load()-before)
	}
}

// Spec: §6.5 (Attestation cache) — a bundle is recorded under the scope of the
// credential the fetch sent. When the token file rotates from alice to bob
// while the registry answers alice, the bundle is alice's: bob's next lookup
// asks the registry, and alice's own lookup finds her copy.
func TestScopedBundles_WriteScopeIsTheSentCredential(t *testing.T) {
	t.Setenv("PODIUM_SESSION_TOKEN", "")
	t.Setenv("PODIUM_SESSION_TOKEN_ENV", "")
	bundle := []byte("bundle bytes fetched during a rotation")
	digest := attest.AttestationDigest(bundle)
	tokFile := filepath.Join(t.TempDir(), "token")
	alice := scopeTestToken(t, map[string]any{"iss": "https://idp.acme.com", "sub": "alice"})
	bob := scopeTestToken(t, map[string]any{"iss": "https://idp.acme.com", "sub": "bob"})
	if err := os.WriteFile(tokFile, []byte(alice), 0o600); err != nil {
		t.Fatal(err)
	}
	ts, calls := bundleRegistry(t, bundle, func() { _ = os.WriteFile(tokFile, []byte(bob), 0o600) })
	s := bundleServer(t, &config{registry: ts.URL, cacheDir: t.TempDir(), cacheMode: "always-revalidate",
		identityProvider: "injected-session-token", sessionTokenFile: tokFile})
	if _, err := s.checker.Bundles.Bundle(t.Context(), digest); err != nil {
		t.Fatalf("alice's fetch: %v", err)
	}
	before := calls.Load()
	if b, err := s.checker.Bundles.Bundle(t.Context(), digest); !errors.Is(err, attest.ErrBundleNotFound) || calls.Load() == before {
		t.Errorf("after the rotation to bob, bob's lookup = %q, %v with %d registry calls", b, err, calls.Load()-before)
	}
	if err := os.WriteFile(tokFile, []byte(alice), 0o600); err != nil {
		t.Fatal(err)
	}
	before = calls.Load()
	if _, err := s.checker.Bundles.Bundle(t.Context(), digest); err != nil || calls.Load() != before {
		t.Errorf("alice's bundle was not recorded under her scope: %v with %d registry calls", err, calls.Load()-before)
	}
}

// Spec: §6.5 (Attestation cache) — when the credential the next call would
// send cannot be read, as when the keychain refuses the read, the lookup
// misses rather than read the anonymous scope's bundles: under offline-only
// the bundle is missing.
func TestScopedBundles_UnreadableCredentialMisses(t *testing.T) {
	t.Parallel()
	bundle := []byte("bundle bytes of the anonymous scope")
	digest := attest.AttestationDigest(bundle)
	dir := t.TempDir()
	s := bundleServer(t, &config{identityProvider: "oauth-device-code", oauthAuthEndpoint: "https://idp.acme.com/device",
		registry: "https://reg.acme.com", cacheDir: dir, cacheMode: "offline-only"})
	s.tokens = identity.NewMemoryStore()
	store := dirBundleStore{dir: filepath.Join(dir, "attestations")}
	if err := store.put(s.scopeForCredential(""), digest, bundle); err != nil {
		t.Fatal(err)
	}
	if _, err := s.checker.Bundles.Bundle(t.Context(), digest); err != nil {
		t.Fatalf("control: an empty keychain is the anonymous scope, which holds the bundle: %v", err)
	}
	s.tokens = failingTokenStore{}
	_, err := s.checker.Bundles.Bundle(t.Context(), digest)
	var f *attest.Failure
	if !errors.As(err, &f) || f.Code != attest.CodeAttestationMissing {
		t.Errorf("a lookup whose credential could not be read = %v; want %s", err, attest.CodeAttestationMissing)
	}
}

// Spec: §6.5 (Attestation cache) — the write scope is the credential the fetch
// sent, not the one the lookup read. When the credential changes from alice to
// bob between the lookup and the fetch, the registry answers bob, and the
// bundle is recorded under bob's scope and not under alice's.
func TestScopedBundles_RotationBeforeFetchRecordsUnderSentCredential(t *testing.T) {
	t.Parallel()
	bundle := []byte("bundle served to bob only")
	digest := attest.AttestationDigest(bundle)
	alice := scopeTestToken(t, map[string]any{"iss": "https://idp.acme.com", "sub": "alice"})
	bob := scopeTestToken(t, map[string]any{"iss": "https://idp.acme.com", "sub": "bob"})
	s := newTestServer(t, &config{registry: "https://reg.acme.com"})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"bundle":"` + base64.StdEncoding.EncodeToString(bundle) + `"}`))
	}))
	t.Cleanup(ts.Close)
	store := memoryBundleStore{m: &attest.MemoryCache{}}
	sb := scopedBundles{
		store: store,
		source: attest.HTTPBundleSource{BaseURL: ts.URL, Prepare: func(r *http.Request) {
			r.Header.Set("Authorization", "Bearer "+bob)
		}},
		lookupScope: func() (string, bool) { return s.scopeForCredential(alice), true },
		scopeOf:     s.scopeForCredential,
	}
	if _, err := sb.Bundle(t.Context(), digest); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.get(s.scopeForCredential(alice), digest); ok {
		t.Error("a bundle the registry served bob was recorded under alice's scope")
	}
	if _, ok := store.get(s.scopeForCredential(bob), digest); !ok {
		t.Error("the bundle was not recorded under bob's scope")
	}
}

// Spec: §6.5 (Attestation cache) — a put that no fetch preceded records
// nothing, because the view holds no write scope to record it under.
func TestScopedBundleView_PutWithoutFetchRecordsNothing(t *testing.T) {
	t.Parallel()
	m := memoryBundleStore{m: &attest.MemoryCache{}}
	v := &scopedBundleView{store: m, lookup: "s", lookupOK: true}
	if err := v.Put("sha256:x", []byte("b")); err != nil {
		t.Fatal(err)
	}
	if _, ok := v.Get("sha256:x"); ok {
		t.Error("a put with no fetch was recorded")
	}
}
