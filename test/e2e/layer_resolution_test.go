package e2e

// End-to-end coverage for per-caller resolution of an artifact ID that two
// registry layers hold. The registry runs as the podium binary with no
// identity provider. Two layers hold copies of one ID through a restore: a
// layer unregistered while another layer publishes the ID, then restored,
// serves its copy again beside the other, a second copy that exists before
// ingest admits new ones.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// Spec: §4.6 (Same-ID copies, Resolution order), §4.7.6 (Resolution within
// one layer), §7.2 (Other response members, Response caching), §7.5 — through
// the registry binary, a bare load serves the copy of the layer with the
// higher stored order and names the other layer in overrides; a pin that only
// the overridden copy meets is registry.not_found, and the same pin with the
// layer named loads it; the bare load's entity tag differs from the tag of a
// load that names the serving layer; podium artifact show prints the serving
// layer and the overridden layer; and podium sync --dry-run --json carries
// overrides on the entry.
func TestLayerResolution_E2E(t *testing.T) {
	t.Parallel()
	srv := startServer(t, "")
	const id = "finance/ap/pay-invoice"
	org := newRepublishLayer(t, srv, "org-defaults")
	org.publishVersion(t, versionSpec{ID: id, Version: "1.0.0", Description: "Pay an invoice from the org layer."})
	cliWantExit(t, runPodium(t, "", srv.cliEnv(), "layer", "unregister", "--registry", srv.BaseURL, "org-defaults"), 0, "unregister org-defaults")
	team := newRepublishLayer(t, srv, "team-finance")
	team.publishVersion(t, versionSpec{ID: id, Version: "2.0.0", Description: "Pay an invoice from the team layer."})
	cliWantExit(t, runPodium(t, "", srv.cliEnv(), "layer", "restore", "--registry", srv.BaseURL, "org-defaults"), 0, "restore org-defaults")

	load := func(query string) lwE2EResponse {
		return lwE2EDo(t, http.MethodGet, srv.BaseURL+"/v1/load_artifact?id="+id+query, srv.adminToken, nil)
	}
	bare := load("")
	var body struct {
		Version   string   `json:"version"`
		Layer     string   `json:"layer"`
		Overrides []string `json:"overrides"`
	}
	if err := json.Unmarshal(bare.body, &body); err != nil || bare.status != http.StatusOK ||
		body.Layer != "team-finance" || body.Version != "2.0.0" || strings.Join(body.Overrides, ",") != "org-defaults" {
		t.Fatalf("bare load = %d %s (%v), want 2.0.0 from team-finance overriding org-defaults", bare.status, bare.body, err)
	}
	if r := load("&version=1.0.0"); r.status != http.StatusNotFound || !strings.Contains(string(r.body), "registry.not_found") {
		t.Errorf("a pin only the overridden copy meets = %d %s, want registry.not_found", r.status, r.body)
	}
	if r := load("&version=1.0.0&layer=org-defaults"); r.status != http.StatusOK {
		t.Errorf("the pin with the overridden layer named = %d %s, want 200", r.status, r.body)
	}
	if named := load("&layer=team-finance"); named.header.Get("ETag") == bare.header.Get("ETag") || strings.Contains(string(named.body), `"overrides"`) {
		t.Errorf("a load that names the serving layer: tag %s (bare %s), body %s; want another tag and no overrides",
			named.header.Get("ETag"), bare.header.Get("ETag"), named.body)
	}

	env := append(srv.cliEnv(), "PODIUM_REGISTRY="+srv.BaseURL)
	show := runPodium(t, "", env, "artifact", "show", id)
	cliWantExit(t, show, 0, "artifact show")
	cliContains(t, show.Stderr, "layer: team-finance (overrides org-defaults)", "artifact show layer line")

	dry := runPodium(t, "", append(append(env, srvSyncEnv(srv)...), "HOME="+t.TempDir()),
		"sync", "--registry", srv.BaseURL, "--target", t.TempDir(), "--harness", "none", "--dry-run", "--json")
	cliWantExit(t, dry, 0, "sync --dry-run --json")
	var plan struct {
		Artifacts []struct {
			ID        string   `json:"id"`
			Layer     string   `json:"layer"`
			Overrides []string `json:"overrides"`
		} `json:"artifacts"`
	}
	if err := json.Unmarshal([]byte(dry.Stdout), &plan); err != nil {
		t.Fatalf("decode dry run %s: %v", dry.Stdout, err)
	}
	if len(plan.Artifacts) != 1 || plan.Artifacts[0].Layer != "team-finance" || strings.Join(plan.Artifacts[0].Overrides, ",") != "org-defaults" {
		t.Errorf("dry-run entries = %+v, want team-finance overriding org-defaults", plan.Artifacts)
	}
}
