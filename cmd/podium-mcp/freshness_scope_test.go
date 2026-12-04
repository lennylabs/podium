package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/lennylabs/podium/internal/revmark"
	"github.com/lennylabs/podium/pkg/sign"
)

// subjectStub is a registry that serves each caller its own record, chosen by
// the subject of the bearer token, so two identities see different `latest`
// answers for one artifact ID.
type subjectStub struct {
	mu      sync.Mutex
	records map[string]loadArtifactResponse
	// claim names the token claim the stub reads as the caller, sub unless
	// newClaimStub names another.
	claim string
	// heads counts the HEAD revalidations answered.
	heads int
}

func newSubjectStub(t *testing.T) (*subjectStub, *httptest.Server) {
	t.Helper()
	return newClaimStub(t, "sub")
}

// newClaimStub starts a subjectStub that reads the caller from claim, as a
// registry with PODIUM_OAUTH_SUBJECT_CLAIM set does.
func newClaimStub(t *testing.T, claim string) (*subjectStub, *httptest.Server) {
	t.Helper()
	stub := &subjectStub{records: map[string]loadArtifactResponse{}, claim: claim}
	ts := httptest.NewServer(stub)
	t.Cleanup(ts.Close)
	return stub, ts
}

// set serves rec to the caller whose token names sub.
func (f *subjectStub) set(sub string, rec loadArtifactResponse) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records[sub] = rec
}

func (f *subjectStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var claims map[string]any
	if payload, ok := decodeJWTPayload(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")); ok {
		_ = json.Unmarshal(payload, &claims)
	}
	caller, _ := claims[f.claim].(string)
	rec, ok := f.records[caller]
	if !ok || rec.ID != r.URL.Query().Get("id") {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"registry.not_found","message":"not found"}`))
		return
	}
	if r.Method == http.MethodHead {
		// A HEAD revalidation names the content hash the caller's latest
		// resolves to, as the registry's HEAD does.
		f.heads++
		w.Header().Set("X-Podium-Content-Hash", rec.ContentHash)
		w.Header().Set("ETag", stubETag(rec.ContentHash))
		w.WriteHeader(http.StatusOK)
		return
	}
	w.Header().Set("ETag", stubETag(rec.ContentHash))
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rec)
}

// headCount returns the HEAD revalidations the stub answered.
func (f *subjectStub) headCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.heads
}

// tokenFileBridge builds a bridge through newServer that reads its credential
// from tokenFile on every call, as PODIUM_SESSION_TOKEN_FILE configures, over
// the cache directory dir.
func tokenFileBridge(t *testing.T, registry, dir, tokenFile string) *mcpServer {
	t.Helper()
	srv, err := newServer(&config{
		registry: registry, cacheDir: dir, cacheMode: "always-revalidate", harness: "none",
		identityProvider: "injected-session-token", sessionTokenFile: tokenFile,
		verifyPolicy: sign.PolicyNever, resolutionTTL: 30 * time.Second,
	})
	if err != nil {
		t.Fatalf("newServer: %v", err)
	}
	srv.http = &http.Client{}
	t.Cleanup(func() { _ = srv.resolutions.Close() })
	return srv
}

// writeToken makes tok the credential the bridge sends on its next call.
func writeToken(t *testing.T, path, tok string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(tok), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}
}

// scopeTokens returns tokens for alice and bob from one issuer.
func scopeTokens(t *testing.T) (alice, bob string) {
	t.Helper()
	claims := func(sub string) map[string]any {
		return map[string]any{"iss": "https://idp.acme.com", "sub": sub, "exp": 4102444800}
	}
	return scopeTestToken(t, claims("alice")), scopeTestToken(t, claims("bob"))
}

// Spec: §6.5 (Revision marks) — one podium-mcp process whose token file
// rotates from alice to bob compares bob's `latest` only with values recorded
// under bob's credential scope. alice is served team/x at revision 200; bob's
// own `latest` is at revision 100 and is delivered, in the same process and
// the same session. Before the fix the session reference and the mark were
// keyed without the credential, so bob was refused with
// materialize.stale_resolution and reference_revision named alice's revision.
// The protection still holds within one scope: an older answer to alice is
// refused against her own revision.
func TestFreshness_ScopedToCredentialAcrossRotation(t *testing.T) {
	t.Setenv("PODIUM_SESSION_TOKEN", "")
	t.Setenv("PODIUM_SESSION_TOKEN_ENV", "")
	alice, bob := scopeTokens(t)
	stub, ts := newSubjectStub(t)
	tokenFile := filepath.Join(t.TempDir(), "token")
	s := tokenFileBridge(t, ts.URL, t.TempDir(), tokenFile)

	writeToken(t, tokenFile, alice)
	stub.set("alice", revRecord("team/x", "2.0.0", 200))
	wantServed(t, s.loadArtifact(loadArgs("team/x", "")), "body 2.0.0\n")

	writeToken(t, tokenFile, bob)
	stub.set("bob", revRecord("team/x", "1.0.0", 100))
	wantServed(t, s.loadArtifact(loadArgs("team/x", "")), "body 1.0.0\n")
	wantServed(t, s.loadArtifact(loadArgs("team/x", "host-session")), "body 1.0.0\n")

	writeToken(t, tokenFile, alice)
	stub.set("alice", revRecord("team/x", "1.0.0", 100))
	wantStale(t, s.loadArtifact(loadArgs("team/x", "")), 200)
	wantStale(t, s.loadArtifact(loadArgs("team/x", "other-session")), 200)
}

// Spec: §6.5 (Revision marks) — two podium-mcp processes over one cache
// directory keep their marks apart by credential scope. alice's process
// persists a mark at revision 200 and exits; bob's process over the same
// directory is served his own `latest` at revision 100 and delivers it. Before
// the fix it read alice's persisted mark and refused the load, naming her
// revision in reference_revision. A later process for alice still compares
// with her persisted mark.
func TestFreshness_ScopedToCredentialAcrossProcesses(t *testing.T) {
	t.Setenv("PODIUM_SESSION_TOKEN", "")
	t.Setenv("PODIUM_SESSION_TOKEN_ENV", "")
	alice, bob := scopeTokens(t)
	stub, ts := newSubjectStub(t)
	dir := t.TempDir()
	tokens := t.TempDir()
	aliceFile, bobFile := filepath.Join(tokens, "alice"), filepath.Join(tokens, "bob")
	writeToken(t, aliceFile, alice)
	writeToken(t, bobFile, bob)

	a := tokenFileBridge(t, ts.URL, dir, aliceFile)
	stub.set("alice", revRecord("team/x", "2.0.0", 200))
	wantServed(t, a.loadArtifact(loadArgs("team/x", "")), "body 2.0.0\n")
	_ = a.resolutions.Close()

	b := tokenFileBridge(t, ts.URL, dir, bobFile)
	stub.set("bob", revRecord("team/x", "1.0.0", 100))
	wantServed(t, b.loadArtifact(loadArgs("team/x", "")), "body 1.0.0\n")
	_ = b.resolutions.Close()

	a2 := tokenFileBridge(t, ts.URL, dir, aliceFile)
	stub.set("alice", revRecord("team/x", "1.0.0", 100))
	wantStale(t, a2.loadArtifact(loadArgs("team/x", "")), 200)
}

// Spec: §5.0, §6.5 (Revision marks) — the resources mirror compares under the
// credential scope of the request it sends. After alice's load records her
// session reference at revision 200, bob's resources/read in the same process
// and session is served his own `latest` at revision 100.
func TestFreshness_ResourcesMirrorScopedToCredential(t *testing.T) {
	t.Setenv("PODIUM_SESSION_TOKEN", "")
	t.Setenv("PODIUM_SESSION_TOKEN_ENV", "")
	alice, bob := scopeTokens(t)
	stub, ts := newSubjectStub(t)
	tokenFile := filepath.Join(t.TempDir(), "token")
	s := tokenFileBridge(t, ts.URL, t.TempDir(), tokenFile)

	writeToken(t, tokenFile, alice)
	stub.set("alice", revRecord("team/x", "2.0.0", 200))
	wantServed(t, s.loadArtifact(loadArgs("team/x", "")), "body 2.0.0\n")

	writeToken(t, tokenFile, bob)
	stub.set("bob", revRecord("team/x", "1.0.0", 100))
	out, ok := readResource(s, "team/x").(map[string]any)
	if !ok || out["contents"] == nil {
		t.Fatalf("bob's resources/read = %v, want contents", out)
	}

	writeToken(t, tokenFile, alice)
	stub.set("alice", revRecord("team/x", "1.0.0", 100))
	wantStale(t, readResource(s, "team/x"), 200)
}

// Spec: §6.5 (Revision marks) — a mark an earlier release stored without a
// credential scope is never read: the first `latest` answer under a scope is
// accepted as under a cache directory with no mark, and the unscoped mark is
// left for podium cache reset-revisions to delete.
func TestFreshness_UnscopedMarkIgnored(t *testing.T) {
	t.Setenv("PODIUM_SESSION_TOKEN", "")
	t.Setenv("PODIUM_SESSION_TOKEN_ENV", "")
	alice, _ := scopeTokens(t)
	stub, ts := newSubjectStub(t)
	dir := t.TempDir()
	tokenFile := filepath.Join(t.TempDir(), "token")
	writeToken(t, tokenFile, alice)
	s := tokenFileBridge(t, ts.URL, dir, tokenFile)
	legacy := []byte(revmark.NormalizeRegistry(ts.URL) + "\x00team/x")
	if err := s.resolutions.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(revmark.Bucket()).Put(legacy, []byte("300"))
	}); err != nil {
		t.Fatalf("seed unscoped mark: %v", err)
	}

	stub.set("alice", revRecord("team/x", "1.0.0", 100))
	wantServed(t, s.loadArtifact(loadArgs("team/x", "")), "body 1.0.0\n")
	if err := s.resolutions.db.View(func(tx *bolt.Tx) error {
		if v := tx.Bucket(revmark.Bucket()).Get(legacy); string(v) != strconv.Itoa(300) {
			t.Errorf("unscoped mark = %q, want it left at 300", v)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_ = s.resolutions.Close()
	n, found, err := revmark.Reset(t.Context(), dir, []string{"team/x"})
	if err != nil || !found || n != 2 {
		t.Errorf("Reset(team/x) = %d, %v, %v; want the unscoped and the scoped mark deleted", n, found, err)
	}
}
