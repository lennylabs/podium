package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/lennylabs/podium/internal/revmark"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
	"github.com/lennylabs/podium/pkg/version"
)

// copyStub is a 0.8.0 registry stub that holds copies of one ID in several
// layers (§4.6 Same-ID copies). A load that names a layer reads that layer's
// copy and answers registry.not_found when the layer holds none; a load that
// names none reads the copy of serving. A request with
// X-Podium-Delivery-Record: 3 is answered with a version 3 record. legacy
// makes the stub answer as a registry before 0.8.0: it ignores the layer
// parameter and the header and serves a version 2 record with a layer
// member. forceLayer, when set, makes a version 3 answer frame that layer
// whatever the request named.
type copyStub struct {
	mu         sync.Mutex
	serving    string
	copies     map[string]loadArtifactResponse
	overrides  []string
	legacy     bool
	forceLayer string
	requests   []*http.Request
}

func (c *copyStub) set(fn func(*copyStub)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fn(c)
}

// answer returns the record and the body the stub serves for r, and false
// when the named layer holds no copy.
func (c *copyStub) answer(t *testing.T, r *http.Request) (loadArtifactResponse, string, bool) {
	layer := r.URL.Query().Get("layer")
	if c.legacy || layer == "" {
		layer = c.serving
	}
	rec, ok := c.copies[layer]
	if !ok {
		return rec, "", false
	}
	members := map[string]any{"layer": layer}
	if r.URL.Query().Get("layer") == "" && len(c.overrides) > 0 {
		members["overrides"] = c.overrides
	}
	if !c.legacy && version.RequestedRecordVersion(r.Header.Get(deliveryRecordHeader)) == version.DeliveryRecordV3 {
		rec.RecordVersion, rec.Layer = version.DeliveryRecordV3, layer
		rec.ContentDigest = stubContentDigest(rec)
		if c.forceLayer != "" {
			rec.Layer, members["layer"] = c.forceLayer, c.forceLayer
		}
		rec = sealDelivery(rec)
		members["delivery_record"] = 3
	} else {
		rec = sealDelivery(rec)
	}
	return rec, servedJSON(t, rec, members), true
}

// copyTag is the entity tag the stub serves for rec, which covers the record
// version and the layer, as the registry's tag does (§7.2 Response caching).
func copyTag(rec loadArtifactResponse) string {
	sum := sha256.Sum256([]byte(rec.Layer + "|" + rec.ArtifactRevision + "|" + string(rune('0'+rec.RecordVersion))))
	return `"` + rec.ContentHash + "+" + hex.EncodeToString(sum[:])[:32] + `"`
}

func (c *copyStub) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.requests = append(c.requests, r.Clone(r.Context()))
		rec, body, ok := c.answer(t, r)
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"registry.not_found","message":"artifact not found"}`))
			return
		}
		w.Header().Set("ETag", copyTag(rec))
		w.Header().Set("X-Podium-Content-Hash", rec.ContentHash)
		if r.Method == http.MethodHead {
			return
		}
		if inm := r.Header.Get("If-None-Match"); inm != "" && inm == copyTag(rec) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	})
}

// seen returns the requests the stub received.
func (c *copyStub) seen() []*http.Request {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*http.Request(nil), c.requests...)
}

// layerCopy is a copy of team/x at ver served at ingest time n, whose body
// names the layer.
func layerCopy(layer, ver string, n int64) loadArtifactResponse {
	rec := cachedRecord("team/x", "---\ntype: agent\nversion: "+ver+"\n---\n", "body of "+layer+"\n", nil)
	rec.ArtifactRevision = rev(n)
	return rec
}

// newCopyBridge starts stub and returns a bridge over a fresh cache in mode.
func newCopyBridge(t *testing.T, stub *copyStub, mode string) *mcpServer {
	t.Helper()
	ts := httptest.NewServer(stub.handler(t))
	t.Cleanup(ts.Close)
	return freshBridge(t, t.TempDir(), ts.URL, mode)
}

// twoCopies serves team/x from alice-personal at revision 300 and holds an
// older copy in team-finance at revision 100.
func twoCopies() *copyStub {
	return &copyStub{
		serving:   "alice-personal",
		copies:    map[string]loadArtifactResponse{"alice-personal": layerCopy("alice-personal", "1.3.0", 300), "team-finance": layerCopy("team-finance", "1.2.0", 100)},
		overrides: []string{"team-finance"},
	}
}

// Spec: §5 (Layer in load_artifact), §7.2, §4.7.10 — the layer argument
// reaches the registry as the layer parameter, every load asks for a
// version 3 record, and the result carries the serving layer and the
// overridden layers. A bare load serves the copy of the serving layer.
func TestLoadArtifact_LayerArgument(t *testing.T) {
	t.Parallel()
	stub := twoCopies()
	s := newCopyBridge(t, stub, "")
	bare := envelope(t, s.loadArtifact(loadArgs("team/x", "")))
	if bare["manifest_body"] != "body of alice-personal\n" || bare["layer"] != "alice-personal" {
		t.Fatalf("bare load = %v, want the alice-personal copy", bare)
	}
	if o, _ := bare["overrides"].([]string); len(o) != 1 || o[0] != "team-finance" {
		t.Errorf("overrides = %v, want [team-finance]", bare["overrides"])
	}
	named := envelope(t, s.loadArtifact(map[string]any{"id": "team/x", "layer": "team-finance"}))
	if named["manifest_body"] != "body of team-finance\n" || named["layer"] != "team-finance" {
		t.Fatalf("named load = %v, want the team-finance copy", named)
	}
	if _, ok := named["overrides"]; ok {
		t.Errorf("a named load carries overrides: %v", named)
	}
	reqs := stub.seen()
	if got := reqs[len(reqs)-1].URL.Query().Get("layer"); got != "team-finance" {
		t.Errorf("layer parameter = %q, want team-finance", got)
	}
	for _, r := range reqs {
		if r.Header.Get(deliveryRecordHeader) != version.DeliveryRecordHeaderValue() {
			t.Errorf("%s %s did not name the highest record version this build implements", r.Method, r.URL)
		}
		if r.URL.Query().Get("layer") == "" && r.URL.Query().Has("layer") {
			t.Errorf("%s sent an empty layer parameter", r.URL)
		}
	}
	if out := envelope(t, s.loadArtifact(map[string]any{"id": "team/x", "layer": "org-defaults"})); out["code"] != "registry.not_found" {
		t.Errorf("a layer with no copy = %v, want registry.not_found", out)
	}
}

// Spec: §6.4 (Collisions with registry-side artifacts), §5 (Layer in
// load_artifact) — with the workspace overlay holding team/x, a bare load is
// answered by the overlay, and a load that names a registry layer is answered
// by that layer's copy and never by the overlay.
func TestLoadArtifact_LayerBypassesOverlay(t *testing.T) {
	t.Parallel()
	stub := twoCopies()
	s := newCopyBridge(t, stub, "")
	s.overlay = []filesystem.ArtifactRecord{{
		ID:            "team/x",
		ArtifactBytes: []byte("---\ntype: agent\nversion: 9.0.0\n---\n"),
		AuthoredBytes: []byte("---\ntype: agent\nversion: 9.0.0\n---\n"),
		Artifact:      &manifest.Artifact{Type: manifest.TypeAgent, Version: "9.0.0", Body: "body of the overlay\n"},
	}}
	if bare := envelope(t, s.loadArtifact(loadArgs("team/x", ""))); bare["layer"] != "overlay" {
		t.Errorf("bare load = %v, want the overlay copy", bare)
	}
	named := envelope(t, s.loadArtifact(map[string]any{"id": "team/x", "layer": "team-finance"}))
	if named["layer"] != "team-finance" || named["manifest_body"] != "body of team-finance\n" {
		t.Errorf("named load = %v, want the team-finance copy", named)
	}
	reqs := stub.seen()
	if len(reqs) == 0 || reqs[len(reqs)-1].URL.Query().Get("layer") != "team-finance" {
		t.Errorf("the named load sent no request for team-finance: %v", reqs)
	}
}

// Spec: §6.4 (Overlay layer label), §4.6 (Layer IDs) — the overlay's copy
// carries layer "overlay" and no overrides; a layer argument that breaks the
// layer ID rule, the reserved "overlay" included, is answered as a missing
// layer before any request, and the overlay does not answer it.
func TestLoadArtifact_OverlayLabelAndInvalidLayerArgument(t *testing.T) {
	t.Parallel()
	stub := twoCopies()
	s := newCopyBridge(t, stub, "")
	s.overlay = []filesystem.ArtifactRecord{{
		ID:            "team/x",
		ArtifactBytes: []byte("---\ntype: agent\nversion: 9.0.0\n---\n"),
		AuthoredBytes: []byte("---\ntype: agent\nversion: 9.0.0\n---\n"),
		Artifact:      &manifest.Artifact{Type: manifest.TypeAgent, Version: "9.0.0", Body: "body of the overlay\n"},
	}}
	bare := envelope(t, s.loadArtifact(loadArgs("team/x", "")))
	if _, has := bare["overrides"]; bare["layer"] != "overlay" || has {
		t.Errorf("overlay load = %v, want layer overlay and no overrides", bare)
	}
	for _, l := range []string{"overlay", "Team-Finance", "team finance", "team%20finance"} {
		out := envelope(t, s.loadArtifact(map[string]any{"id": "team/x", "layer": l}))
		if msg, _ := out["message"].(string); !strings.HasPrefix(msg, "registry.not_found") && out["code"] != "registry.not_found" {
			t.Errorf("layer %q = %v, want registry.not_found", l, out)
		}
	}
	if n := len(stub.seen()); n != 0 {
		t.Errorf("the refused loads sent %d requests, want none", n)
	}
}

// Spec: §5.0, §6.4 (Collisions with registry-side artifacts) — with the
// workspace overlay holding team/x, a bare resources/read is answered by the
// overlay without a registry request, as a bare load_artifact is, and a read
// that names a registry layer is answered by that layer's copy.
func TestResourcesRead_BareReadServesOverlay(t *testing.T) {
	t.Parallel()
	stub := twoCopies()
	s := newCopyBridge(t, stub, "")
	doc := "---\ntype: agent\nversion: 9.0.0\n---\n\nbody of the overlay\n"
	s.overlay = []filesystem.ArtifactRecord{{
		ID:            "team/x",
		ArtifactBytes: []byte(doc),
		AuthoredBytes: []byte(doc),
		Artifact:      &manifest.Artifact{Type: manifest.TypeAgent, Version: "9.0.0", Body: "body of the overlay\n"},
	}}
	bare := envelope(t, s.handleResourcesRead([]byte(`{"uri":"podium://artifact/team/x"}`)))
	contents, _ := bare["contents"].([]map[string]any)
	if len(contents) != 1 || contents[0]["text"] != doc {
		t.Fatalf("bare read = %v, want the overlay document", bare)
	}
	if n := len(stub.seen()); n != 0 {
		t.Errorf("the bare read sent %d registry requests, want none", n)
	}
	named := envelope(t, s.handleResourcesRead([]byte(`{"uri":"podium://artifact/team/x@layer:team-finance"}`)))
	contents, _ = named["contents"].([]map[string]any)
	if len(contents) != 1 || !strings.Contains(contents[0]["text"].(string), "version: 1.2.0") {
		t.Fatalf("named read = %v, want the team-finance copy", named)
	}
}

// Spec: §5.0, §5 — an overlay mcp-server artifact is refused by a bare
// resources/read with the error a missing ID returns, as load_artifact
// refuses it, and the SKILL.md is the text of an overlay skill.
func TestResourcesRead_OverlayTypes(t *testing.T) {
	t.Parallel()
	s := newCopyBridge(t, twoCopies(), "")
	skill := "---\nname: x\ndescription: d\n---\n\nskill prose\n"
	s.overlay = []filesystem.ArtifactRecord{
		{ID: "team/mcp", ArtifactBytes: []byte("---\ntype: mcp-server\n---\n"), Artifact: &manifest.Artifact{Type: manifest.TypeMCPServer}},
		{ID: "team/skill", ArtifactBytes: []byte("---\ntype: skill\n---\n"), SkillBytes: []byte(skill), Artifact: &manifest.Artifact{Type: manifest.TypeSkill}},
	}
	if out := envelope(t, s.handleResourcesRead([]byte(`{"uri":"podium://artifact/team/mcp"}`))); !strings.Contains(errorMessageText(out), "registry.not_found") {
		t.Errorf("overlay mcp-server read = %v, want registry.not_found", out)
	}
	out := envelope(t, s.handleResourcesRead([]byte(`{"uri":"podium://artifact/team/skill"}`)))
	if contents, _ := out["contents"].([]map[string]any); len(contents) != 1 || contents[0]["text"] != skill {
		t.Errorf("overlay skill read = %v, want its SKILL.md", out)
	}
}

// Spec: §6.1.1, §4.7.11 (Workspace overlay) — a resources/read of an ID whose
// overlay package the policy did not apply carries the overlay warning, as a
// load_artifact of the ID does.
func TestResourcesRead_SkippedOverlayWarns(t *testing.T) {
	t.Parallel()
	s := newCopyBridge(t, twoCopies(), "")
	s.overlaySkipped = map[string]bool{"team/x": true}
	out := envelope(t, s.handleResourcesRead([]byte(`{"uri":"podium://artifact/team/x"}`)))
	if w, _ := out["attestation_warning"].(string); !strings.Contains(w, "team/x") || !strings.Contains(w, "constraint overlay") {
		t.Errorf("attestation_warning = %v, want the overlay warning for team/x", out["attestation_warning"])
	}
}

// Spec: §5 (Layer in load_artifact) — a layer argument that is not a string
// is refused with registry.invalid_argument before any request, rather than
// sent as its printed form; a null layer reads as absent.
// Matrix: §6.10 (registry.invalid_argument)
func TestLoadArtifact_NonStringLayerRefused(t *testing.T) {
	t.Parallel()
	stub := twoCopies()
	s := newCopyBridge(t, stub, "")
	for _, c := range []struct {
		v    any
		want string
	}{
		{5, "got a number"}, {float64(5), "got a number"}, {true, "got a boolean"},
		{[]any{"team-finance"}, "got an array"}, {map[string]any{"id": "team-finance"}, "got an object"},
		{struct{}{}, "got a value that is not a string"},
	} {
		out := envelope(t, s.loadArtifact(map[string]any{"id": "team/x", "layer": c.v}))
		if msg, _ := out["message"].(string); out["code"] != "registry.invalid_argument" || !strings.Contains(msg, c.want) {
			t.Errorf("layer %#v = %v, want registry.invalid_argument naming %q", c.v, out, c.want)
		}
	}
	if n := len(stub.seen()); n != 0 {
		t.Errorf("the refused loads sent %d requests, want none", n)
	}
	if out := envelope(t, s.loadArtifact(map[string]any{"id": "team/x", "layer": nil})); out["layer"] != "alice-personal" {
		t.Errorf("a null layer = %v, want the serving copy", out)
	}
}

// Spec: §4.7.10 (Record version negotiation, Layer verification setting),
// §4.7.11 (Request binding) — against a registry before 0.8.0, a bare load
// accepts the version 2 record under the default setting and refuses it when
// the setting is true; a load that names a layer refuses it under either
// setting. The refusal carries served 2 and required 3. A version 3 record
// of another layer than the one named is refused with the constraint layer.
// Matrix: §6.10 (materialize.request_mismatch)
func TestLoadArtifact_Version2AndLayerRefusals(t *testing.T) {
	t.Parallel()
	stub := twoCopies()
	stub.legacy = true
	s := newCopyBridge(t, stub, "")
	wantServed(t, s.loadArtifact(loadArgs("team/x", "")), "body of alice-personal\n")
	wantVersion2Refusal(t, s.loadArtifact(map[string]any{"id": "team/x", "layer": "team-finance"}))

	strict := newCopyBridge(t, twoCopiesLegacy(), "")
	strict.cfg.requireLayerVerification = true
	wantVersion2Refusal(t, strict.loadArtifact(loadArgs("team/x", "")))

	moved := twoCopies()
	moved.forceLayer = "alice-personal"
	m := newCopyBridge(t, moved, "")
	wantRefusal(t, m.loadArtifact(map[string]any{"id": "team/x", "layer": "team-finance"}), "materialize.request_mismatch", "layer")
}

// twoCopiesLegacy is twoCopies answered as a registry before 0.8.0.
func twoCopiesLegacy() *copyStub {
	c := twoCopies()
	c.legacy = true
	return c
}

// wantVersion2Refusal fails unless out refuses a version 2 record with the
// delivery_record constraint and its details.
func wantVersion2Refusal(t *testing.T, out any) {
	t.Helper()
	wantRefusal(t, out, "materialize.request_mismatch", "delivery_record")
	d, _ := envelope(t, out)["details"].(map[string]any)
	if d["served"] != 2 || d["required"] != 3 {
		t.Errorf("details = %v, want served 2 and required 3", d)
	}
	if msg, _ := envelope(t, out)["message"].(string); !strings.Contains(msg, "before 0.8.0") || !strings.Contains(msg, "removed the request header") {
		t.Errorf("message %q does not name both causes of a version 2 record", msg)
	}
}

// Spec: §6.5 (Content cache, Resolution cache) — two copies with one content
// hash keep their own delivery directories, so a layer-qualified load and a
// bare load each serve their own record from the cache.
func TestCache_DeliveryDirectoryPerCopy(t *testing.T) {
	t.Parallel()
	stub := twoCopies()
	shared := layerCopy("shared", "1.0.0", 100)
	stub.copies = map[string]loadArtifactResponse{"alice-personal": shared, "team-finance": shared}
	s := newCopyBridge(t, stub, "")
	bare := envelope(t, s.loadArtifact(loadArgs("team/x", "")))
	named := envelope(t, s.loadArtifact(map[string]any{"id": "team/x", "layer": "team-finance", "version": "1.0.0"}))
	if bare["layer"] != "alice-personal" || named["layer"] != "team-finance" {
		t.Fatalf("layers = %v, %v", bare["layer"], named["layer"])
	}
	bucket := filepath.Join(s.cfg.cacheDir, sanitizeHash(shared.ContentHash), "delivery")
	for _, ref := range []string{"alice-personal", "team-finance"} {
		if entries, err := os.ReadDir(filepath.Join(bucket, deliverySegment(ref, "team/x"))); err != nil || len(entries) != 1 {
			t.Errorf("no delivery directory for %s: %v", ref, err)
		}
	}
	s.cfg.cacheMode = "offline-only"
	off := envelope(t, s.loadArtifact(map[string]any{"id": "team/x", "layer": "team-finance", "version": "1.0.0"}))
	if off["layer"] != "team-finance" {
		t.Errorf("offline qualified load = %v, want the cached team-finance copy", off)
	}
	bareEntry, _ := s.resolutions.resolveCopy("team/x", "", "", time.Now(), 0, true)
	if _, err := s.loadCopyFromCache(shared.ContentHash, "alice-personal", "team/x", bareEntry.members.DeliveryHash, nil); err != nil {
		t.Errorf("cached alice-personal copy: %v", err)
	}
	// The directory of one copy never answers a lookup of another.
	if err := os.Rename(filepath.Join(bucket, deliverySegment("team-finance", "team/x")), filepath.Join(bucket, deliverySegment("other", "team/x"))); err != nil {
		t.Fatal(err)
	}
	namedEntry, _ := s.resolutions.resolveCopy("team/x", "1.0.0", "team-finance", time.Now(), 0, true)
	if _, err := s.loadCopyFromCache(shared.ContentHash, "other", "team/x", namedEntry.members.DeliveryHash, nil); err == nil {
		t.Error("a directory holding another copy's record was read")
	}
}

// Spec: §6.5 (Revision marks) — a mark is kept per layer, so after the
// serving layer moves to a lower layer's older copy the version 3 answer is
// accepted; a version 2 answer attests no layer and is compared with the
// greatest mark of every layer, so an older version 2 record is refused.
func TestRevisionMarks_PerLayer(t *testing.T) {
	t.Parallel()
	stub := twoCopies()
	s := newCopyBridge(t, stub, "")
	wantServed(t, s.loadArtifact(loadArgs("team/x", "")), "body of alice-personal\n")
	stub.set(func(c *copyStub) { c.serving = "team-finance" })
	wantServed(t, s.loadArtifact(loadArgs("team/x", "")), "body of team-finance\n")
	for ref, n := range map[string]uint64{"alice-personal": 300, "team-finance": 100} {
		if got, ok := s.resolutions.Reference(s.markKey("", ref, "team/x"), noSession); !ok || got != n {
			t.Errorf("mark of %s = %d, %v; want %d", ref, got, ok, n)
		}
	}
	stub.set(func(c *copyStub) {
		c.legacy = true
		c.copies["team-finance"] = layerCopy("team-finance", "1.2.0", 200)
	})
	wantStale(t, s.loadArtifact(loadArgs("team/x", "")), 300)
	stub.set(func(c *copyStub) { c.copies["team-finance"] = layerCopy("team-finance", "1.4.0", 400) })
	wantServed(t, s.loadArtifact(loadArgs("team/x", "")), "body of team-finance\n")
	if got, ok := s.resolutions.Reference(s.markKey("", revmark.ReservedLayer, "team/x"), noSession); !ok || got != 400 {
		t.Errorf("reserved mark = %d, %v; want 400", got, ok)
	}
}

// Spec: §6.5 (Revision marks) — within a session, a version 2 answer is
// compared with the greatest session reference of every layer.
func TestRevisionMarks_Version2SessionAcrossLayers(t *testing.T) {
	t.Parallel()
	stub := twoCopies()
	s := newCopyBridge(t, stub, "")
	wantServed(t, s.loadArtifact(loadArgs("team/x", "S")), "body of alice-personal\n")
	stub.set(func(c *copyStub) {
		c.legacy = true
		c.copies["alice-personal"] = layerCopy("alice-personal", "1.3.0", 250)
	})
	wantStale(t, s.loadArtifact(loadArgs("team/x", "S")), 300)
}

// Spec: §6.5 (Revision marks) — the server logs a line when the serving
// layer of an accepted version 3 latest answer differs from the previous one
// under the same scope; a load that names a layer is not compared.
func TestRevisionMarks_LayerChangeLogLine(t *testing.T) {
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	stub := twoCopies()
	s := newCopyBridge(t, stub, "")
	wantServed(t, s.loadArtifact(loadArgs("team/x", "")), "body of alice-personal\n")
	wantServed(t, s.loadArtifact(map[string]any{"id": "team/x", "layer": "team-finance"}), "body of team-finance\n")
	if strings.Contains(buf.String(), "served from") {
		t.Fatalf("a named load logged a change: %s", buf.String())
	}
	stub.set(func(c *copyStub) { c.serving = "team-finance" })
	wantServed(t, s.loadArtifact(loadArgs("team/x", "")), "body of team-finance\n")
	if want := `podium-mcp: team/x: served from layer "team-finance" (was "alice-personal")`; !strings.Contains(buf.String(), want) {
		t.Errorf("log = %q, want %q", buf.String(), want)
	}
}

// Spec: §6.5 (Resolution cache), §7.2 (Response caching) — a HEAD keeps the
// cached record only when its full entity tag equals the stored tag, so a
// move between two copies with one content hash is answered with a full GET.
func TestHeadRevalidation_ComparesTheFullTag(t *testing.T) {
	t.Parallel()
	stub := twoCopies()
	shared := layerCopy("shared", "1.0.0", 100)
	stub.copies = map[string]loadArtifactResponse{"alice-personal": shared, "team-finance": shared}
	s := newCopyBridge(t, stub, "always-revalidate")
	out := envelope(t, s.loadArtifact(loadArgs("team/x", "")))
	if out["layer"] != "alice-personal" {
		t.Fatalf("first load = %v", out)
	}
	gets := func() int {
		n := 0
		for _, r := range stub.seen() {
			if r.Method == http.MethodGet {
				n++
			}
		}
		return n
	}
	before := gets()
	if out := envelope(t, s.loadArtifact(loadArgs("team/x", ""))); out["layer"] != "alice-personal" || gets() != before {
		t.Fatalf("an unchanged tag refetched: %v, GETs %d -> %d", out, before, gets())
	}
	stub.set(func(c *copyStub) { c.serving = "team-finance" })
	if out := envelope(t, s.loadArtifact(loadArgs("team/x", ""))); out["layer"] != "team-finance" || gets() != before+1 {
		t.Errorf("a changed tag with one content hash = %v, GETs %d -> %d; want one full GET", out, before, gets())
	}
}

// Spec: §6.5 (Revision marks) — the 64-mark cap applies per registry and
// artifact ID across every scope and layer, and a mark of an earlier key
// form is neither read nor counted.
func TestRevisionMarks_CapAcrossScopesAndLayers(t *testing.T) {
	t.Parallel()
	r := newResolutionCache(t.TempDir())
	defer func() { _ = r.Close() }()
	now := time.Now()
	key := func(i int) revmark.Key {
		return revmark.Key{Registry: "https://r", ArtifactID: "team/x", Scope: "a-" + string(rune('a'+i%8)), Layer: "layer-" + string(rune('a'+i/8))}
	}
	if err := r.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(revmark.Bucket()).Put([]byte("https://r\x00team/x\x00a-a"), []byte("1 0"))
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= revmark.MaxMarksPerArtifact; i++ {
		r.PutLatestAdvancingIn("", key(i), "", "team/x", "1.0.0", "sha256:x", uint64(100+i), now.Add(time.Duration(i)*time.Minute))
	}
	held := 0
	_ = r.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(revmark.Bucket()).Cursor()
		prefix := key(0).ArtifactPrefix()
		for k, _ := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, _ = c.Next() {
			if _, ok := revmark.DecodeKey(k); ok {
				held++
			}
		}
		return nil
	})
	if held != revmark.MaxMarksPerArtifact {
		t.Errorf("marks held = %d, want %d", held, revmark.MaxMarksPerArtifact)
	}
	if _, ok := r.Reference(key(0), ""); ok {
		t.Error("the least recently used mark survived the cap")
	}
	if got, ok := r.Reference(key(revmark.MaxMarksPerArtifact), ""); !ok || got != uint64(100+revmark.MaxMarksPerArtifact) {
		t.Errorf("newest mark = %d, %v", got, ok)
	}
	if _, ok := r.ReferenceAnyLayer(revmark.Key{Registry: "https://r", ArtifactID: "team/x", Scope: "a-a"}, ""); !ok {
		t.Error("ReferenceAnyLayer found no mark of the scope")
	}
}

// Spec: §5.0 — resources/read of a layer-qualified URI loads the named
// layer's copy, binds it to the layer, and returns its text.
func TestResourcesRead_LayerQualifiedURI(t *testing.T) {
	t.Parallel()
	stub := twoCopies()
	s := newCopyBridge(t, stub, "")
	out := envelope(t, s.resourcesRead([]byte(`{"uri":"podium://artifact/team/x@layer:team-finance"}`)))
	contents, _ := out["contents"].([]map[string]any)
	// The stub's ARTIFACT.md names the version of each copy, and the text is
	// that document (§5.0).
	if len(contents) != 1 || !strings.Contains(contents[0]["text"].(string), "version: 1.2.0") {
		t.Fatalf("read = %v, want the team-finance copy", out)
	}
	reqs := stub.seen()
	if got := reqs[len(reqs)-1].URL.Query().Get("layer"); got != "team-finance" {
		t.Errorf("layer parameter = %q", got)
	}
	bad := envelope(t, s.resourcesRead([]byte(`{"uri":"podium://artifact/team/x@layer:team%2dfinance"}`)))
	if !strings.Contains(errorMessageText(bad), "registry.invalid_argument") {
		t.Errorf("malformed qualifier = %v, want registry.invalid_argument", bad)
	}
	stub.set(func(c *copyStub) { c.legacy = true })
	wantVersion2Refusal(t, s.resourcesRead([]byte(`{"uri":"podium://artifact/team/x@layer:team-finance"}`)))
}

// Spec: §5 — with a workspace overlay configured, the load_domain merge keeps
// the serving layer of each registry notable entry.
func TestLoadDomain_OverlayKeepsLayer(t *testing.T) {
	t.Parallel()
	srv := fakeRegistry(t, map[string]any{
		"path":       "finance",
		"subdomains": []map[string]any{},
		"notable":    []map[string]any{{"id": "finance/x", "type": "skill", "layer": "team-finance", "summary": "x", "source": "signal"}},
	}, nil)
	srv.overlayDomains = map[string]*manifest.Domain{"finance": {Body: "Local notes"}}
	resp := decodeDomain(t, srv.loadDomain(map[string]any{"path": "finance"}))
	if got := notableIDs(resp)["finance/x"].Layer; got != "team-finance" {
		t.Errorf("notable layer = %q, want team-finance", got)
	}
}

// Spec: §5, §4.5.4 — an overlay DOMAIN.md include: that matches a registry
// notable entry keeps that entry, with its serving layer and its notable
// source, rather than replacing it with the catalog descriptor, which names
// no layer.
func TestLoadDomain_OverlayIncludeKeepsLayer(t *testing.T) {
	t.Parallel()
	srv := fakeRegistry(t, map[string]any{
		"path":       "finance",
		"subdomains": []map[string]any{},
		"notable":    []map[string]any{{"id": "finance/x", "type": "skill", "layer": "team-finance", "summary": "x", "source": "signal"}},
	}, []catalogEntry{{ID: "finance/x", Type: "skill", Summary: "x"}})
	srv.overlayDomains = map[string]*manifest.Domain{"finance": {Include: []string{"finance/*"}}}
	resp := decodeDomain(t, srv.loadDomain(map[string]any{"path": "finance"}))
	got := notableIDs(resp)["finance/x"]
	if got.Layer != "team-finance" || got.Source != "signal" {
		t.Errorf("notable entry = %+v, want layer team-finance and source signal", got)
	}
}

// Spec: §5, §4.5.4 — an overlay DOMAIN.md include: that adds a registry
// artifact the notable list does not hold gives it the serving layer that the
// /v1/catalog descriptor names.
func TestLoadDomain_OverlayIncludeAddsLayer(t *testing.T) {
	t.Parallel()
	srv := fakeRegistry(t, map[string]any{
		"path":       "finance",
		"subdomains": []map[string]any{},
		"notable":    []map[string]any{{"id": "finance/x", "type": "skill", "layer": "team-finance", "summary": "x", "source": "signal"}},
	}, []catalogEntry{{ID: "finance/x", Type: "skill", Layer: "team-finance", Summary: "x"}, {ID: "finance/y", Type: "agent", Layer: "org-defaults", Summary: "y"}})
	srv.overlayDomains = map[string]*manifest.Domain{"finance": {Include: []string{"finance/*"}}}
	resp := decodeDomain(t, srv.loadDomain(map[string]any{"path": "finance"}))
	if got := notableIDs(resp)["finance/y"]; got.Layer != "org-defaults" {
		t.Errorf("included entry = %+v, want layer org-defaults", got)
	}
}

// Spec: §5, §6.4 (Overlay layer label), §4.5.4 — an overlay record of an ID
// the registry lists as notable shadows the registry's entry, so the notable
// entry describes the overlay copy and carries the overlay label as its
// serving layer.
func TestLoadDomain_OverlayRecordShadowsNotable(t *testing.T) {
	t.Parallel()
	srv := fakeRegistry(t, map[string]any{
		"path":       "finance",
		"subdomains": []map[string]any{},
		"notable":    []map[string]any{{"id": "finance/x", "type": "skill", "layer": "team-finance", "summary": "registry copy", "source": "signal"}},
	}, nil)
	srv.overlay = []filesystem.ArtifactRecord{{
		ID:       "finance/x",
		Artifact: &manifest.Artifact{Type: manifest.TypeAgent, Version: "9.0.0", Description: "overlay copy"},
	}}
	resp := decodeDomain(t, srv.loadDomain(map[string]any{"path": "finance"}))
	got := notableIDs(resp)["finance/x"]
	if !got.Overlay || got.Summary != "overlay copy" || got.Layer != "overlay" {
		t.Errorf("notable entry = %+v, want the overlay copy", got)
	}
	if len(resp.Notable) != 1 {
		t.Errorf("notable = %+v, want one entry", resp.Notable)
	}
}

// Spec: §6.2, §4.7.10 (Layer verification setting) — the flag and the
// configuration file take precedence over PODIUM_REQUIRE_LAYER_VERIFICATION,
// which takes precedence over defaults.require_layer_verification; an empty
// value counts as unset; any other value refuses startup.
func TestLoadConfig_RequireLayerVerification(t *testing.T) {
	for _, c := range []struct {
		name, env, file, syncYAML string
		want                      bool
		refused                   bool
	}{
		{name: "default", want: false},
		{name: "env", env: "true", want: true},
		{name: "sync.yaml", syncYAML: "true", want: true},
		{name: "env beats sync.yaml", env: "false", syncYAML: "true", want: false},
		{name: "config file beats env", file: "true", env: "false", want: true},
		{name: "empty config file value is unset", file: `""`, env: "true", want: true},
		{name: "invalid env", env: "1", refused: true},
		{name: "invalid config file", file: "maybe", refused: true},
		{name: "invalid sync.yaml", syncYAML: "on", refused: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			hermetic(t)
			t.Setenv("PODIUM_REGISTRY", "http://127.0.0.1:1")
			t.Setenv("PODIUM_REQUIRE_LAYER_VERIFICATION", c.env)
			if c.file != "" {
				cfgPath := filepath.Join(t.TempDir(), "podium-mcp.yaml")
				writeSyncFile(t, cfgPath, "require-layer-verification: "+c.file+"\n")
				t.Setenv("PODIUM_CONFIG", cfgPath)
			}
			if c.syncYAML != "" {
				writeSyncFile(t, filepath.Join(os.Getenv("HOME"), ".podium", "sync.yaml"), "defaults:\n  require_layer_verification: "+c.syncYAML+"\n")
			}
			cfg, err := loadConfig(testPaths(t))
			if c.refused {
				if err == nil || !strings.Contains(err.Error(), "layer verification setting must be true | false") {
					t.Fatalf("err = %v, want a refusal of the setting", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("loadConfig: %v", err)
			}
			if cfg.requireLayerVerification != c.want {
				t.Errorf("requireLayerVerification = %v, want %v", cfg.requireLayerVerification, c.want)
			}
		})
	}
	c := &config{requireLayerVerificationValue: "true"}
	applyConfigKV(c, "require-layer-verification", "")
	if c.requireLayerVerificationValue != "true" {
		t.Error("an empty flag value cleared the setting")
	}
	applyConfigKV(c, "require-layer-verification", "false")
	if c.requireLayerVerificationValue != "false" {
		t.Error("the flag did not set the setting")
	}
}

// Spec: §6.5 (Resolution cache) — a revalidated layer-qualified load keeps
// its own entries: a qualified latest restarts the TTL of its copy key, a
// qualified range restarts its own TTL, and a qualified exact version has
// none to restart; an empty layer argument is not sent.
func TestQualifiedRevalidation(t *testing.T) {
	t.Parallel()
	stub := twoCopies()
	s := newCopyBridge(t, stub, "always-revalidate")
	for _, args := range []map[string]any{
		{"id": "team/x", "layer": "team-finance"},
		{"id": "team/x", "layer": "team-finance", "version": "1.x"},
		{"id": "team/x", "layer": "team-finance", "version": "1.2.0"},
		{"id": "team/x", "layer": ""},
	} {
		for range 2 {
			if out := envelope(t, s.loadArtifact(args)); out["error"] != nil {
				t.Fatalf("load %v = %v", args, out)
			}
		}
	}
	heads := 0
	for _, r := range stub.seen() {
		if r.Method == http.MethodHead {
			heads++
		}
		if r.URL.Query().Has("layer") && r.URL.Query().Get("layer") == "" {
			t.Errorf("%s sent an empty layer", r.URL)
		}
	}
	if heads < 4 {
		t.Errorf("HEAD revalidations = %d, want one per repeated load", heads)
	}
	// A layer argument that is not a string reads as empty; the load
	// refuses it before any caller reads it (checkLayerArg).
	if got := argLayer(map[string]any{"layer": 7}); got != "" {
		t.Errorf("argLayer(7) = %q, want empty", got)
	}
}

// Spec: §6.5 (Revision marks) — with the index DB unavailable, the marks are
// held in memory and a version 2 answer is still compared with the greatest
// mark of every layer; the move log works on a cache built directly.
func TestRevisionMarks_InMemoryAnyLayer(t *testing.T) {
	t.Parallel()
	r := newResolutionCache("")
	now := time.Now()
	k := revmark.Key{Registry: "https://r", ArtifactID: "team/x", Scope: "a-x"}
	for i, layer := range []string{"alice-personal", "team-finance"} {
		lk := k
		lk.Layer = layer
		r.PutLatestAdvancing(lk, "", "team/x", "1.0.0", "sha256:x", uint64(300-200*i), now)
	}
	if got, ok := r.ReferenceAnyLayer(k, ""); !ok || got != 300 {
		t.Errorf("ReferenceAnyLayer = %d, %v; want 300", got, ok)
	}
	var zero resolutionCache
	if _, changed := zero.noteServingLayer(k, "a"); changed {
		t.Error("a first answer was reported as a move")
	}
	if prev, changed := zero.noteServingLayer(k, "b"); !changed || prev != "a" {
		t.Errorf("move = %q, %v", prev, changed)
	}
	var nilCache *resolutionCache
	if _, ok := nilCache.ReferenceAnyLayer(k, ""); ok {
		t.Error("a nil cache held a reference")
	}
	if _, changed := nilCache.noteServingLayer(k, "a"); changed {
		t.Error("a nil cache reported a move")
	}
	nilCache.refreshKey("x", now)
}

// Spec: §6.5 (Resolution cache, Content cache) — a bare latest entry that
// records no content hash, which an earlier release wrote, is a miss, and a
// delivery directory whose record version file does not read is a miss.
func TestCache_CopyEntriesThatDoNotRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	r := newResolutionCache(dir)
	defer func() { _ = r.Close() }()
	ref := "team-finance"
	r.putEntry(resolutionKey("", "team/x", ""), resolutionEntry{ResolvedVersion: "1.0.0", Layer: &ref, FetchedAt: time.Now()})
	if _, ok := r.resolveCopy("team/x", "", "", time.Now(), 30*time.Second, false); ok {
		t.Error("a latest entry without a content hash resolved")
	}
	s := cacheServer(t, t.TempDir(), "", "")
	rec := cachedRecord("team/x", "---\ntype: agent\nversion: 1.0.0\n---\n", "b\n", nil)
	if err := s.cacheVerifiedRecord(rec); err != nil {
		t.Fatal(err)
	}
	ddir := deliveryDir(s.cfg.cacheDir, rec)
	for file, body := range map[string]string{"record_version": "4"} {
		orig, _ := os.ReadFile(filepath.Join(ddir, file))
		if err := os.WriteFile(filepath.Join(ddir, file), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := readCached(s, rec); err == nil {
			t.Errorf("a %s file of %q read", file, body)
		}
		_ = os.WriteFile(filepath.Join(ddir, file), orig, 0o644)
	}
}

// Spec: §6.2 (PODIUM_REQUIRE_LAYER_VERIFICATION), §4.7.10 (Layer
// verification setting) — a bare --require-layer-verification switch turns
// the setting on, alone or followed by another flag, and an explicit value
// keeps its meaning.
func TestParseFlags_BareRequireLayerVerification(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--require-layer-verification"}, "true"},
		{[]string{"--require-layer-verification", "--registry", "http://r"}, "true"},
		{[]string{"-require-layer-verification"}, "true"},
		{[]string{"--require-layer-verification=false"}, "false"},
		{[]string{"--require-layer-verification", "false"}, "false"},
		{[]string{"--registry", "http://r"}, ""},
	} {
		c2 := &config{}
		if err := applyFlagsAndConfig(c2, c.args); err != nil {
			t.Fatalf("%v: %v", c.args, err)
		}
		if c2.requireLayerVerificationValue != c.want {
			t.Errorf("%v: value = %q, want %q", c.args, c2.requireLayerVerificationValue, c.want)
		}
	}
	if out, _ := parseFlags([]string{"--metrics-addr"}); len(out) != 0 {
		t.Errorf("a bare flag that is not a switch set %v", out)
	}
}

// Spec: §6.5 (Resolution cache) — in always-revalidate a bare `latest` and a
// bare pin expire after the TTL: within it a load revalidates the cached
// record with a HEAD, and after it the load resolves the reference again
// with a conditional GET that carries the stored entity tag, which the
// registry answers with 304 for an unchanged copy, so no body is
// downloaded. A layer-qualified exact version does not expire, and
// offline-first and offline-only serve an expired entry without calling the
// registry. A revalidation match and a 304 restart the time to live of the
// entry they confirm, so the next load revalidates with a HEAD. The
// conditional GET carries the entity tag that the entry stores, never one
// that a delivery directory holds.
func TestResolutionTTL_AppliesWhileTheRegistryIsReachable(t *testing.T) {
	t.Parallel()
	ttl := 30 * time.Second
	for _, c := range []struct {
		name    string
		args    map[string]any
		mode    string
		age     time.Duration
		refetch bool
	}{
		{"bare latest within the TTL", map[string]any{"id": "team/x"}, "always-revalidate", 0, false},
		{"bare latest past the TTL", map[string]any{"id": "team/x"}, "always-revalidate", time.Hour, true},
		{"bare pin within the TTL", map[string]any{"id": "team/x", "version": "1.3.0"}, "always-revalidate", 0, false},
		{"bare pin past the TTL", map[string]any{"id": "team/x", "version": "1.3.0"}, "always-revalidate", time.Hour, true},
		{"qualified exact version past the TTL", map[string]any{"id": "team/x", "layer": "team-finance", "version": "1.2.0"}, "always-revalidate", time.Hour, false},
		{"qualified latest past the TTL", map[string]any{"id": "team/x", "layer": "team-finance"}, "always-revalidate", time.Hour, true},
		{"offline-first past the TTL", map[string]any{"id": "team/x"}, "offline-first", time.Hour, false},
		{"offline-only past the TTL", map[string]any{"id": "team/x"}, "offline-only", time.Hour, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			stub := twoCopies()
			s := newCopyBridge(t, stub, "")
			s.cfg.resolutionTTL = ttl
			if out := envelope(t, s.loadArtifact(c.args)); out["error"] != nil {
				t.Fatalf("prime: %v", out)
			}
			// Age every resolution entry the prime wrote.
			_ = s.resolutions.db.Update(func(tx *bolt.Tx) error {
				b := tx.Bucket(resolutionBucket)
				return b.ForEach(func(k, v []byte) error {
					var e resolutionEntry
					if json.Unmarshal(v, &e) != nil {
						return nil
					}
					e.FetchedAt = time.Now().Add(-c.age)
					body, _ := json.Marshal(e)
					return b.Put(append([]byte(nil), k...), body)
				})
			})
			before := len(stub.seen())
			s.cfg.cacheMode = c.mode
			if out := envelope(t, s.loadArtifact(c.args)); out["error"] != nil {
				t.Fatalf("load: %v", out)
			}
			after := stub.seen()[before:]
			var heads, unconditional, conditional int
			for _, r := range after {
				switch {
				case r.Method == http.MethodHead:
					heads++
				case r.Header.Get("If-None-Match") == "":
					unconditional++
				default:
					conditional++
				}
			}
			switch {
			case c.mode != "always-revalidate":
				if len(after) != 0 {
					t.Errorf("%s sent %d requests for a present entry", c.mode, len(after))
				}
				return
			case c.refetch:
				if heads != 0 || unconditional != 0 || conditional != 1 {
					t.Errorf("expired entry: %d HEAD, %d unconditional and %d conditional GET; want one conditional GET", heads, unconditional, conditional)
				}
			default:
				if heads != 1 || unconditional != 0 {
					t.Errorf("live entry: %d HEAD, %d unconditional GET; want a HEAD revalidation", heads, unconditional)
				}
			}
			// The match or the 304 restarted the time to live.
			n := len(stub.seen())
			if out := envelope(t, s.loadArtifact(c.args)); out["error"] != nil {
				t.Fatalf("second load: %v", out)
			}
			if next := stub.seen()[n:]; len(next) != 1 || next[0].Method != http.MethodHead {
				t.Errorf("load after the revalidation sent %d requests, want one HEAD", len(next))
			}
		})
	}
	// An expired entry sends the tag it stores, which the registry answers
	// with 304, and not a tag that an earlier release left in the delivery
	// directory.
	t.Run("expired entry sends the tag of its entry", func(t *testing.T) {
		t.Parallel()
		stub := twoCopies()
		s := newCopyBridge(t, stub, "always-revalidate")
		s.cfg.resolutionTTL = 30 * time.Second
		wantServed(t, s.loadArtifact(loadArgs("team/x", "")), "body of alice-personal\n")
		expireEntries(t, s.resolutions, false)
		served := stub.copies["alice-personal"]
		served.RecordVersion, served.Layer = version.DeliveryRecordV3, "alice-personal"
		ddir := filepath.Join(s.cfg.cacheDir, sanitizeHash(served.ContentHash), "delivery", deliverySegment("alice-personal", "team/x"))
		planted := `"` + served.ContentHash + "+" + strings.Repeat("0", 32) + `"`
		if err := os.WriteFile(filepath.Join(ddir, "etag"), []byte(planted), 0o644); err != nil {
			t.Fatal(err)
		}
		n := len(stub.seen())
		wantServed(t, s.loadArtifact(loadArgs("team/x", "")), "body of alice-personal\n")
		reqs := stub.seen()[n:]
		if len(reqs) != 1 {
			t.Fatalf("expired load sent %d requests, want one conditional GET", len(reqs))
		}
		if got := reqs[0].Header.Get("If-None-Match"); got != copyTag(served) {
			t.Errorf("If-None-Match = %q, want the tag of the entry %q", got, copyTag(served))
		}
	})
	// An expired bare entry whose serving copy moved is answered in full by
	// the conditional GET, and the new copy is served and recorded.
	t.Run("expired entry of a moved copy", func(t *testing.T) {
		t.Parallel()
		stub := twoCopies()
		s := newCopyBridge(t, stub, "always-revalidate")
		s.cfg.resolutionTTL = 30 * time.Second
		wantServed(t, s.loadArtifact(loadArgs("team/x", "")), "body of alice-personal\n")
		expireEntries(t, s.resolutions, false)
		stub.set(func(c *copyStub) { c.serving = "team-finance" })
		wantServed(t, s.loadArtifact(loadArgs("team/x", "")), "body of team-finance\n")
		if c, ok := s.resolutions.resolveCopy("team/x", "", "", time.Now(), 30*time.Second, false); !ok || c.ref != "team-finance" || c.hash == "" {
			t.Errorf("entry after the move = (%q, %q, %v), want the team-finance copy recorded afresh", c.hash, c.ref, ok)
		}
	})
}
