package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

// callerView is the answer a callerStub serves one caller: the record and
// the members outside it that depend on the caller's view.
type callerView struct {
	rec     loadArtifactResponse
	members map[string]any
}

// callerRequest is one request a callerStub received.
type callerRequest struct {
	caller, method, ifNoneMatch string
}

// callerStub is a registry before 0.8.0 whose answer depends on the caller:
// it serves each JWT subject the version 2 record and the members of that
// subject's view, under an entity tag that covers those members, as the
// registry's tag covers `overrides` and the layer (§7.2 Response caching).
// A conditional GET that sends the caller's current tag is answered 304.
type callerStub struct {
	t        *testing.T
	mu       sync.Mutex
	views    map[string]callerView
	requests []callerRequest
}

// tag is the entity tag the stub serves for v.
func (c *callerStub) tag(v callerView) string {
	b, _ := json.Marshal(v.members)
	sum := sha256.Sum256(append(b, v.rec.ArtifactRevision...))
	return `"` + v.rec.ContentHash + "+" + hex.EncodeToString(sum[:])[:32] + `"`
}

func (c *callerStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var claims map[string]any
	if payload, ok := decodeJWTPayload(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")); ok {
		_ = json.Unmarshal(payload, &claims)
	}
	caller, _ := claims["sub"].(string)
	c.requests = append(c.requests, callerRequest{caller: caller, method: r.Method, ifNoneMatch: r.Header.Get("If-None-Match")})
	v, ok := c.views[caller]
	if !ok || v.rec.ID != r.URL.Query().Get("id") {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"registry.not_found","message":"not found"}`))
		return
	}
	tag := c.tag(v)
	w.Header().Set("ETag", tag)
	w.Header().Set("X-Podium-Content-Hash", v.rec.ContentHash)
	if r.Method == http.MethodHead {
		return
	}
	if r.Header.Get("If-None-Match") == tag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(servedJSON(c.t, sealDelivery(v.rec), v.members)))
}

// since returns the requests after the first n.
func (c *callerStub) since(n int) []callerRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]callerRequest(nil), c.requests[n:]...)
}

func (c *callerStub) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.requests)
}

// callerBridge is one MCP server over one cache directory whose credential
// a test switches between callers.
type callerBridge struct {
	s         *mcpServer
	ts        *httptest.Server
	stub      *callerStub
	dir       string
	tokenFile string
}

// newCallerBridge starts a callerStub serving views and a bridge against it.
func newCallerBridge(t *testing.T, views map[string]callerView) *callerBridge {
	t.Helper()
	stub := &callerStub{t: t, views: views}
	ts := httptest.NewServer(stub)
	t.Cleanup(ts.Close)
	dir := t.TempDir()
	tokenFile := filepath.Join(t.TempDir(), "token")
	writeToken(t, tokenFile, jwtFor(t, "https://idp.acme.com", "alice", "l"))
	return &callerBridge{s: tokenFileBridge(t, ts.URL, dir, tokenFile), ts: ts, stub: stub, dir: dir, tokenFile: tokenFile}
}

// load runs a load of args in mode under caller's credential and returns
// the result with the requests the stub received for it.
func (b *callerBridge) load(t *testing.T, caller, mode string, args map[string]any) (map[string]any, []callerRequest) {
	t.Helper()
	writeToken(t, b.tokenFile, jwtFor(t, "https://idp.acme.com", caller, "l"))
	b.s.cfg.cacheMode = mode
	n := b.stub.count()
	return envelope(t, b.s.loadArtifact(args)), b.stub.since(n)
}

// countRequests returns the HEADs, the GETs without a validator, and the
// GETs with one among reqs.
func countRequests(reqs []callerRequest) (heads, unconditional, conditional int) {
	for _, r := range reqs {
		switch {
		case r.method == http.MethodHead:
			heads++
		case r.ifNoneMatch == "":
			unconditional++
		default:
			conditional++
		}
	}
	return heads, unconditional, conditional
}

// callerMembers are the result members that depend on the caller's view.
var callerMembers = []string{"layer", "overrides", "deprecated", "replaced_by", "deprecation_warning"}

// wantCallerMembers fails unless out carries exactly the caller-dependent
// members of want.
func wantCallerMembers(t *testing.T, who string, out map[string]any, want map[string]any) {
	t.Helper()
	if out["error"] != nil {
		t.Fatalf("%s: load refused: %v", who, out)
	}
	for _, k := range callerMembers {
		got, ok := out[k]
		w, wok := want[k]
		if ok != wok || fmt.Sprint(got) != fmt.Sprint(w) {
			t.Errorf("%s: %s = %v (present %v), want %v (present %v)", who, k, got, ok, w, wok)
		}
	}
}

// sharedRecord is a copy of team/x served at ingest time n. Two copies
// built from it carry one content hash.
func sharedRecord(n int64) loadArtifactResponse {
	rec := cachedRecord("team/x", "---\ntype: agent\nversion: 1.0.0\n---\n", "shared body\n", nil)
	rec.ArtifactRevision = rev(n)
	return rec
}

// expireEntries ages every resolution entry past any time to live, and,
// when dropMembers is set, removes the members an entry records, as an
// entry that an earlier release wrote records none. It edits the stored
// JSON, so it reads entries of any release.
func expireEntries(t *testing.T, r *resolutionCache, dropMembers bool) {
	t.Helper()
	err := r.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(resolutionBucket)
		return b.ForEach(func(k, v []byte) error {
			var e map[string]json.RawMessage
			if json.Unmarshal(v, &e) != nil || e["fetched_at"] == nil {
				return nil
			}
			e["fetched_at"], _ = json.Marshal(time.Now().Add(-time.Hour))
			if dropMembers {
				delete(e, "members")
			}
			body, _ := json.Marshal(e)
			return b.Put(append([]byte(nil), k...), body)
		})
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Spec: §6.5 (Resolution cache), §7.2 (Response caching), §5 — two
// credentials whose views of team/x differ in the serving layer, in
// `overrides`, and in the deprecation members load one version 2 record
// through one cache directory. A load the cache serves under each
// credential carries that credential's own members in offline-first and
// offline-only, each credential revalidates with its own entity tag in
// always-revalidate, and the delivery directory keeps none of the members.
func TestCache_PerCallerMembers(t *testing.T) {
	t.Parallel()
	shared := sharedRecord(100)
	alice := map[string]any{
		"layer": "alice-personal", "overrides": []string{"team-finance"},
		"deprecated": true, "replaced_by": "team/y", "deprecation_warning": "team/x is deprecated; use team/y",
	}
	bob := map[string]any{"layer": "team-finance"}
	args := map[string]any{"id": "team/x"}

	t.Run("offline modes", func(t *testing.T) {
		t.Parallel()
		b := newCallerBridge(t, map[string]callerView{"alice": {shared, alice}, "bob": {shared, bob}})
		for caller, want := range map[string]map[string]any{"alice": alice, "bob": bob} {
			out, _ := b.load(t, caller, "always-revalidate", args)
			wantCallerMembers(t, caller+" fresh", out, want)
		}
		for _, mode := range []string{"offline-first", "offline-only"} {
			for caller, want := range map[string]map[string]any{"alice": alice, "bob": bob} {
				out, reqs := b.load(t, caller, mode, args)
				if len(reqs) != 0 {
					t.Errorf("%s %s: %d registry requests for a present entry", mode, caller, len(reqs))
				}
				wantCallerMembers(t, mode+" "+caller, out, want)
			}
		}
		ddir := deliveryDir(b.dir, shared)
		for _, name := range []string{"overrides", "deprecated", "replaced_by", "deprecation_warning", "etag"} {
			if _, err := os.Stat(filepath.Join(ddir, name)); !os.IsNotExist(err) {
				t.Errorf("the delivery directory holds %s (%v)", name, err)
			}
		}
		if layer, _ := os.ReadFile(filepath.Join(ddir, "layer")); len(layer) != 0 {
			t.Errorf("the delivery directory holds the version 2 layer member %q", layer)
		}
	})

	t.Run("each credential sends its own entity tag", func(t *testing.T) {
		t.Parallel()
		alice := map[string]any{"layer": "alice-personal", "overrides": []string{"team-finance"}}
		views := map[string]callerView{"alice": {shared, alice}, "bob": {shared, bob}}
		b := newCallerBridge(t, views)
		for _, caller := range []string{"alice", "bob"} {
			b.load(t, caller, "always-revalidate", args)
		}
		for _, caller := range []string{"alice", "bob"} {
			out, reqs := b.load(t, caller, "always-revalidate", args)
			wantCallerMembers(t, caller+" HEAD match", out, views[caller].members)
			if h, u, c := countRequests(reqs); h != 1 || u+c != 0 {
				t.Errorf("%s within the TTL: %d HEAD, %d GET; want a HEAD match", caller, h, u+c)
			}
		}
		expireEntries(t, b.s.resolutions, false)
		for _, caller := range []string{"alice", "bob"} {
			out, reqs := b.load(t, caller, "always-revalidate", args)
			wantCallerMembers(t, caller+" 304", out, views[caller].members)
			if len(reqs) != 1 || reqs[0].ifNoneMatch != b.stub.tag(views[caller]) {
				t.Errorf("%s past the TTL: requests %+v, want one GET with its own tag %s", caller, reqs, b.stub.tag(views[caller]))
			}
		}
	})

	// Two copies with one content hash share the reserved version 2
	// delivery directory. Once bob's load replaced the record there, the
	// entry of alice's reference confirms another record, so alice's lookup
	// is a miss: a fetch with no validator, or the cache-miss error offline.
	t.Run("replaced record", func(t *testing.T) {
		t.Parallel()
		later := sharedRecord(200)
		b := newCallerBridge(t, map[string]callerView{
			"alice": {shared, map[string]any{"layer": "alice-personal"}},
			"bob":   {later, map[string]any{"layer": "team-finance"}},
		})
		b.load(t, "alice", "always-revalidate", args)
		for _, step := range []struct {
			name, mode string
			expire     bool
		}{
			{"revalidation match", "always-revalidate", false},
			{"expired entry", "always-revalidate", true},
			{"offline-first", "offline-first", false},
			{"offline-only", "offline-only", false},
		} {
			if out, _ := b.load(t, "bob", "always-revalidate", args); out["error"] != nil {
				t.Fatalf("%s: bob's load: %v", step.name, out)
			}
			if step.expire {
				expireEntries(t, b.s.resolutions, false)
			}
			out, reqs := b.load(t, "alice", step.mode, args)
			if step.mode == "offline-only" {
				wantRefused(t, out, "network.offline_cache_miss")
				continue
			}
			wantCallerMembers(t, step.name, out, map[string]any{"layer": "alice-personal"})
			if h, u, c := countRequests(reqs); h != 0 || u != 1 || c != 0 {
				t.Errorf("%s: %d HEAD, %d unconditional, %d conditional GET; want one GET with no validator", step.name, h, u, c)
			}
		}
	})

	// An entry that records none of the members, as a release before the
	// scoped members wrote it, is a miss in every cache mode and in the
	// degraded-network fallback, whatever the delivery directory holds.
	t.Run("entry without members", func(t *testing.T) {
		t.Parallel()
		for _, mode := range []string{"always-revalidate", "offline-first", "offline-only", "unreachable"} {
			t.Run(mode, func(t *testing.T) {
				t.Parallel()
				b := newCallerBridge(t, map[string]callerView{"alice": {shared, bob}})
				b.load(t, "alice", "always-revalidate", args)
				expireEntries(t, b.s.resolutions, true)
				// The files an earlier release kept beside the record.
				ddir := deliveryDir(b.dir, shared)
				_ = os.WriteFile(filepath.Join(ddir, "etag"), []byte(b.stub.tag(callerView{shared, bob})), 0o644)
				_ = os.WriteFile(filepath.Join(ddir, "layer"), []byte("team-finance"), 0o644)
				switch mode {
				case "offline-only":
					out, _ := b.load(t, "alice", mode, args)
					wantRefused(t, out, "network.offline_cache_miss")
				case "unreachable":
					// The registry stops answering at the URL the entry was
					// recorded against, which the scope names.
					b.ts.Close()
					out, _ := b.load(t, "alice", "always-revalidate", args)
					wantRefused(t, out, "network.registry_unreachable")
				default:
					_, reqs := b.load(t, "alice", mode, args)
					if h, u, c := countRequests(reqs); h != 0 || u != 1 || c != 0 {
						t.Errorf("%d HEAD, %d unconditional, %d conditional GET; want one GET with no validator", h, u, c)
					}
				}
			})
		}
	})
}

// Spec: §6.5 (Resolution cache), §7.2 (Response caching) — a load that
// names a layer and is served from the cache carries no `overrides`, even
// after a bare load of the same copy, whose answer carried them, wrote the
// copy's delivery directory; the bare load served from the cache keeps its
// own. The bare `latest` write also leaves alone the entry that the
// layer-qualified exact-version load recorded on the copy key of the
// resolved version, so that entry still serves the named load offline.
func TestCache_LayerNamedLoadCarriesNoOverrides(t *testing.T) {
	t.Parallel()
	stub := twoCopies()
	stub.set(func(c *copyStub) { c.overrides = []string{"team-finance"} })
	s := newCopyBridge(t, stub, "always-revalidate")
	named := map[string]any{"id": "team/x", "layer": "alice-personal", "version": "1.3.0"}
	bare := map[string]any{"id": "team/x"}
	for _, args := range []map[string]any{named, bare} {
		if out := envelope(t, s.loadArtifact(args)); out["error"] != nil {
			t.Fatalf("prime %v: %v", args, out)
		}
	}
	for _, mode := range []string{"offline-first", "offline-only"} {
		s.cfg.cacheMode = mode
		out := envelope(t, s.loadArtifact(named))
		if out["error"] != nil || out["layer"] != "alice-personal" {
			t.Fatalf("%s named load: %v", mode, out)
		}
		if o, ok := out["overrides"]; ok {
			t.Errorf("%s: a load that names a layer carries overrides %v", mode, o)
		}
		if o, _ := envelope(t, s.loadArtifact(bare))["overrides"].([]string); len(o) != 1 || o[0] != "team-finance" {
			t.Errorf("%s: the bare load carries overrides %v, want [team-finance]", mode, o)
		}
	}
}

// Spec: §6.5 (Resolution cache) — the attestation members an entry records
// match a delivery directory that holds the same members, an absent member
// matches only an absent one, and members that do not parse match nothing.
func TestSameJSON(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"", "", true},
		{"", "[]", false},
		{`[{"digest": "sha256:a"}]`, `[{"digest":"sha256:a"}]`, true},
		{`[{"digest":"sha256:a"}]`, `[{"digest":"sha256:b"}]`, false},
		{`[`, `[`, false},
	} {
		if got := sameJSON(json.RawMessage(c.a), json.RawMessage(c.b)); got != c.want {
			t.Errorf("sameJSON(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// Spec: §6.5 (Content cache) — a write publishes the record whole under
// its name and removes everything else in the copy's directory: an earlier
// record, the flat files an earlier build kept, and a staging directory
// left behind long ago. A staging directory a concurrent writer may still
// own stays. A second write under the same name replaces the record.
func TestPutDelivery_PublishesOneRecord(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := cacheServer(t, dir, "", "")
	old := sealDelivery(sharedRecord(100))
	if err := s.cacheVerifiedRecord(old); err != nil {
		t.Fatal(err)
	}
	seg := filepath.Dir(deliveryDir(dir, old))
	fresh, stale := filepath.Join(seg, stagingPrefix+"fresh"), filepath.Join(seg, stagingPrefix+"stale")
	for _, d := range []string{fresh, stale} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	long := time.Now().Add(-2 * stagingMaxAge)
	if err := os.Chtimes(stale, long, long); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seg, "etag"), []byte(`"x"`), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := sealDelivery(sharedRecord(200))
	if err := s.cacheVerifiedRecord(rec); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(seg)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	want := []string{stagingPrefix + "fresh", recordName(rec.DeliveryHash, nil)}
	if fmt.Sprint(names) != fmt.Sprint(want) {
		t.Errorf("entries = %v, want %v", names, want)
	}
	if _, err := readCached(s, old); err == nil {
		t.Error("the replaced record still reads")
	}
	// A write of the same record keeps the published one, which a reader
	// in another process may hold open.
	marker := filepath.Join(deliveryDir(dir, rec), "marker")
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.cacheVerifiedRecord(rec); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("a write of the same record replaced the published one: %v", err)
	}
	rec.DeliverySignature = "resigned"
	if err := s.cacheVerifiedRecord(rec); err != nil {
		t.Fatal(err)
	}
	got, err := readCached(s, rec)
	if err != nil || got.DeliverySignature != "resigned" {
		t.Errorf("record after a write under the same name = %+v, %v", got, err)
	}
}

// Spec: §6.5 (Content cache) — a record that cannot be written or
// published fails the write.
func TestPutDelivery_WriteFailures(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := writeRecordFiles(filepath.Join(dir, "missing"), "team/x", deliveryFiles{}); err == nil {
		t.Error("a record written into a missing directory passed")
	}
	if err := (&contentCache{}).publishRecord(dir, filepath.Join(dir, "missing"), "name", nil); err == nil {
		t.Error("publishing a missing directory passed")
	}
}

// Spec: §6.5 (Content cache, Resolution cache) — two writers that store
// two version 2 records of one ID with one content hash at the same time,
// as two MCP servers sharing a cache do, never leave or show a mixed
// record: every read that succeeds, during the writes and after them,
// returns one writer's record whole, which passes the delivery check. The
// review's reproduction mixed the records in most runs.
func TestPutDelivery_ConcurrentWritersAndReaders(t *testing.T) {
	t.Parallel()
	recs := []loadArtifactResponse{sensitiveRecord(100), sensitiveRecord(200)}
	if recs[0].ContentHash != recs[1].ContentHash || recs[0].DeliveryHash == recs[1].DeliveryHash {
		t.Fatal("the records must share a content hash and differ in their delivery hash")
	}
	s := cacheServer(t, t.TempDir(), "", "")
	check := func(want loadArtifactResponse) error {
		got, err := s.cachedCopy(cachedRef{hash: want.ContentHash, ref: copyRefOf(want), members: membersOf(want)}, want.ID)
		if err != nil {
			return nil // a miss is allowed; a mixed record is not
		}
		if got.ArtifactRevision != want.ArtifactRevision || got.ManifestBody != want.ManifestBody ||
			got.Sensitivity != want.Sensitivity || got.DeliverySignature != want.DeliverySignature {
			return fmt.Errorf("read %s/%q/%q, want %s/%q/%q", got.ArtifactRevision, got.Sensitivity, got.DeliverySignature,
				want.ArtifactRevision, want.Sensitivity, want.DeliverySignature)
		}
		return s.verifyCachedRecord(*got, deliverOpts{})
	}
	for run := 0; run < 100; run++ {
		var writers, readers sync.WaitGroup
		stop := make(chan struct{})
		errs := make(chan error, 64)
		report := func(err error) {
			select {
			case errs <- err:
			default:
			}
		}
		for _, rec := range recs {
			writers.Add(1)
			go func(rec loadArtifactResponse) {
				defer writers.Done()
				for i := 0; i < 3; i++ {
					if err := s.cacheVerifiedRecord(rec); err != nil {
						report(err)
					}
				}
			}(rec)
		}
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				for _, rec := range recs {
					if err := check(rec); err != nil {
						report(fmt.Errorf("concurrent read: %w", err))
					}
				}
			}
		}()
		writers.Wait()
		close(stop)
		readers.Wait()
		for _, rec := range recs {
			if err := check(rec); err != nil {
				report(fmt.Errorf("final read: %w", err))
			}
		}
		close(errs)
		for err := range errs {
			t.Fatalf("run %d: %v", run, err)
		}
	}
}

// Spec: §6.5 (Resolution cache) — a record's name does not depend on the
// whitespace of its attestation members, and members that do not parse
// still name a record of their own.
func TestRecordName(t *testing.T) {
	t.Parallel()
	if recordName("sha256:d", json.RawMessage(`[{"digest": "a"}]`)) != recordName("sha256:d", json.RawMessage(`[{"digest":"a"}]`)) {
		t.Error("whitespace changed the name")
	}
	names := map[string]bool{}
	for _, a := range []string{"", `[`, `[{"digest":"a"}]`} {
		names[recordName("sha256:d", json.RawMessage(a))] = true
	}
	if len(names) != 3 || recordName("sha256:d", nil) == recordName("sha256:e", nil) {
		t.Errorf("records with different members or hashes share a name: %v", names)
	}
}

// Spec: §6.5 (Content cache) — a copy's directory that cannot take a new
// record fails the write, and pruning a directory that is gone does
// nothing.
func TestPutDelivery_UnwritableDirectory(t *testing.T) {
	t.Parallel()
	pruneRecords(filepath.Join(t.TempDir(), "missing"), "keep", time.Now())
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only directory")
	}
	dir := t.TempDir()
	s := cacheServer(t, dir, "", "")
	rec := sealDelivery(sharedRecord(100))
	if err := s.cacheVerifiedRecord(rec); err != nil {
		t.Fatal(err)
	}
	seg := filepath.Dir(deliveryDir(dir, rec))
	if err := os.Chmod(seg, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(seg, 0o755) })
	if err := s.cacheVerifiedRecord(sealDelivery(sharedRecord(200))); err == nil {
		t.Error("a record was written into a read-only directory")
	}
}

// sensitiveRecord is a sealed version 2 copy of team/x at sensitivity high,
// served at ingest time n with a delivery signature, so every file of its
// cached record holds a value.
func sensitiveRecord(n int64) loadArtifactResponse {
	rec := cachedRecord("team/x", "---\ntype: agent\nversion: 1.0.0\nsensitivity: high\n---\n", "shared body\n", nil)
	rec.ArtifactRevision = rev(n)
	rec = sealDelivery(rec)
	rec.DeliverySignature = fmt.Sprintf("signature-%d", n)
	return rec
}

// Spec: §6.5 (Content cache) — a record that lacks any file the writer
// writes, as one a concurrent prune or a stopped writer left partly
// removed, is a miss, never a record whose missing value reads as empty.
func TestLoadCopyFromCache_PartialRecordIsAMiss(t *testing.T) {
	t.Parallel()
	// The files every published record holds, listed here rather than read
	// from recordFileNames, so the test also fails when the list shrinks.
	for _, name := range []string{
		"record_version", "layer", "id", "frontmatter", "body", "delivery_hash",
		"delivery_signature", "sensitivity", "artifact_revision", "version", "type", "attestations",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			s := cacheServer(t, dir, "", "")
			rec := sensitiveRecord(100)
			if err := s.cacheVerifiedRecord(rec); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(deliveryDir(dir, rec), name)); err != nil {
				t.Fatal(err)
			}
			if got, err := readCached(s, rec); err == nil {
				t.Errorf("a record without %s read as %+v", name, got)
			}
		})
	}
}

// Spec: §6.5 (Content cache, Resolution cache) — a cached record that lost
// its sensitivity file is a miss: offline-first and always-revalidate fetch
// the artifact with no validator, deliver it, and cache it whole again,
// where the record read with an empty sensitivity was refused with
// materialize.content_hash_mismatch.
func TestCache_PartialRecordIsRefetched(t *testing.T) {
	t.Parallel()
	rec := cachedRecord("team/x", "---\ntype: agent\nversion: 1.0.0\nsensitivity: high\n---\n", "shared body\n", nil)
	rec.ArtifactRevision = rev(100)
	b := newCallerBridge(t, map[string]callerView{"alice": {rec, map[string]any{"layer": "alice-personal"}}})
	args := map[string]any{"id": "team/x"}
	if out, _ := b.load(t, "alice", "always-revalidate", args); out["error"] != nil {
		t.Fatalf("fresh load: %v", out)
	}
	for _, mode := range []string{"offline-first", "always-revalidate"} {
		if err := os.Remove(filepath.Join(deliveryDir(b.dir, sealDelivery(rec)), "sensitivity")); err != nil {
			t.Fatal(err)
		}
		out, reqs := b.load(t, "alice", mode, args)
		wantCallerMembers(t, mode, out, map[string]any{"layer": "alice-personal"})
		if h, u, c := countRequests(reqs); h != 0 || u != 1 || c != 0 {
			t.Errorf("%s: %d HEAD, %d unconditional, %d conditional GET; want one GET with no validator", mode, h, u, c)
		}
	}
}

// Spec: §6.5 (Content cache) — a fresh answer that passed verification is
// delivered when the cache cannot publish its record, and the cache keeps
// no record of it: an offline-only load afterwards misses.
func TestLoadArtifact_PublishFailureStillDelivers(t *testing.T) {
	t.Parallel()
	rec := cachedRecord("team/x", "---\ntype: agent\nversion: 1.0.0\n---\n", "body\n", nil)
	registry, _ := newCacheStub(t, rec)
	s := cacheServer(t, t.TempDir(), registry.URL, "always-revalidate")
	s.cache.rename = func(string, string) error { return errors.New("injected rename failure") }
	args := map[string]any{"id": "team/x", "version": "1.0.0"}
	wantServed(t, s.loadArtifact(args), "body\n")
	s.cfg.cacheMode = "offline-only"
	wantRefused(t, s.loadArtifact(args), "network.offline_cache_miss")
}

// Spec: §6.5 (Content cache) — the bucket-level files are replaced through a
// temporary file and a rename: a reader that races repeated writes of a
// resource and of a skill's SKILL.md reads each file whole or not at all,
// never truncated.
func TestContentCache_BucketFilesNeverTruncated(t *testing.T) {
	t.Parallel()
	cache, err := newContentCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const hash = "sha256:bucket"
	resource := strings.Repeat("resource line\n", 1<<16)
	skillRaw := strings.Repeat("skill line\n", 1<<16)
	bucket := filepath.Join(cache.dir, sanitizeHash(hash))
	files := map[string]string{
		filepath.Join(bucket, "resources", "data", "big.txt"): resource,
		filepath.Join(bucket, "skill_raw"):                    skillRaw,
	}
	put := func() error {
		if err := cache.put(hash, "fm", "body", map[string]string{"data/big.txt": resource}); err != nil {
			return err
		}
		return cache.putExtras(hash, cacheExtras{SkillRaw: skillRaw})
	}
	if err := put(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		for i := 0; i < 50; i++ {
			if err := put(); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			entries, _ := os.ReadDir(filepath.Join(bucket, "resources", "data"))
			if len(entries) != 1 {
				t.Errorf("resources/data holds %d entries, want the resource alone", len(entries))
			}
			return
		default:
		}
		for path, want := range files {
			if got, err := os.ReadFile(path); err == nil && string(got) != want {
				t.Fatalf("read %d of %d bytes of %s during a write", len(got), len(want), filepath.Base(path))
			}
		}
	}
}

// Spec: §6.5 (Content cache) — a resource whose file name is 255 bytes, the
// limit of the common file systems, is cached and read back: the temporary
// file each write renames into place does not lengthen the name.
func TestContentCache_LongResourceName(t *testing.T) {
	t.Parallel()
	name := "scripts/" + strings.Repeat("r", 255)
	rec := cachedRecord("team/x", "---\ntype: agent\nversion: 1.0.0\n---\n", "body\n", map[string]string{name: "print('x')\n"})
	s := cacheServer(t, t.TempDir(), "", "")
	if err := s.cacheVerifiedRecord(rec); err != nil {
		t.Fatalf("cacheVerifiedRecord: %v", err)
	}
	got, err := readCached(s, rec)
	if err != nil {
		t.Fatalf("readCached: %v", err)
	}
	if got.Resources[name] != "print('x')\n" {
		t.Errorf("resources = %v, want %s", got.Resources, name)
	}
}
