package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/version"
)

// resourcesFixture spins up a fake registry answering /v1/sync/manifest
// (the effective-view enumeration the resource mirror walks) and
// /v1/load_artifact, so the §5.0 resource handlers can be exercised
// offline.
func resourcesFixture(t *testing.T, manifests map[string]map[string]any) *httptest.Server {
	t.Helper()
	for _, m := range manifests {
		withEpochRevision(m)
		// A registry of this release marks every record with its version.
		if _, ok := m["delivery_record"]; !ok {
			m["delivery_record"] = version.DeliveryRecordV3
		}
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/sync/manifest":
			arts := []map[string]any{}
			for id, m := range manifests {
				arts = append(arts, map[string]any{"id": id, "type": m["type"]})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"artifacts": arts})
		case "/v1/load_artifact":
			id := r.URL.Query().Get("id")
			if m, ok := manifests[id]; ok {
				_ = json.NewEncoder(w).Encode(m)
				return
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

// spec: §5.0 — resources/list mirrors the effective view, one resource
// per artifact, and filters out mcp-server artifacts as the bridge's
// tool results do.
func TestResources_ListMirrorsEffectiveView(t *testing.T) {
	t.Parallel()
	ts := resourcesFixture(t, map[string]map[string]any{
		"finance/close/checklist": {
			"id": "finance/close/checklist", "type": "agent",
		},
		"ops/deploy-mcp": {
			"id": "ops/deploy-mcp", "type": "mcp-server",
		},
	})
	s := &mcpServer{cfg: &config{registry: ts.URL}, http: &http.Client{}}
	out, ok := s.handleResourcesList().(resourcesListResult)
	if !ok {
		t.Fatalf("handleResourcesList returned %T", s.handleResourcesList())
	}
	if len(out.Resources) != 1 {
		t.Fatalf("len = %d, want 1 (mcp-server filtered out): %+v", len(out.Resources), out.Resources)
	}
	got := out.Resources[0]
	if got.URI != "podium://artifact/finance/close/checklist" {
		t.Errorf("URI = %q", got.URI)
	}
	if got.Name != "finance/close/checklist" {
		t.Errorf("Name = %q", got.Name)
	}
	if got.MimeType != resourceMimeType {
		t.Errorf("MimeType = %q, want %q", got.MimeType, resourceMimeType)
	}
}

// Spec: §5.0 — the text of a resources/read result is the artifact's file
// once: the ARTIFACT.md the registry serves in frontmatter, which already
// holds the manifest body, and the SKILL.md of a skill.
func TestResources_ReadReturnsManifestBody(t *testing.T) {
	t.Parallel()
	doc := "---\ntype: agent\nname: glossary\nversion: 1.0.0\n---\n\nTerm definitions.\n"
	skillDoc := "---\ntype: skill\nversion: 1.0.0\n---\n\n<!-- body -->\n"
	skillMD := "---\nname: runbook\ndescription: d\n---\n\nRun the book.\n"
	served := func(rec loadArtifactResponse) map[string]any {
		rec.ContentHash = "sha256:" + version.CanonicalContentHash([]byte(rec.Frontmatter), []byte(rec.SkillRaw), nil)
		m := map[string]any{
			"id": rec.ID, "type": rec.Type, "frontmatter": rec.Frontmatter, "manifest_body": rec.ManifestBody,
			"content_hash": rec.ContentHash, "delivery_hash": deliveryHashOf(rec),
		}
		if rec.SkillRaw != "" {
			m["skill_raw"] = rec.SkillRaw
		}
		return m
	}
	ts := resourcesFixture(t, map[string]map[string]any{
		"docs/glossary": served(loadArtifactResponse{ID: "docs/glossary", Type: "agent", Frontmatter: doc, ManifestBody: "Term definitions.\n"}),
		"ops/runbook":   served(loadArtifactResponse{ID: "ops/runbook", Type: "skill", Frontmatter: skillDoc, ManifestBody: "Run the book.\n", SkillRaw: skillMD}),
		// A skill whose response carries no SKILL.md is read as its
		// ARTIFACT.md.
		"ops/legacy": served(loadArtifactResponse{ID: "ops/legacy", Type: "skill", Frontmatter: skillDoc, ManifestBody: "<!-- body -->\n"}),
	})
	s := &mcpServer{cfg: &config{registry: ts.URL, verifyPolicy: sign.PolicyNever}, http: &http.Client{}}
	for id, want := range map[string]string{"docs/glossary": doc, "ops/runbook": skillMD, "ops/legacy": skillDoc} {
		out := s.handleResourcesRead(json.RawMessage(`{"uri":"podium://artifact/` + id + `"}`))
		m, ok := out.(map[string]any)
		if !ok {
			t.Fatalf("%s: got %T, want map", id, out)
		}
		contents, ok := m["contents"].([]map[string]any)
		if !ok || len(contents) != 1 {
			t.Fatalf("%s: contents = %v", id, m)
		}
		if text, _ := contents[0]["text"].(string); text != want {
			t.Errorf("%s: text = %q, want %q", id, text, want)
		}
		if contents[0]["uri"] != "podium://artifact/"+id {
			t.Errorf("%s: uri = %v", id, contents[0]["uri"])
		}
	}
}

// spec: §5.0, §6.1.1 — a URI that does not carry the podium artifact scheme
// is rejected with registry.invalid_argument without a registry round-trip.
func TestResources_ReadRejectsBadURI(t *testing.T) {
	t.Parallel()
	s := &mcpServer{cfg: &config{registry: "http://127.0.0.1:0"}, http: &http.Client{}}
	for _, uri := range []string{"", "file:///etc/passwd", "podium://artifact/"} {
		out := s.handleResourcesRead(json.RawMessage(`{"uri":"` + uri + `"}`))
		if !strings.Contains(errorMessageText(out), "registry.invalid_argument") {
			t.Errorf("uri %q: got %v, want registry.invalid_argument", uri, out)
		}
	}
}

// spec: §5.0, §6.1.1 — a syntactically valid URI for an absent artifact
// returns registry.not_found when the registry yields an empty result.
func TestResources_ReadNotFound(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// 200 with an empty id (not a 404) so the not_found synth path runs.
		_, _ = w.Write([]byte(`{"delivery_record":3}`))
	}))
	t.Cleanup(ts.Close)
	s := &mcpServer{cfg: &config{registry: ts.URL}, http: &http.Client{}}
	out := s.handleResourcesRead(json.RawMessage(`{"uri":"podium://artifact/absent"}`))
	if !strings.Contains(errorMessageText(out), "registry.not_found") {
		t.Errorf("got %v, want registry.not_found", out)
	}
}

// Spec: §5.0, §4.2 (Layer-qualified references) — resources/read accepts
// the serving copy's URI and a URI that names a layer by its layer ID, and
// refuses a pin, a qualifier that breaks the §4.6 layer ID rule (a
// percent-encoded one and the reserved ID included), and an empty part.
func TestArtifactFromResourceURI(t *testing.T) {
	t.Parallel()
	cases := []struct {
		uri, id, layer string
		ok             bool
	}{
		{"podium://artifact/finance/close/checklist", "finance/close/checklist", "", true},
		{"podium://artifact/x", "x", "", true},
		{"podium://artifact/finance/ap/pay-invoice@layer:team-finance", "finance/ap/pay-invoice", "team-finance", true},
		{"podium://artifact/finance/ap/pay-invoice@layer:acme.legal_2", "finance/ap/pay-invoice", "acme.legal_2", true},
		{"podium://artifact/finance/ap/pay-invoice@layer:acme%2Flegal%20team", "", "", false},
		{"podium://artifact/x@layer:Team", "", "", false},
		{"podium://artifact/x@layer:overlay", "", "", false},
		{"podium://artifact/x@layer:team%2ffinance", "", "", false},
		{"podium://artifact/x@layer:team%2Dfinance", "", "", false},
		{"podium://artifact/x@1.0.0", "", "", false},
		{"podium://artifact/x@layer:a@1.0.0", "", "", false},
		{"podium://artifact/x@layer:", "", "", false},
		{"podium://artifact/x@", "", "", false},
		{"podium://artifact/", "", "", false},
		{"podium://other/x", "", "", false},
		{"", "", "", false},
	}
	for _, c := range cases {
		id, layer, ok := artifactFromResourceURI(c.uri)
		if id != c.id || layer != c.layer || ok != c.ok {
			t.Errorf("%q: got (%q,%q,%v), want (%q,%q,%v)", c.uri, id, layer, ok, c.id, c.layer, c.ok)
		}
	}
}
