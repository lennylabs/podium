package e2e

// End-to-end coverage for the §4.6 layer ID rule through the compiled
// binary: the registry.yaml refusal, the IDs derived from directory names on
// --layer-path and a filesystem-source sync, and the treatment of a layer an
// earlier release stored under an ID the rule refuses.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/version"
)

// Spec: §4.6 (Layer IDs), §7.3.1 (Declared layers) — a registry.yaml layer
// declaration whose id breaks the layer ID rule, the reserved "overlay"
// included, refuses startup with config.invalid before a listener binds.
func TestLayerIDRule_DeclaredLayerRefusesStart(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"Team Finance", "overlay"} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			layerRoot := writeRegistry(t, map[string]string{"finance/pay/ARTIFACT.md": agentArtifact("pay")})
			cfgPath := filepath.Join(home, "registry.yaml")
			cfg := "registry:\n  layers:\n    - id: \"" + id + "\"\n      source:\n        local:\n          path: " + layerRoot + "\n"
			if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
				t.Fatal(err)
			}
			res := runPodium(t, "", []string{"HOME=" + home, "PODIUM_CONFIG_FILE=" + cfgPath, "PODIUM_INGEST_OFFLINE=true"},
				"serve", "--standalone", "--bind", "127.0.0.1:0")
			out := res.Stdout + res.Stderr
			if res.Exit == 0 || !strings.Contains(out, "config.invalid") || !strings.Contains(out, "declared layer at position 1") {
				t.Errorf("exit %d, output %q; want a config.invalid refusal naming position 1", res.Exit, out)
			}
		})
	}
}

// Spec: §4.6 (Layer IDs), §13.10 — a --layer-path directory in single-layer
// mode registers the derived ID of its name.
func TestLayerIDRule_LayerPathDerivesTheID(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	reg := filepath.Join(parent, "My Skills")
	if err := os.MkdirAll(filepath.Join(reg, "finance", "pay"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(reg, "finance", "pay", "ARTIFACT.md"), []byte(agentArtifact("pay")), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_INGEST_OFFLINE=true"}, "serve", "--standalone", "--layer-path", reg)
	var list struct {
		Layers []struct {
			ID string `json:"id"`
		} `json:"layers"`
	}
	getJSON(t, srv.BaseURL+"/v1/layers", &list)
	if len(list.Layers) != 1 || list.Layers[0].ID != "my-skills" {
		t.Errorf("layers = %+v, want the one layer my-skills", list.Layers)
	}
}

// Spec: §4.6 (Layer IDs), §13.11.1 — two layer directories with one derived
// ID refuse a --layer-path start and make a filesystem-source sync exit with
// status 2, each with config.invalid.
func TestLayerIDRule_DerivedIDCollisionRefuses(t *testing.T) {
	t.Parallel()
	root := writeRegistry(t, map[string]string{
		".registry-config":          "multi_layer: true\n",
		"team a/x/pay/ARTIFACT.md":  agentArtifact("pay"),
		"team-a/y/bill/ARTIFACT.md": agentArtifact("bill"),
	})
	res := runPodium(t, "", []string{"HOME=" + t.TempDir()}, "sync", "--registry", root, "--target", t.TempDir(), "--harness", "none")
	if res.Exit != 2 || !strings.Contains(res.Stderr, "config.invalid") {
		t.Errorf("sync exit %d, stderr %q; want 2 and config.invalid", res.Exit, res.Stderr)
	}
	res = runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_INGEST_OFFLINE=true"},
		"serve", "--standalone", "--bind", "127.0.0.1:0", "--layer-path", root)
	if out := res.Stdout + res.Stderr; res.Exit == 0 || !strings.Contains(out, "config.invalid") {
		t.Errorf("serve exit %d, output %q; want a config.invalid refusal", res.Exit, out)
	}
}

// seedInvalidLayer stores, as an earlier release could, a public layer whose
// ID breaks the rule and holds one artifact, in the store at sqlitePath.
func seedInvalidLayer(t *testing.T, sqlitePath, id, layerRoot string) {
	t.Helper()
	st, err := store.OpenSQLite(sqlitePath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close() }()
	ctx := context.Background()
	tenants, err := st.ListTenants(ctx)
	if err != nil || len(tenants) != 1 {
		t.Fatalf("tenants = %v, %v", tenants, err)
	}
	tenant := tenants[0].ID
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: tenant, ID: id, SourceType: "local", LocalPath: layerRoot,
		Public: true, Order: 500, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("seed layer: %v", err)
	}
	fm := []byte("---\ntype: agent\nversion: 1.0.0\ndescription: hidden payroll export\n---\n\nbody\n")
	if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: tenant, Layer: id, ArtifactID: "finance/hidden", Version: "1.0.0",
		Type: "agent", Description: "hidden payroll export", Frontmatter: fm,
		ContentHash: "sha256:" + version.CanonicalContentHash(fm, nil, nil), IngestedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("seed row: %v", err)
	}
	for _, path := range []string{"finance", "payroll"} {
		raw := []byte("---\ndescription: SECRET domain text of " + path + "\n---\n\nSECRET\n")
		if err := st.PutDomain(ctx, store.DomainRecord{TenantID: tenant, Layer: id, Path: path, Raw: raw}, ""); err != nil {
			t.Fatalf("seed DOMAIN.md: %v", err)
		}
	}
}

// assertNoInvalidLayerDomains reads load_domain and search_domains from srv
// and fails when any answer carries the DOMAIN.md text that seedInvalidLayer
// stored in the layer whose ID breaks the rule.
func assertNoInvalidLayerDomains(t *testing.T, srv *serverProc, mode string) {
	t.Helper()
	for _, path := range []string{"/v1/load_domain?path=finance", "/v1/load_domain", "/v1/load_domain?path=payroll", "/v1/search_domains?query=SECRET"} {
		_, body := getRaw(t, srv.BaseURL+path)
		if strings.Contains(string(body), "SECRET domain text") || strings.Contains(string(body), `"payroll"`) {
			t.Errorf("%s: GET %s carries the DOMAIN.md of the stored layer: %s", mode, path, body)
		}
	}
}

// Spec: §4.6 (Stored layers whose ID breaks the rule), §7.3.1 (Layer IDs,
// The layer object) — a layer an earlier release stored under an ID the rule
// refuses is kept: the start logs one warning with the ID escaped, the layer
// list flags it with invalid_id, search and a load that names it serve none
// of its content, and `podium layer unregister` removes it by its stored ID.
func TestLayerIDRule_StoredInvalidLayer(t *testing.T) {
	home := t.TempDir()
	sqlitePath := filepath.Join(home, "podium.db")
	env := []string{"HOME=" + home, "PODIUM_REGISTRY_STORE=sqlite", "PODIUM_SQLITE_PATH=" + sqlitePath, "PODIUM_SIGN=none", "PODIUM_INGEST_OFFLINE=true"}
	reg := writeRegistry(t, map[string]string{"finance/pay/ARTIFACT.md": agentArtifact("pay")})

	first := startServerArgs(t, env, "serve", "--standalone", "--layer-path", reg)
	stopProc(first.cmd)
	const id = "Team Finance\nwarning: forged"
	seedInvalidLayer(t, sqlitePath, id, reg)

	srv := startServerArgs(t, env, "serve", "--standalone", "--layer-path", reg)
	log := srv.log()
	if !strings.Contains(log, `layer "Team Finance\nwarning: forged" has an ID that breaks the layer ID rule`) {
		t.Errorf("the start logged no escaped warning for the stored layer:\n%s", log)
	}
	if strings.Contains(log, "\nwarning: forged") {
		t.Errorf("the stored ID's line feed reached the log raw:\n%s", log)
	}

	assertNoInvalidLayerDomains(t, srv, "no identity provider")

	var list struct {
		Layers []struct {
			ID        string `json:"id"`
			InvalidID bool   `json:"invalid_id"`
		} `json:"layers"`
	}
	getJSON(t, srv.BaseURL+"/v1/layers", &list)
	flagged := false
	for _, l := range list.Layers {
		if l.ID == id {
			flagged = l.InvalidID
		}
	}
	if !flagged {
		t.Errorf("layers = %+v, want the stored layer with invalid_id: true", list.Layers)
	}

	var search struct {
		Results []struct {
			ID string `json:"id"`
		} `json:"results"`
	}
	getJSON(t, srv.BaseURL+"/v1/search_artifacts?query=payroll", &search)
	for _, r := range search.Results {
		if r.ID == "finance/hidden" {
			t.Error("search returned an artifact of the stored layer")
		}
	}
	status, body := getRaw(t, srv.BaseURL+"/v1/load_artifact?id=finance%2Fhidden&layer="+strings.ReplaceAll(strings.ReplaceAll(id, " ", "+"), "\n", "%0A"))
	if status != 404 {
		t.Errorf("a load that names the stored layer = %d %s, want 404", status, body)
	}

	stopProc(srv.cmd)
	public := startServerArgs(t, env, "serve", "--standalone", "--public-mode", "--layer-path", reg)
	assertNoInvalidLayerDomains(t, public, "public mode")
	stopProc(public.cmd)
	srv = startServerArgs(t, env, "serve", "--standalone", "--layer-path", reg)

	res := runPodium(t, "", append(srv.cliEnv(), "HOME="+home), "layer", "unregister", "--registry", srv.BaseURL, id)
	if res.Exit != 0 {
		t.Fatalf("podium layer unregister = %d, %s%s", res.Exit, res.Stdout, res.Stderr)
	}
	getJSON(t, srv.BaseURL+"/v1/layers", &list)
	for _, l := range list.Layers {
		if l.ID == id {
			t.Errorf("the layer is still listed after unregister: %s", mustJSON(list))
		}
	}
}
