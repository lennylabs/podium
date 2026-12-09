package sync

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/version"
)

// stubArtifact is one artifact a stub registry serves over /v1/load_artifact.
type stubArtifact struct {
	typ           string
	layer         string
	frontmatter   string
	manifestBody  string
	skillRaw      string
	resources     map[string]string
	resourcesB64  bool
	largeResource map[string]string // path -> bytes served from a side endpoint
	// contentHash, when set, is served as the §6.6 authoritative content_hash
	// in the /v1/load_artifact response, so a test can assert the lock pins the
	// registry's value rather than a locally recomputed digest.
	contentHash string
	// manifestURL, when set, moves the manifest document (frontmatter, or
	// skill_raw for a skill) behind a manifest_body_url link served from
	// /blob after the response is sealed, as the registry does above the
	// inline cutoff.
	manifestURL bool
	// blobOverride, when set for a path, is served from /blob in place of the
	// sealed bytes, so a test can tamper a fetched body.
	blobOverride map[string]string
	// mutate, when set, alters the sealed response before it is served.
	mutate func(resp map[string]any)
	// raw, when set, returns the exact body served in place of the JSON
	// encoding of the sealed response, so a test can serve a body no map
	// encodes, such as a repeated member name.
	raw func(resp map[string]any) string
	// legacy, when set, ignores the X-Podium-Delivery-Record request header
	// and serves a version 2 record, as a registry before 0.8.0 does.
	legacy bool
	// v4 serves a version 4 record to every request, as a registry whose
	// signing key is ML-DSA-87 does (§4.7.10).
	v4 bool
}

// newStubRegistry serves the §7.5 server-source endpoints podium sync reads:
// GET /v1/sync/manifest (the effective view) and GET /v1/load_artifact
// (per-artifact manifest + resources). Large resources are served from a
// /blob endpoint via presigned-style URLs. Every load_artifact response
// carries a version.DeliveryHash-correct delivery_hash and no signature.
func newStubRegistry(t *testing.T, arts map[string]stubArtifact) *httptest.Server {
	return newSignedStubRegistry(t, arts, nil)
}

// newSignedStubRegistry is newStubRegistry with each response's delivery_hash
// signed by signer when it is non-nil.
func newSignedStubRegistry(t *testing.T, arts map[string]stubArtifact, signer *deliverySigner) *httptest.Server {
	srv, _ := newCountedStubRegistry(t, arts, signer)
	return srv
}

// stubCounts records the requests a stub registry received.
type stubCounts struct {
	all  atomic.Int64
	blob atomic.Int64

	// mu guards requests, which the stub's handler goroutines append to
	// while the test reads it.
	mu       sync.Mutex
	requests []stubRequest
}

// stubRequest is the path of one request a stub registry received and the
// §7.2.2 X-Podium-Client header it carried. present distinguishes a header
// sent empty from one not sent.
type stubRequest struct {
	path    string
	client  string
	present bool
}

// record appends r's path and X-Podium-Client header.
func (c *stubCounts) record(r *http.Request) {
	vals, present := r.Header[http.CanonicalHeaderKey(audit.ClientHeader)]
	req := stubRequest{path: r.URL.Path, present: present}
	if present {
		req.client = vals[0]
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests = append(c.requests, req)
}

// seen returns a copy of the requests recorded so far.
func (c *stubCounts) seen() []stubRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]stubRequest(nil), c.requests...)
}

// newCountedStubRegistry is newSignedStubRegistry that also counts every
// request and every object-store (/blob) request.
func newCountedStubRegistry(t *testing.T, arts map[string]stubArtifact, signer *deliverySigner) (*httptest.Server, *stubCounts) {
	t.Helper()
	counts := &stubCounts{}
	mux := http.NewServeMux()
	var srv *httptest.Server

	mux.HandleFunc("/v1/sync/manifest", func(w http.ResponseWriter, r *http.Request) {
		type entry struct {
			ID      string `json:"id"`
			Type    string `json:"type"`
			Version string `json:"version"`
			Layer   string `json:"layer"`
		}
		out := struct {
			Artifacts []entry `json:"artifacts"`
		}{}
		for id, a := range arts {
			out.Artifacts = append(out.Artifacts, entry{ID: id, Type: a.typ, Version: "1.0.0", Layer: a.layer})
		}
		writeJSONTest(w, out)
	})

	mux.HandleFunc("/v1/load_artifact", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("id")
		a, ok := arts[id]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			writeJSONTest(w, map[string]string{"code": "registry.not_found", "message": id})
			return
		}
		resp := stubLoadResponse(t, srv.URL, id, a, signer, r.Header)
		if a.raw != nil {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(a.raw(resp)))
			return
		}
		writeJSONTest(w, resp)
	})

	mux.HandleFunc("/blob", func(w http.ResponseWriter, r *http.Request) {
		counts.blob.Add(1)
		a := arts[r.URL.Query().Get("id")]
		path := r.URL.Query().Get("path")
		if body, ok := a.blobOverride[path]; ok {
			_, _ = w.Write([]byte(body))
			return
		}
		if path == stubManifestPath {
			_, _ = w.Write([]byte(stubManifestDocument(a)))
			return
		}
		_, _ = w.Write([]byte(a.largeResource[path]))
	})

	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		counts.all.Add(1)
		counts.record(r)
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, counts
}

// stubManifestPath is the /blob path a stub serves the manifest document at.
const stubManifestPath = "@manifest"

// stubManifestDocument is the manifest document a stub artifact delivers:
// skill_raw for a skill, frontmatter otherwise.
func stubManifestDocument(a stubArtifact) string {
	if a.typ == "skill" {
		return a.skillRaw
	}
	return a.frontmatter
}

// stubLoadResponse builds and seals the load_artifact response of one stub
// artifact.
func stubLoadResponse(t *testing.T, base, id string, a stubArtifact, signer *deliverySigner, header http.Header) map[string]any {
	t.Helper()
	blob := func(path string) string { return base + "/blob?id=" + id + "&path=" + path }
	resp := map[string]any{
		"id":                id,
		"version":           "1.0.0",
		"type":              a.typ,
		"layer":             a.layer,
		"manifest_body":     a.manifestBody,
		"frontmatter":       a.frontmatter,
		"artifact_revision": "2025-01-01T00:00:00.000000Z",
	}
	if a.contentHash != "" {
		resp["content_hash"] = a.contentHash
	}
	// spec: §4.3.4 / §11 — the registry delivers a skill's verbatim
	// SKILL.md so the consumer materializes it byte-for-byte.
	if a.skillRaw != "" {
		resp["skill_raw"] = a.skillRaw
	}
	if len(a.resources) > 0 {
		resp["resources"] = a.resources
		resp["resources_base64"] = a.resourcesB64
	}
	if len(a.largeResource) > 0 {
		large := map[string]any{}
		for path, body := range a.largeResource {
			large[path] = map[string]any{
				"presigned_url": blob(path),
				"content_hash":  version.ResourceDigest([]byte(body)),
			}
		}
		resp["large_resources"] = large
	}
	if a.manifestURL {
		body, err := manifest.ManifestBodyOf([]byte(stubManifestDocument(a)))
		if err != nil {
			t.Fatalf("ManifestBodyOf: %v", err)
		}
		resp["manifest_body"] = body
	}
	switch {
	case a.v4:
		resp["delivery_record"], resp["layer"] = version.DeliveryRecordV4, a.layer
	case a.legacy:
		// A registry before 0.8.0 serves version 2 to every request.
		resp["delivery_record"] = nil
	default:
		testharness.NegotiateDelivery(header, resp, a.layer)
	}
	// Spec: §7.2 (Record fields) — a version 3 or 4 response carries the
	// content digest and each link's content_digest, which the record frames.
	v3 := resp["delivery_record"] == version.DeliveryRecordV3 || resp["delivery_record"] == version.DeliveryRecordV4
	if v3 {
		resp["content_digest"] = version.ResourceContentDigest([]byte(id + " stored package"))
		for path, body := range a.largeResource {
			resp["large_resources"].(map[string]any)[path].(map[string]any)["content_digest"] = version.ResourceContentDigest([]byte(body))
		}
	}
	seal(t, resp, signer)
	if a.manifestURL {
		doc := stubManifestDocument(a)
		delete(resp, "frontmatter")
		delete(resp, "skill_raw")
		delete(resp, "manifest_body")
		link := map[string]any{
			"presigned_url": blob(stubManifestPath),
			"content_hash":  version.ResourceDigest([]byte(doc)),
		}
		if v3 {
			link["content_digest"] = version.ResourceContentDigest([]byte(doc))
		}
		resp["manifest_body_url"] = link
	}
	if a.mutate != nil {
		a.mutate(resp)
	}
	return resp
}

func writeJSONTest(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// spec: §2.2, §7.5 — podium sync server-source reads the caller's
// effective view over HTTP and materializes each artifact through the
// harness adapter, mirroring the MCP server's server-source delivery.
func TestRun_ServerSource_MaterializesEffectiveView(t *testing.T) {
	t.Parallel()
	srv := newStubRegistry(t, map[string]stubArtifact{
		"team/glossary": {
			typ:          "agent",
			layer:        "team-shared",
			frontmatter:  agentArtifactSrc,
			manifestBody: "Glossary body.\n",
		},
	})
	target := t.TempDir()
	res, err := Run(Options{
		RegistryPath: srv.URL,
		Delivery:     neverDelivery,
		Target:       target,
		AdapterID:    "none",
		HTTPClient:   srv.Client(),
	})
	if err != nil {
		t.Fatalf("server-source Run: %v", err)
	}
	if len(res.Artifacts) != 1 || res.Artifacts[0].ID != "team/glossary" {
		t.Fatalf("Result.Artifacts = %+v, want one team/glossary entry", res.Artifacts)
	}
	if res.Artifacts[0].Layer != "team-shared" {
		t.Errorf("layer = %q, want team-shared", res.Artifacts[0].Layer)
	}
	got := readFileT(t, filepath.Join(target, "team", "glossary", "ARTIFACT.md"))
	if got != agentArtifactSrc {
		t.Errorf("ARTIFACT.md = %q, want the served frontmatter", got)
	}
}

// spec: §4.3.4 / §11 — a server-source skill materializes the verbatim
// SKILL.md the registry delivers in skill_raw, so its authored frontmatter
// (name, description, …) is preserved rather than replaced by ARTIFACT.md's.
func TestRun_ServerSource_SkillWritesSkillMD(t *testing.T) {
	t.Parallel()
	const skillFM = "---\ntype: skill\nversion: 1.0.0\n---\n"
	// The authored SKILL.md carries its own frontmatter, distinct from
	// ARTIFACT.md, plus the prose body.
	const skillMD = "---\nname: lint\ndescription: Run the project linter.\n---\n\nRun the linter.\n"
	srv := newStubRegistry(t, map[string]stubArtifact{
		"eng/lint": {
			typ:          "skill",
			layer:        "local",
			frontmatter:  skillFM,
			manifestBody: "Run the linter.\n",
			skillRaw:     skillMD,
		},
	})
	target := t.TempDir()
	if _, err := Run(Options{RegistryPath: srv.URL, Delivery: neverDelivery, Target: target, AdapterID: "none", HTTPClient: srv.Client()}); err != nil {
		t.Fatalf("server-source Run: %v", err)
	}
	root := filepath.Join(target, "eng", "lint")
	if got := readFileT(t, filepath.Join(root, "ARTIFACT.md")); got != skillFM {
		t.Errorf("ARTIFACT.md = %q", got)
	}
	if got := readFileT(t, filepath.Join(root, "SKILL.md")); got != skillMD {
		t.Errorf("SKILL.md = %q", got)
	}
}

// Spec: §7.5, §13.4 — a server-source sync records the served version member
// in the lock, because a skill's ARTIFACT.md overlay may omit version when its
// SKILL.md declares metadata.version (§4.3.4). Reading the version back out of
// the served document would record an empty version.
func TestRun_ServerSourceLockTakesTheServedVersion(t *testing.T) {
	t.Parallel()
	srv := newStubRegistry(t, map[string]stubArtifact{
		"eng/lint": {
			typ:          "skill",
			layer:        "local",
			frontmatter:  "---\ntype: skill\ntags: [ops]\n---\n",
			manifestBody: "Run the linter.\n",
			skillRaw:     "---\nname: lint\ndescription: Run the linter.\nmetadata:\n  version: \"1.0.0\"\n---\n\nRun the linter.\n",
		},
	})
	target := t.TempDir()
	if _, err := Run(Options{RegistryPath: srv.URL, Delivery: neverDelivery, Target: target, AdapterID: "none", HTTPClient: srv.Client()}); err != nil {
		t.Fatalf("server-source Run: %v", err)
	}
	lock, err := ReadLock(target)
	if err != nil || lock == nil || len(lock.Artifacts) == 0 {
		t.Fatalf("ReadLock = %+v, %v; want the skill's entries", lock, err)
	}
	for _, la := range lock.Artifacts {
		if la.Version != "1.0.0" {
			t.Errorf("lock %s version = %q, want the served 1.0.0", la.MaterializedPath, la.Version)
		}
	}
}

// Spec: §4.7.6, §7.5.3 — a /v1/load_artifact response carrying no
// content_hash leaves the consumer to compute one, and the digest it records
// is the canonical one over the served frontmatter, the served SKILL.md, and
// the served resources. fetchServerRecord copies the served frontmatter into
// the record's authored slot, so a record built without that copy hashes an
// empty manifest and fails here.
func TestRun_ServerSourceWithoutContentHashHashesTheServedFrontmatter(t *testing.T) {
	t.Parallel()
	const skillFM = "---\ntype: skill\nversion: 1.0.0\ndescription: lint the tree\n---\n"
	const skillMD = "---\nname: lint\ndescription: Run the project linter.\n---\n\nRun the linter.\n"
	resources := map[string]string{"references/style.md": "Style notes.\n", "scripts/lint.sh": "#!/bin/sh\n"}
	srv := newStubRegistry(t, map[string]stubArtifact{
		"eng/lint": {
			typ:          "skill",
			layer:        "local",
			frontmatter:  skillFM,
			manifestBody: "Run the linter.\n",
			skillRaw:     skillMD,
			resources:    resources,
			// contentHash is unset, so the response omits content_hash.
		},
	})
	target := t.TempDir()
	if _, err := Run(Options{RegistryPath: srv.URL, Delivery: neverDelivery, Target: target, AdapterID: "none", HTTPClient: srv.Client()}); err != nil {
		t.Fatalf("server-source Run: %v", err)
	}
	lock, err := ReadLock(target)
	if err != nil {
		t.Fatalf("ReadLock: %v", err)
	}
	want := "sha256:" + version.CanonicalContentHash([]byte(skillFM), []byte(skillMD), map[string][]byte{
		"references/style.md": []byte(resources["references/style.md"]),
		"scripts/lint.sh":     []byte(resources["scripts/lint.sh"]),
	})
	if lock == nil || len(lock.Artifacts) == 0 {
		t.Fatalf("lock artifacts = %+v, want at least one entry", lock)
	}
	for _, la := range lock.Artifacts {
		if la.ContentHash != want {
			t.Errorf("lock %s content_hash = %q, want the digest over the served bytes %q", la.MaterializedPath, la.ContentHash, want)
		}
	}
}

// spec: §7.2 — large resources travel as presigned URLs the server-source
// sync fetches before writing the package to disk.
func TestRun_ServerSource_FetchesLargeResources(t *testing.T) {
	t.Parallel()
	srv := newStubRegistry(t, map[string]stubArtifact{
		"team/glossary": {
			typ:           "agent",
			layer:         "local",
			frontmatter:   agentArtifactSrc,
			manifestBody:  "body",
			largeResource: map[string]string{"data/big.bin": "BIGDATA"},
		},
	})
	target := t.TempDir()
	if _, err := Run(Options{RegistryPath: srv.URL, Delivery: neverDelivery, Target: target, AdapterID: "none", HTTPClient: srv.Client()}); err != nil {
		t.Fatalf("server-source Run: %v", err)
	}
	if got := readFileT(t, filepath.Join(target, "team", "glossary", "data", "big.bin")); got != "BIGDATA" {
		t.Errorf("large resource = %q, want BIGDATA", got)
	}
}

// Spec: §7.2.2, §7.5 — the X-Podium-Client header goes on the control-plane
// requests and on no link the response names: neither a large-resource
// presigned URL nor a manifest_body_url link carries it, because a link may
// point at an object store outside the registry (D-4).
func TestRun_ServerSource_LinksCarryNoClientHeader(t *testing.T) {
	t.Parallel()
	art := glossaryStub()
	art.largeResource = map[string]string{"data/big.bin": "BIGDATA"}
	art.manifestURL = true
	srv, counts := newCountedStubRegistry(t, map[string]stubArtifact{"team/glossary": art}, nil)
	if _, err := Run(Options{RegistryPath: srv.URL, Delivery: neverDelivery, Target: t.TempDir(), AdapterID: "none", HTTPClient: srv.Client()}); err != nil {
		t.Fatalf("server-source Run: %v", err)
	}
	if got := counts.blob.Load(); got != 2 {
		t.Fatalf("link fetches = %d, want 2 (the large resource and the manifest_body_url)", got)
	}
	for _, req := range counts.seen() {
		isLink := req.path == "/blob"
		if isLink && req.present {
			t.Errorf("link %s carried X-Podium-Client %q, want none", req.path, req.client)
		}
		if !isLink && !req.present {
			t.Errorf("control-plane request %s carried no X-Podium-Client", req.path)
		}
	}
}

// spec: §6.10 — a server error surfaces as a Run error rather than a partial
// or silent materialization.
func TestRun_ServerSource_PropagatesError(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": "registry.unavailable", "message": "down"})
	}))
	t.Cleanup(srv.Close)
	_, err := Run(Options{RegistryPath: srv.URL, Delivery: neverDelivery, Target: t.TempDir(), AdapterID: "none", HTTPClient: srv.Client()})
	if err == nil {
		t.Fatal("expected an error from an unavailable server source")
	}
}

// spec: §7.5.1, §9.4 — programmatic curation against a server
// source: the include scope narrows the effective view fetched over HTTP, so
// only the curated ids are materialized. This is the server-source half of the
// §9.4 "search then podium sync --include" workflow.
func TestRun_ServerSource_ScopeIncludeNarrows(t *testing.T) {
	t.Parallel()
	srv := newStubRegistry(t, map[string]stubArtifact{
		"finance/invoice": {typ: "agent", layer: "team-shared", frontmatter: agentArtifactSrc, manifestBody: "Invoice body.\n"},
		"personal/greet":  {typ: "agent", layer: "local", frontmatter: agentArtifactSrc, manifestBody: "Greet body.\n"},
	})
	target := t.TempDir()
	res, err := Run(Options{
		RegistryPath: srv.URL,
		Delivery:     neverDelivery,
		Target:       target,
		AdapterID:    "none",
		HTTPClient:   srv.Client(),
		Scope:        ScopeFilter{Include: []string{"finance/**"}},
	})
	if err != nil {
		t.Fatalf("server-source scoped Run: %v", err)
	}
	if len(res.Artifacts) != 1 || res.Artifacts[0].ID != "finance/invoice" {
		t.Fatalf("scoped server-source Result.Artifacts = %+v, want only finance/invoice", res.Artifacts)
	}
	if _, err := os.Stat(filepath.Join(target, "finance", "invoice", "ARTIFACT.md")); err != nil {
		t.Errorf("finance/invoice not materialized: %v", err)
	}
	if _, err := os.Stat(filepath.Join(target, "personal", "greet", "ARTIFACT.md")); !os.IsNotExist(err) {
		t.Errorf("personal/greet must be excluded by the include scope, stat err = %v", err)
	}
}

// spec: §7.5.2 — a filesystem path (and a file:// URI) is a filesystem
// source; the dispatch must route it to filesystem composition rather than
// the server path.
func TestRun_FilesystemSourceStillMaterializes(t *testing.T) {
	t.Parallel()
	registry := t.TempDir()
	testharness.WriteTree(t, registry,
		testharness.WriteTreeOption{Path: ".registry-config", Content: "multi_layer: true\n"},
		testharness.WriteTreeOption{Path: "team/glossary/ARTIFACT.md", Content: agentArtifactSrc},
	)
	if _, err := Run(Options{RegistryPath: registry, Target: t.TempDir(), AdapterID: "none"}); err != nil {
		t.Fatalf("filesystem Run: %v", err)
	}
}

// spec: §7.5.4 — a server-source --watch subscribes to the
// registry change-event stream and reruns the sync on every event, rather
// than polling the filesystem.
func TestWatch_ServerSource_RerunsOnEvent(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/sync/manifest", func(w http.ResponseWriter, r *http.Request) {
		writeJSONTest(w, map[string]any{"artifacts": []map[string]string{
			{"id": "team/glossary", "type": "agent", "version": "1.0.0", "layer": "local"},
		}})
	})
	mux.HandleFunc("/v1/load_artifact", func(w http.ResponseWriter, r *http.Request) {
		writeJSONTest(w, testharness.SealDelivery(map[string]any{
			"id": "team/glossary", "type": "agent", "layer": "local",
			"manifest_body": "body", "frontmatter": agentArtifactSrc,
		}))
	})
	mux.HandleFunc("/v1/events", func(w http.ResponseWriter, r *http.Request) {
		f, ok := w.(http.Flusher)
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"event":"artifact.published"}` + "\n"))
		f.Flush()
		<-r.Context().Done() // hold the stream open until the watcher disconnects
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ch, err := Watch(ctx, WatchOptions{
		Sync:     Options{RegistryPath: srv.URL, Delivery: neverDelivery, Target: t.TempDir(), AdapterID: "none", HTTPClient: srv.Client()},
		Debounce: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}

	// The initial sync plus the event-triggered rerun must both emit.
	deadline := time.After(8 * time.Second)
	syncs := 0
	for syncs < 2 {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("watch channel closed after %d syncs, want 2", syncs)
			}
			if ev.Err != nil {
				t.Fatalf("watch sync error: %v", ev.Err)
			}
			syncs++
		case <-deadline:
			t.Fatalf("server-source watch produced %d syncs in time, want >= 2", syncs)
		}
	}
	cancel()
}

// isServerSource is the §7.5.2 scheme classifier: only http:// and https://
// route to a server; bare paths and file:// URIs are filesystem sources.
func TestIsServerSource(t *testing.T) {
	t.Parallel()
	cases := map[string]bool{
		"https://podium.acme.com": true,
		"http://localhost:8080":   true,
		"HTTPS://podium.acme.com": false, // strict, lower-case scheme only
		"file:///srv/registry":    false,
		"/srv/registry":           false,
		"./.podium/registry":      false,
		"registry":                false,
		"":                        false,
	}
	for in, want := range cases {
		if got := isServerSource(in); got != want {
			t.Errorf("isServerSource(%q) = %v, want %v", in, got, want)
		}
	}
}

// spec: §13.11 — fetchBytes attaches the caller token to the filesystem
// backend's token-bound /objects route, but withholds it from an S3 presigned
// URL (sending Authorization alongside the SigV4 query makes S3 reject the
// request as "multiple authentication types"). The two cases are distinguished
// by the X-Amz-Signature query parameter.
func TestFetchBytes_WithholdsCredentialFromSigV4URL(t *testing.T) {
	t.Parallel()
	var gotAuth string
	var gotClient bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, gotClient = r.Header[http.CanonicalHeaderKey(audit.ClientHeader)]
		_, _ = w.Write([]byte("bytes"))
	}))
	t.Cleanup(srv.Close)
	client := srv.Client()
	ctx := context.Background()

	// The registry /objects route carries no SigV4 query: the token is attached.
	if _, err := fetchBytes(ctx, client, srv.URL+"/objects/abc123", "session-jwt"); err != nil {
		t.Fatalf("fetchBytes (objects route): %v", err)
	}
	if gotAuth != "Bearer session-jwt" {
		t.Errorf("objects route Authorization = %q, want Bearer session-jwt", gotAuth)
	}
	// Spec: §7.2.2 — an /objects link carries the credential and never the
	// X-Podium-Client header (D-4).
	if gotClient {
		t.Error("objects route received X-Podium-Client, want none")
	}

	// A SigV4 presigned URL: the token is withheld so S3 does not reject it.
	gotAuth = ""
	sigV4 := srv.URL + "/blob?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Signature=deadbeef"
	if _, err := fetchBytes(ctx, client, sigV4, "session-jwt"); err != nil {
		t.Fatalf("fetchBytes (sigv4): %v", err)
	}
	if gotAuth != "" {
		t.Errorf("SigV4 URL received Authorization = %q, want none", gotAuth)
	}
	if gotClient {
		t.Error("SigV4 URL received X-Podium-Client, want none")
	}
}

func readFileT(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}
