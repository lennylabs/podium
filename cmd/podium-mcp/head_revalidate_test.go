package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/adapter"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/version"
)

// spec: §6.5 — in always-revalidate mode a cached resolution is
// revalidated via HEAD. When the registry confirms the content hash is
// unchanged, the bridge serves the cached content and issues no full GET.
func TestLoadArtifact_AlwaysRevalidate_HeadMatchServesCache(t *testing.T) {
	t.Parallel()
	const fm = "---\ntype: agent\nversion: 1.0.0\n---\n"
	hash := "sha256:" + version.CanonicalContentHash([]byte(fm), nil, nil)
	var gets, heads int32

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodHead:
			atomic.AddInt32(&heads, 1)
			w.Header().Set("X-Podium-Content-Hash", hash)
			w.Header().Set("ETag", stubETag(hash))
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			atomic.AddInt32(&gets, 1)
			w.WriteHeader(http.StatusInternalServerError) // a full GET here is a bug
		}
	}))
	defer ts.Close()

	dir := t.TempDir()
	cache, _ := newContentCache(dir)
	primeCachedRecord(t, cache, "team/x", fm, "cached-body")
	resolutions := newResolutionCache(dir)
	defer func() { _ = resolutions.Close() }()
	resolutions.PutVersion("team/x", "1.0.0", hash, time.Now())

	srv := &mcpServer{
		cfg:         &config{cacheDir: dir, cacheMode: "always-revalidate", registry: ts.URL, harness: "none", verifyPolicy: sign.PolicyNever},
		cache:       cache,
		resolutions: resolutions,
		adapters:    adapter.DefaultRegistry(),
		http:        &http.Client{},
	}
	out := srv.loadArtifact(map[string]any{"id": "team/x", "version": "1.0.0"})
	m, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("loadArtifact returned %T (%v), want map", out, out)
	}
	if m["manifest_body"] != "cached-body" {
		t.Errorf("manifest_body = %v, want cached-body (served from cache): %v", m["manifest_body"], m)
	}
	if got := atomic.LoadInt32(&heads); got != 1 {
		t.Errorf("HEAD count = %d, want 1", got)
	}
	if got := atomic.LoadInt32(&gets); got != 0 {
		t.Errorf("GET count = %d, want 0 (HEAD match must not full-fetch)", got)
	}
}

// A HEAD revalidation that matches the cached content hash serves the cached
// record without a GET. The bridge materializes the cached frontmatter,
// including its seccomp-strict sandbox_profile, and writes the baseline
// profile file beside it, because the content hash covers the authored bytes
// the profile came from.
//
// Spec: §6.5, §4.4.1
func TestLoadArtifact_HeadMatchServesCachedSandboxProfile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	srv, gets := cachedSeccompServer(t, root)
	m, ok := srv.loadArtifact(map[string]any{"id": "ops/tool", "version": "1.0.0"}).(map[string]any)
	if !ok || m["manifest_body"] != "cached-body" {
		t.Fatalf("loadArtifact = %v, want the cached record", m)
	}
	if got := atomic.LoadInt32(gets); got != 0 {
		t.Errorf("GET count = %d, want 0 (HEAD match must not full-fetch)", got)
	}
	baseline := filepath.Join(root, ".podium", "seccomp-strict.json")
	paths, _ := m["materialized_at"].([]string)
	if !slices.Contains(paths, baseline) {
		t.Errorf("materialized_at = %v, want it to list %s", paths, baseline)
	}
	written, err := os.ReadFile(filepath.Join(root, "ops", "tool", "ARTIFACT.md"))
	if err != nil {
		t.Fatalf("read materialized ARTIFACT.md: %v", err)
	}
	if !strings.Contains(string(written), "sandbox_profile: seccomp-strict") {
		t.Errorf("materialized ARTIFACT.md lacks the cached seccomp-strict:\n%s", written)
	}
}

// A load whose baseline sandbox profile cannot be written, because the
// destination's .podium is a symbolic link, fails before any of the
// artifact's files is written, so the destination holds nothing rather than
// the artifact without its profile. The error names the refused .podium with
// one "materialize:" prefix.
//
// Spec: §6.6 step 5, §4.4.1
func TestLoadArtifact_SandboxProfileRefusedWritesNothing(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	root := filepath.Join(base, "dest")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{root, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(root, ".podium")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	srv, _ := cachedSeccompServer(t, root)
	m, _ := srv.loadArtifact(map[string]any{"id": "ops/tool", "version": "1.0.0"}).(map[string]any)
	want := `materialize: .podium is a symbolic link or not a directory: ".podium/seccomp-strict.json"`
	if m["error"] != want {
		t.Errorf("loadArtifact error = %v, want %q", m["error"], want)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 1 || entries[0].Name() != ".podium" {
		t.Errorf("the refused load wrote into the destination: %v", entries)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("files landed behind the .podium link: %v", entries)
	}
}

// cachedSeccompServer returns a bridge that materializes into root and serves
// ops/tool, an agent with sandbox_profile: seccomp-strict, from its content
// cache after a matching HEAD revalidation, together with the count of full
// GETs the registry received.
func cachedSeccompServer(t *testing.T, root string) (*mcpServer, *int32) {
	t.Helper()
	const fm = "---\ntype: agent\nversion: 1.0.0\ndescription: tool\nsandbox_profile: seccomp-strict\n---\n"
	gets := new(int32)
	dir := t.TempDir()
	cache, _ := newContentCache(dir)
	rec := primeCachedRecord(t, cache, "ops/tool", fm, "cached-body")

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodHead:
			w.Header().Set("X-Podium-Content-Hash", rec.ContentHash)
			w.Header().Set("ETag", stubETag(rec.ContentHash))
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			atomic.AddInt32(gets, 1)
			w.WriteHeader(http.StatusInternalServerError) // a full GET here is a bug
		}
	}))
	t.Cleanup(ts.Close)

	resolutions := newResolutionCache(dir)
	t.Cleanup(func() { _ = resolutions.Close() })
	resolutions.PutVersion("ops/tool", "1.0.0", rec.ContentHash, time.Now())

	return &mcpServer{
		cfg: &config{
			cacheDir: dir, cacheMode: "always-revalidate", registry: ts.URL, harness: "none",
			verifyPolicy: sign.PolicyNever, materializeRoot: root,
			hostSandboxes: []string{"unrestricted", "seccomp-strict"},
		},
		cache:       cache,
		resolutions: resolutions,
		adapters:    adapter.DefaultRegistry(),
		http:        &http.Client{},
	}, gets
}

// spec: §6.5 — when HEAD reports a different content hash, the cached
// content is stale and the bridge performs a full GET.
func TestLoadArtifact_AlwaysRevalidate_HeadMismatchFullFetches(t *testing.T) {
	t.Parallel()
	const cachedFM = "---\ntype: agent\nversion: 1.0.0\n---\n"
	cachedHash := "sha256:" + version.CanonicalContentHash([]byte(cachedFM), nil, nil)
	respBody := loadArtifactJSON(t, map[string]any{
		"id": "team/x", "type": "agent", "version": "2.0.0",
		"manifest_body": "fresh-body", "frontmatter": "---\ntype: agent\nversion: 2.0.0\n---\n",
	})
	var gets, heads int32

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodHead:
			atomic.AddInt32(&heads, 1)
			// A content hash different from the cached resolution → stale.
			w.Header().Set("X-Podium-Content-Hash", "sha256:changed")
			w.Header().Set("ETag", stubETag("sha256:changed"))
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			atomic.AddInt32(&gets, 1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(respBody))
		}
	}))
	defer ts.Close()

	dir := t.TempDir()
	cache, _ := newContentCache(dir)
	_ = cache.put(cachedHash, cachedFM, "cached-body", nil)
	resolutions := newResolutionCache(dir)
	defer func() { _ = resolutions.Close() }()
	resolutions.PutVersion("team/x", "2.0.0", cachedHash, time.Now())

	srv := &mcpServer{
		cfg:         &config{cacheDir: dir, cacheMode: "always-revalidate", registry: ts.URL, harness: "none", verifyPolicy: sign.PolicyNever},
		cache:       cache,
		resolutions: resolutions,
		adapters:    adapter.DefaultRegistry(),
		http:        &http.Client{},
	}
	out := srv.loadArtifact(map[string]any{"id": "team/x", "version": "2.0.0"})
	m, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("loadArtifact returned %T (%v), want map", out, out)
	}
	if m["manifest_body"] != "fresh-body" {
		t.Errorf("manifest_body = %v, want fresh-body (HEAD mismatch must full-fetch): %v", m["manifest_body"], m)
	}
	if got := atomic.LoadInt32(&heads); got != 1 {
		t.Errorf("HEAD count = %d, want 1", got)
	}
	if got := atomic.LoadInt32(&gets); got != 1 {
		t.Errorf("GET count = %d, want 1", got)
	}
}

// Spec: §4.7.9, §6.5 — in always-revalidate, a HEAD that matches the cached
// content hash does not replay a cached delivery pair whose signature fails
// under the current key set. The record is a cache miss: one unconditional GET
// replaces it, and a second load serves the replaced record with no GET.
func TestLoadArtifact_HeadMatchWithRetiredKeySignatureRefetches(t *testing.T) {
	t.Parallel()
	f, stub, _ := rotationSetup(t, "always-revalidate", http.StatusOK)

	wantServed(t, f.srv.loadArtifact(rotationArgs), "cached-body")
	if got := stub.uncondGets.Load(); got != 1 {
		t.Errorf("unconditional GETs after the first load = %d, want 1", got)
	}
	wantServed(t, f.srv.loadArtifact(rotationArgs), "cached-body")
	if got := stub.uncondGets.Load() + stub.condGets.Load(); got != 1 {
		t.Errorf("GETs after the second load = %d, want 1 (the replaced record verifies)", got)
	}
	if got := stub.heads.Load(); got != 2 {
		t.Errorf("HEAD count = %d, want 2", got)
	}
}

// Spec: §4.7.9, §6.5 — the refetch a failing cached signature triggers is
// verified like any fresh response: one signed under a key outside the set is
// refused, and the bridge makes no second refetch.
// Matrix: §6.10 (materialize.signature_invalid)
func TestLoadArtifact_HeadMatchRefetchUnderUntrustedKeyRefused(t *testing.T) {
	t.Parallel()
	f, stub, _ := rotationSetup(t, "always-revalidate", http.StatusOK)
	stub.fresh = f.underC

	out := f.srv.loadArtifact(rotationArgs)
	wantRefused(t, out, "materialize.signature_invalid")
	wantNotDelivered(t, out)
	if got := stub.uncondGets.Load(); got != 1 {
		t.Errorf("unconditional GETs = %d, want 1", got)
	}
	if got := stub.condGets.Load(); got != 0 {
		t.Errorf("conditional GETs = %d, want 0", got)
	}
}

// Spec: §4.7.9, §6.5, §7.4 — when the registry answers the HEAD and then
// cannot be reached for the refetch, the load returns the always-revalidate
// cache-miss outcome and never delivers the failing cached record.
// Matrix: §6.10 (network.registry_unreachable)
func TestLoadArtifact_HeadMatchRefetchUnreachableReturnsRegistryUnreachable(t *testing.T) {
	t.Parallel()
	f, stub, _ := rotationSetup(t, "always-revalidate", http.StatusOK)
	stub.abortGET = true

	out := f.srv.loadArtifact(rotationArgs)
	wantRefused(t, out, "network.registry_unreachable")
	wantNotDelivered(t, out)
	if got := stub.heads.Load(); got != 1 {
		t.Errorf("HEAD count = %d, want 1", got)
	}
}

// Spec: §6.5, §6.9 — a refetch the registry answers and refuses passes the
// registry's §6.10 envelope through rather than relabeling it unreachable,
// and the failing cached record is not delivered.
func TestLoadArtifact_HeadMatchRefetchRejectedPassesThrough(t *testing.T) {
	t.Parallel()
	f, stub, _ := rotationSetup(t, "always-revalidate", http.StatusOK)
	stub.rejectGET = true

	out := f.srv.loadArtifact(rotationArgs)
	wantRefused(t, out, "auth.untrusted_runtime")
	wantNotDelivered(t, out)
}

// Spec: §6.5, §6.6 step 2 — only a signature failure makes a cached record a
// cache miss. A cached record whose bytes no longer reproduce its delivery
// hash is refused with materialize.content_hash_mismatch and not refetched.
func TestLoadArtifact_HeadMatchEditedCacheRecordRefusedWithoutRefetch(t *testing.T) {
	t.Parallel()
	f, stub, _ := rotationSetup(t, "always-revalidate", http.StatusOK)
	edited := filepath.Join(deliveryDir(f.srv.cfg.cacheDir, f.cached), "frontmatter")
	if err := os.WriteFile(edited, []byte(f.cached.Frontmatter+"injected: true\n"), 0o644); err != nil {
		t.Fatalf("edit: %v", err)
	}

	out := f.srv.loadArtifact(rotationArgs)
	wantRefused(t, out, "materialize.content_hash_mismatch")
	if got := stub.uncondGets.Load() + stub.condGets.Load(); got != 0 {
		t.Errorf("GETs = %d, want 0", got)
	}
}
