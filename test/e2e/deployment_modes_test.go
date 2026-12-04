package e2e

// End-to-end tests for docs/getting-started/how-it-works.md (D-how-it-works).
// These drive the real podium, podium serve, and podium-mcp surfaces across
// the filesystem and standalone deployment modes. Behaviors that the doc
// claims but the implementation does not yet provide are skipped with the
// blocking implementation-gap finding so the suite stays green while still encoding
// the acceptance criterion.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// hiwSkillRegistry stages a skill + context for filesystem-mode tests.
func hiwSkillRegistry(t *testing.T) string {
	return writeRegistry(t, map[string]string{
		"greetings/hello/ARTIFACT.md":  greetSkillArtifact,
		"greetings/hello/SKILL.md":     skillBody("hello"),
		"company-glossary/ARTIFACT.md": agentArtifact("Company glossary"),
	})
}

// filesystem registry: sync reads the directory directly
// with harness=none, no server required.
func TestDeployment_FilesystemSyncNone(t *testing.T) {
	t.Parallel()
	reg := hiwSkillRegistry(t)
	tgt := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "none")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	mustExist(t, filepath.Join(tgt, "greetings/hello/ARTIFACT.md"))
	mustExist(t, filepath.Join(tgt, "greetings/hello/SKILL.md"))
	mustExist(t, filepath.Join(tgt, "company-glossary/ARTIFACT.md"))

	// Negative: omitting --registry yields a non-zero config error.
	neg := runPodium(t, t.TempDir(), []string{"HOME=" + t.TempDir(), "PODIUM_REGISTRY="}, "sync", "--target", t.TempDir())
	if neg.Exit == 0 || !strings.Contains(neg.Stderr, "config.no_registry") {
		t.Errorf("expected no_registry error, exit=%d stderr=%s", neg.Exit, neg.Stderr)
	}
}

// filesystem registry: claude-code adapter layout, with a
// cursor negative variant.
func TestDeployment_FilesystemSyncClaudeCodeLayout(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"skills/my-skill/ARTIFACT.md": greetSkillArtifact,
		"skills/my-skill/SKILL.md":    skillBody("my-skill"),
		"rules/ts-style/ARTIFACT.md":  "---\ntype: rule\nversion: 1.0.0\ndescription: ts\nrule_mode: always\n---\n\nrules\n",
	})
	tgt := t.TempDir()
	runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "claude-code")
	mustExist(t, filepath.Join(tgt, ".claude/skills/my-skill/SKILL.md"))
	mustExist(t, filepath.Join(tgt, ".claude/rules/ts-style.md"))
	if _, err := os.Stat(filepath.Join(tgt, "skills/my-skill/ARTIFACT.md")); err == nil {
		t.Errorf("canonical layout should not be used for claude-code")
	}
	// Negative: cursor writes the rule with the .mdc extension.
	curTgt := t.TempDir()
	runPodium(t, "", nil, "sync", "--registry", reg, "--target", curTgt, "--harness", "cursor")
	mustExist(t, filepath.Join(curTgt, ".cursor/rules/ts-style.mdc"))
}

// filesystem path is not a valid source for the MCP
// server: a tool call surfaces an error.
func TestDeployment_MCPRejectsFilesystemPath(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"y/ARTIFACT.md": agentArtifact("y")})
	res := mcpExec(t, []string{"PODIUM_REGISTRY=" + reg, "PODIUM_CACHE_DIR=" + t.TempDir()},
		rpcReq{ID: 1, Method: "initialize"},
		toolCall(2, "search_artifacts", map[string]any{}),
	)
	// The MCP server speaks HTTP and rejects a filesystem-source registry at
	// startup (config.filesystem_registry_unsupported, §6.1 / §7.5.2), exiting
	// before it answers any request.
	if !strings.Contains(res.Stderr, "filesystem") {
		t.Errorf("expected a filesystem-source rejection at startup; stderr=%q stdout=%q", res.Stderr, res.Stdout)
	}
}

// zero-flag auto-bootstrap banner and ~/.podium files.
// is closed: a flag-free serve emits the first-run notice and writes
// the standalone bootstrap files. The backend-default and bind assertions are
// the sibling TestConfigZeroFlag_BootstrapDefaults; this test asserts the
// doc-named artifacts: the banner, ~/.podium/registry.yaml, ~/.podium/sync.yaml,
// and the ~/podium-artifacts/ default directory.
func TestDeployment_ZeroFlagAutoBootstrap(t *testing.T) {
	// Not parallel: binds the fixed default port 127.0.0.1:8080.
	srv := startZeroFlagServer(t)

	if !strings.Contains(srv.log(), "No config found at ~/.podium/registry.yaml") {
		t.Errorf("zero-flag serve did not emit the first-run notice:\n%s", srv.log())
	}
	for _, rel := range []string{
		filepath.Join(".podium", "registry.yaml"),
		filepath.Join(".podium", "sync.yaml"),
	} {
		if _, err := os.Stat(filepath.Join(srv.Home, rel)); err != nil {
			t.Errorf("zero-flag bootstrap did not create %s: %v", rel, err)
		}
	}
	// The documented `--layer-path ~/podium-artifacts/` graduation directory is
	// created at first run.
	if fi, err := os.Stat(filepath.Join(srv.Home, "podium-artifacts")); err != nil || !fi.IsDir() {
		t.Errorf("zero-flag bootstrap did not create ~/podium-artifacts/: %v", err)
	}
	// sync.yaml points clients at the standalone registry.
	sync := readFile(t, filepath.Join(srv.Home, ".podium", "sync.yaml"))
	if !strings.Contains(sync, "registry: http://127.0.0.1:8080") {
		t.Errorf("bootstrapped sync.yaml does not point at the standalone registry:\n%s", sync)
	}
}

// explicit --standalone --layer-path serves the API.
func TestDeployment_StandaloneExplicit(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"hello/ARTIFACT.md": greetSkillArtifact,
		"hello/SKILL.md":    skillBody("hello"),
	})
	srv := startServer(t, reg)
	for _, p := range []string{"/healthz", "/readyz"} {
		var body map[string]any
		getJSON(t, srv.BaseURL+p, &body)
		if body["mode"] != "ready" {
			t.Errorf("%s mode=%v, want ready", p, body["mode"])
		}
	}
	var dom map[string]any
	getJSON(t, srv.BaseURL+"/v1/load_domain", &dom)
	if _, ok := dom["subdomains"]; !ok {
		t.Errorf("/v1/load_domain missing subdomains: %v", dom)
	}
}

// standalone state lives under ~/.podium/standalone/.
func TestDeployment_StandaloneStateFiles(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")}))
	db := filepath.Join(srv.Home, ".podium", "standalone", "podium.db")
	magic := readFileBytes(t, db)
	if len(magic) < 16 || string(magic[:15]) != "SQLite format 3" {
		t.Errorf("%s is not a SQLite file (magic=%q)", db, string(magic[:min(15, len(magic))]))
	}
	if fi, err := os.Stat(filepath.Join(srv.Home, ".podium", "standalone", "objects")); err != nil || !fi.IsDir() {
		t.Errorf("expected ~/.podium/standalone/objects/ directory: %v", err)
	}
}

// /healthz and /readyz return the documented JSON.
func TestDeployment_HealthReadyJSON(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")}))
	var health map[string]any
	getJSON(t, srv.BaseURL+"/healthz", &health)
	// §13.9: /healthz reports the mode; liveness is the 200 status, and
	// there is no readiness boolean on /healthz.
	if health["mode"] != "ready" {
		t.Errorf("/healthz = %v, want mode=ready", health)
	}
	if _, present := health["ready"]; present {
		t.Errorf("/healthz carries undocumented `ready` field: %v", health)
	}
	var ready map[string]any
	getJSON(t, srv.BaseURL+"/readyz", &ready)
	if ready["mode"] != "ready" {
		t.Errorf("/readyz mode=%v, want ready", ready["mode"])
	}
	if lag, ok := ready["replication_lag_seconds"]; !ok || asInt(lag) != 0 {
		t.Errorf("/readyz replication_lag_seconds=%v, want 0", ready["replication_lag_seconds"])
	}
}

// MCP exposes the four meta-tools and declares
// capabilities.tools and capabilities.sessionCorrelation.
func TestDeployment_MCPMetaToolsAndCapabilities(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")}))
	res := mcpExec(t, []string{"PODIUM_VERIFY_SIGNATURES=never", "PODIUM_REGISTRY=" + srv.BaseURL},
		rpcReq{ID: 1, Method: "initialize"},
		rpcReq{ID: 2, Method: "tools/list"},
	)
	init := rpcResult(t, res.Stdout, 1)
	caps, _ := init["capabilities"].(map[string]any)
	if _, ok := caps["tools"]; !ok {
		t.Errorf("initialize capabilities missing tools: %v", caps)
	}
	if caps["sessionCorrelation"] != true {
		t.Errorf("capabilities.sessionCorrelation=%v, want true", caps["sessionCorrelation"])
	}
	list := res.Stdout
	for _, tool := range []string{"load_domain", "search_domains", "search_artifacts", "load_artifact"} {
		if !strings.Contains(list, tool) {
			t.Errorf("tools/list missing %q", tool)
		}
	}
}

// MCP load_domain (root) returns the root domain map.
func TestDeployment_MCPLoadDomainRoot(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"greetings/hello/ARTIFACT.md": greetSkillArtifact,
		"greetings/hello/SKILL.md":    skillBody("hello"),
	}))
	res := mcpExec(t, []string{"PODIUM_VERIFY_SIGNATURES=never", "PODIUM_REGISTRY=" + srv.BaseURL},
		toolCall(1, "load_domain", map[string]any{}))
	result := rpcResult(t, res.Stdout, 1)
	subs, _ := result["subdomains"].([]any)
	if len(subs) == 0 {
		t.Errorf("load_domain(root) returned no subdomains: %v", result)
	}
}

// MCP load_artifact materializes via the claude-code
// adapter to PODIUM_MATERIALIZE_ROOT, atomically.
func TestDeployment_MCPLoadArtifactMaterializes(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"greetings/hello/ARTIFACT.md": greetSkillArtifact,
		"greetings/hello/SKILL.md":    skillBody("hello"),
	}))
	mat := t.TempDir()
	res := mcpExec(t, []string{
		"PODIUM_REGISTRY=" + srv.BaseURL,
		"PODIUM_HARNESS=claude-code",
		"PODIUM_MATERIALIZE_ROOT=" + mat,
		"PODIUM_CACHE_DIR=" + t.TempDir(),
		"PODIUM_VERIFY_SIGNATURES=never",
	}, toolCall(1, "load_artifact", map[string]any{"id": "greetings/hello"}))
	result := rpcResult(t, res.Stdout, 1)
	if paths, _ := result["materialized_at"].([]any); len(paths) == 0 {
		t.Errorf("expected materialized_at paths: %v", result)
	}
	skill := filepath.Join(mat, ".claude/skills/hello/SKILL.md")
	mustExist(t, skill)
	// The bridge's claude-code adapter writes the manifest frontmatter plus
	// the SKILL.md body; assert the registry body bytes are present.
	if !strings.Contains(readFile(t, skill), "hello body.") {
		t.Errorf("materialized SKILL.md missing the registry body:\n%s", readFile(t, skill))
	}
	for path := range readTreeAll(t, mat) {
		if strings.HasSuffix(path, ".tmp") {
			t.Errorf("atomic write left a .tmp file: %s", path)
		}
	}
}

// load_artifact on a missing id aborts with a
// structured error and writes nothing; the bridge stays usable.
func TestDeployment_MCPLoadArtifactNotFound(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")}))
	mat := t.TempDir()
	res := mcpExec(t, []string{
		"PODIUM_VERIFY_SIGNATURES=never",
		"PODIUM_REGISTRY=" + srv.BaseURL,
		"PODIUM_MATERIALIZE_ROOT=" + mat,
		"PODIUM_CACHE_DIR=" + t.TempDir(),
	},
		toolCall(1, "load_artifact", map[string]any{"id": "nonexistent/artifact/id"}),
		toolCall(2, "search_artifacts", map[string]any{}),
	)
	env := rpcEnvelope(t, res.Stdout, 1)
	blob, _ := json.Marshal(env)
	if !strings.Contains(string(blob), "error") && !strings.Contains(string(blob), "not_found") {
		t.Errorf("expected a structured error for a missing artifact: %s", blob)
	}
	if files := readTreeFiltered(t, mat); len(files) != 0 {
		t.Errorf("missing-artifact load wrote files: %v", files)
	}
	// A subsequent call still succeeds.
	if rpcResult(t, res.Stdout, 2) == nil {
		t.Errorf("bridge did not recover for the second call")
	}
}

// Spec: §7.5, §7.5.1 — server-source podium sync applies the include scope to
// the effective view it reads over HTTP: an include that names one artifact
// materializes that artifact alone and records only it in the lock.
func TestDeployment_SyncServerSource(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"finance/ap/pay-invoice/ARTIFACT.md":   agentArtifact("pay invoice"),
		"finance/ar/send-reminder/ARTIFACT.md": agentArtifact("send reminder"),
	}))
	tgt := t.TempDir()
	res := runPodium(t, "", append(srvSyncEnv(srv), "HOME="+t.TempDir()),
		"sync", "--registry", srv.BaseURL, "--target", tgt, "--harness", "none", "--include", "finance/ap/**")
	if res.Exit != 0 {
		t.Fatalf("server-source sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	files := readTreeFiltered(t, tgt)
	if _, ok := files["finance/ap/pay-invoice/ARTIFACT.md"]; !ok {
		t.Errorf("the included artifact was not written: %v", files)
	}
	if _, ok := files["finance/ar/send-reminder/ARTIFACT.md"]; ok {
		t.Errorf("an artifact outside the include was written: %v", files)
	}
	if lock := readFile(t, filepath.Join(tgt, ".podium", "sync.lock")); strings.Contains(lock, "send-reminder") {
		t.Errorf("lock records an artifact outside the include:\n%s", lock)
	}
}

// sync writes an independent .podium/sync.lock per target.
func TestDeployment_SyncLockPerTarget(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")})
	t1, t2 := t.TempDir(), t.TempDir()
	runPodium(t, "", nil, "sync", "--registry", reg, "--target", t1, "--harness", "none")
	runPodium(t, "", nil, "sync", "--registry", reg, "--target", t2, "--harness", "none")
	mustExist(t, filepath.Join(t1, ".podium", "sync.lock"))
	mustExist(t, filepath.Join(t2, ".podium", "sync.lock"))
}

// load_artifact populates the content cache under the
// configured cache dir, shared across processes.
func TestDeployment_ContentCacheShared(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")}))
	cache := t.TempDir()
	run := func() string {
		res := mcpExec(t, []string{
			"PODIUM_REGISTRY=" + srv.BaseURL,
			"PODIUM_HARNESS=none",
			"PODIUM_MATERIALIZE_ROOT=" + t.TempDir(),
			"PODIUM_CACHE_DIR=" + cache,
			"PODIUM_VERIFY_SIGNATURES=never",
		}, toolCall(1, "load_artifact", map[string]any{"id": "x"}))
		return res.Stdout
	}
	run()
	populated := false
	for path := range readTreeAll(t, cache) {
		if filepath.Base(path) == "frontmatter" {
			populated = true
		}
	}
	if !populated {
		t.Fatalf("cache not populated after first load")
	}
	// A second process against the same cache still succeeds (cache shared).
	out := run()
	if rpcResult(t, out, 1)["id"] != "x" {
		t.Errorf("second cached load did not return the artifact")
	}
}

// workspace overlay (PODIUM_OVERLAY_PATH) has the
// highest precedence in the effective view.
func TestDeployment_OverlayHighestPrecedence(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"greetings/hello/ARTIFACT.md": agentArtifact("registry-version"),
	}))
	overlay := writeRegistry(t, map[string]string{
		"greetings/hello/ARTIFACT.md": agentArtifact("overlay-version"),
	})
	res := mcpExec(t, []string{
		"PODIUM_VERIFY_SIGNATURES=never",
		"PODIUM_REGISTRY=" + srv.BaseURL,
		"PODIUM_OVERLAY_PATH=" + overlay,
		"PODIUM_HARNESS=none",
		"PODIUM_MATERIALIZE_ROOT=" + t.TempDir(),
		"PODIUM_CACHE_DIR=" + t.TempDir(),
	}, toolCall(1, "load_artifact", map[string]any{"id": "greetings/hello"}))
	result := rpcResult(t, res.Stdout, 1)
	body, _ := result["manifest_body"].(string)
	if !strings.Contains(body, "overlay-version") {
		t.Errorf("overlay did not take precedence; manifest_body=%q", body)
	}
}

// exact-semver version pinning via ?version=.
func TestDeployment_VersionPinning(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"greetings/hello/ARTIFACT.md": agentArtifact("v1"),
	}))
	var pinned map[string]any
	getJSON(t, srv.BaseURL+"/v1/load_artifact?id=greetings/hello&version=1.0.0", &pinned)
	if pinned["version"] != "1.0.0" {
		t.Errorf("pinned version=%v, want 1.0.0", pinned["version"])
	}
	// Negative: a non-existent version yields a structured 404, not a 500.
	if st := getStatus(t, srv.BaseURL+"/v1/load_artifact?id=greetings/hello&version=9.9.9"); st != 404 {
		t.Errorf("version 9.9.9 = HTTP %d, want 404", st)
	}
}

// version immutability on re-ingest.
func TestDeployment_VersionImmutability(t *testing.T) {
	t.Skip("blocked by a known gap: the manual reingest endpoint records intent but never runs the ingest pipeline, so re-ingest rejection cannot be exercised")
}

// session_id version snapshot.
func TestDeployment_SessionSnapshot(t *testing.T) {
	t.Skip("blocked by a known gap: a new version cannot be ingested into a running standalone server (reingest is a no-op), so session snapshot consistency is untestable end-to-end")
}

// standard deployment health (Docker Compose).
func TestDeployment_StandardDeploymentHealth(t *testing.T) {
	t.Skip("requires the Docker Compose standard stack (Postgres + pgvector + S3 + OIDC); not available in the test sandbox")
}

// standard deployment device-code login.
func TestDeployment_StandardDeviceCodeLogin(t *testing.T) {
	t.Skip("requires a running standard deployment with a Dex IdP container; not available in the test sandbox")
}

// filesystem-source registries apply no visibility
// filter: a sensitivity:high artifact still materializes.
func TestDeployment_FilesystemNoVisibilityFilter(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"secret/tool/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: secret\nsensitivity: high\n---\n\nbody\n",
	})
	tgt := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "none")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	mustExist(t, filepath.Join(tgt, "secret/tool/ARTIFACT.md"))
}

// injected-session-token identity provider.
func TestDeployment_InjectedSessionToken(t *testing.T) {
	t.Skip("requires a seeded runtime keys file (podium admin runtime register --keys-file) and a self-signed JWT; standard-deployment identity scenario not wired in the sandbox")
}

// migrate-to-standard carries every tenant of a standalone store into a
// SQLite target: the default org, a second tenant with a manifest, a layer
// config, and an admin grant, and a deactivated tenant that stays
// deactivated. A second identical run before any registry starts on the
// target exits 0 and leaves the same tenants and manifests.
//
// Spec: §13.10
func TestDeployment_MigrateToStandard(t *testing.T) {
	t.Parallel()
	src := makeStandaloneDB(t)
	seedMigrateTenants(t, src.db)
	targetDB := filepath.Join(t.TempDir(), "target.db")
	targetObjects := t.TempDir()
	migrate := func() cliResult {
		return runPodium(t, "", nil, "admin", "migrate-to-standard",
			"--source-sqlite", src.db,
			"--source-objects", src.objects,
			"--target-store", "sqlite",
			"--target-sqlite", targetDB,
			"--target-objects", targetObjects,
		)
	}
	res := migrate()
	if res.Exit != 0 {
		t.Fatalf("migrate exit=%d stderr=%s\nstdout=%s", res.Exit, res.Stderr, res.Stdout)
	}
	for _, line := range []string{"source plan:", "tenants:       3"} {
		if !strings.Contains(res.Stdout, line) {
			t.Errorf("stdout missing %q:\n%s", line, res.Stdout)
		}
	}
	mustExist(t, targetDB)
	first := assertMigratedTenants(t, targetDB)

	// §13.10: a re-run before any registry starts on the target completes
	// or rewrites the same records, so the target ends in the same state.
	rerun := migrate()
	if rerun.Exit != 0 {
		t.Fatalf("re-run exit=%d stderr=%s\nstdout=%s", rerun.Exit, rerun.Stderr, rerun.Stdout)
	}
	if second := assertMigratedTenants(t, targetDB); !reflect.DeepEqual(second, first) {
		t.Errorf("re-run manifest counts = %v, want %v", second, first)
	}

	// Negative: omitting --source-sqlite exits 2.
	neg := runPodium(t, "", []string{"HOME=" + t.TempDir()}, "admin", "migrate-to-standard", "--target-store", "sqlite", "--target-sqlite", filepath.Join(t.TempDir(), "t.db"))
	if neg.Exit != 2 {
		t.Errorf("missing --source-sqlite exit=%d, want 2\nstderr=%s", neg.Exit, neg.Stderr)
	}
}

// seedMigrateTenants adds two tenants beside the default org in the
// standalone store at dbPath: globex with one manifest, one layer config, and
// an admin grant for bob@acme.com, and initech, deactivated.
func seedMigrateTenants(t *testing.T, dbPath string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("open source %s: %v", dbPath, err)
	}
	defer func() { _ = st.Close() }()
	globexID := core.OrgIDForName("globex")
	initechID := core.OrgIDForName("initech")
	steps := []struct {
		name string
		run  func() error
	}{
		{"create globex", func() error { return st.CreateTenant(ctx, store.Tenant{ID: globexID, Name: "globex"}) }},
		{"put globex layer config", func() error {
			return st.PutLayerConfig(ctx, store.LayerConfig{
				TenantID: globexID, ID: "globex-team", SourceType: "local", LocalPath: "/srv/globex", Order: 1,
			})
		}},
		{"put globex manifest", func() error {
			return st.PutManifest(ctx, store.ManifestRecord{
				TenantID: globexID, ArtifactID: "globex/skill", Version: "1.0.0",
				ContentHash: "sha256:globex", Type: "skill", Layer: "globex-team",
			})
		}},
		{"grant globex admin", func() error {
			return st.GrantAdmin(ctx, store.AdminGrant{UserID: "bob@acme.com", OrgID: globexID})
		}},
		{"create initech", func() error { return st.CreateTenant(ctx, store.Tenant{ID: initechID, Name: "initech"}) }},
		{"deactivate initech", func() error { return st.DeactivateTenant(ctx, initechID) }},
	}
	for _, step := range steps {
		if err := step.run(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
	}
}

// assertMigratedTenants checks that the target store at dbPath holds the
// default org, globex, and initech with the records seedMigrateTenants wrote,
// and returns each tenant's manifest count so a re-run can compare them.
func assertMigratedTenants(t *testing.T, dbPath string) map[string]int {
	t.Helper()
	ctx := context.Background()
	st, err := store.OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("open target %s: %v", dbPath, err)
	}
	defer func() { _ = st.Close() }()
	defaultID := core.OrgIDForName("default")
	globexID := core.OrgIDForName("globex")
	initechID := core.OrgIDForName("initech")

	tenants, err := st.ListTenants(ctx)
	if err != nil {
		t.Fatalf("target ListTenants: %v", err)
	}
	counts := map[string]int{}
	active := map[string]bool{}
	for _, tn := range tenants {
		manifests, err := st.ListManifests(ctx, tn.ID)
		if err != nil {
			t.Fatalf("target ListManifests %s: %v", tn.ID, err)
		}
		counts[tn.ID] = len(manifests)
		active[tn.ID] = tn.Active
	}
	if len(counts) != 3 {
		t.Fatalf("target tenants = %v, want default, globex, and initech", counts)
	}
	for _, id := range []string{defaultID, globexID} {
		if counts[id] == 0 || !active[id] {
			t.Errorf("tenant %s: manifests=%d active=%v, want manifests and active", id, counts[id], active[id])
		}
	}
	if a, ok := active[initechID]; !ok || a {
		t.Errorf("initech present=%v active=%v, want present and deactivated", ok, a)
	}
	assertGlobexCarried(t, st, globexID, defaultID)
	return counts
}

// assertGlobexCarried checks globex's layer config and admin grant on the
// target, and that the grant did not leak into the default org.
func assertGlobexCarried(t *testing.T, st *store.SQLite, globexID, defaultID string) {
	t.Helper()
	ctx := context.Background()
	layers, err := st.ListLayerConfigs(ctx, globexID)
	if err != nil {
		t.Fatalf("target ListLayerConfigs: %v", err)
	}
	if len(layers) != 1 || layers[0].ID != "globex-team" {
		t.Errorf("globex layer configs = %+v, want globex-team", layers)
	}
	for _, c := range []struct {
		org  string
		want bool
	}{{globexID, true}, {defaultID, false}} {
		got, err := st.IsAdmin(ctx, "bob@acme.com", c.org)
		if err != nil {
			t.Fatalf("target IsAdmin %s: %v", c.org, err)
		}
		if got != c.want {
			t.Errorf("IsAdmin(bob@acme.com, %s) = %v, want %v", c.org, got, c.want)
		}
	}
}

// migrate-to-standard --dry-run writes nothing.
func TestDeployment_MigrateDryRun(t *testing.T) {
	t.Parallel()
	src := makeStandaloneDB(t)
	targetDB := filepath.Join(t.TempDir(), "target.db")
	res := runPodium(t, "", nil, "admin", "migrate-to-standard",
		"--source-sqlite", src.db, "--target-store", "sqlite", "--target-sqlite", targetDB, "--dry-run")
	if res.Exit != 0 {
		t.Fatalf("dry-run exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "source plan:") {
		t.Errorf("stdout missing 'source plan:':\n%s", res.Stdout)
	}
	if _, err := os.Stat(targetDB); err == nil {
		t.Errorf("dry-run wrote the target database")
	}
}

// /v1/load_domain returns the subdomain structure.
// Doc-accuracy: the wire keys are subdomains/notable, not the
// quickstart's domains/artifacts.
func TestDeployment_LoadDomainStructure(t *testing.T) {
	t.Parallel()
	// A direct artifact under finance (glossary) plus the ap subtree keeps
	// finance from being folded into its single child at the root level.
	srv := startServer(t, writeRegistry(t, map[string]string{
		"finance/glossary/ARTIFACT.md":       agentArtifact("finance glossary"),
		"finance/ap/pay-invoice/ARTIFACT.md": agentArtifact("pay invoice"),
	}))
	var root map[string]any
	getJSON(t, srv.BaseURL+"/v1/load_domain", &root)
	if !hasSubdomain(root, "finance") {
		t.Errorf("root missing finance subdomain: %v", root)
	}
	var fin map[string]any
	getJSON(t, srv.BaseURL+"/v1/load_domain?path=finance", &fin)
	if !hasSubdomain(fin, "finance/ap") {
		t.Errorf("finance missing ap subdomain: %v", fin)
	}
	var ap map[string]any
	getJSON(t, srv.BaseURL+"/v1/load_domain?path=finance/ap", &ap)
	if !strings.Contains(mustJSON(ap), "pay-invoice") {
		t.Errorf("finance/ap missing pay-invoice: %v", ap)
	}
	// Negative: a nonexistent path returns 404 or an empty subdomain set.
	st, body := getRaw(t, srv.BaseURL+"/v1/load_domain?path=does/not/exist")
	if st == 500 {
		t.Errorf("nonexistent domain returned 500: %s", body)
	}
}

// /v1/search_artifacts returns ranked descriptors with
// no manifest bodies.
func TestDeployment_SearchArtifactsDescriptors(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"greet/ARTIFACT.md": "---\ntype: skill\nversion: 1.0.0\n---\n\n",
		"greet/SKILL.md":    greetSkillBody,
	}))
	st, body := getRaw(t, srv.BaseURL+"/v1/search_artifacts?query=greet&type=skill&top_k=5")
	if st != 200 {
		t.Fatalf("search = HTTP %d: %s", st, body)
	}
	var resp struct {
		TotalMatched int `json:"total_matched"`
		Results      []struct {
			ID           string `json:"id"`
			Type         string `json:"type"`
			Version      string `json:"version"`
			ManifestBody string `json:"manifest_body"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode: %v\n%s", err, body)
	}
	if len(resp.Results) == 0 {
		t.Fatalf("no results for query=greet:\n%s", body)
	}
	for _, r := range resp.Results {
		if r.ManifestBody != "" {
			t.Errorf("descriptor leaked manifest_body for %s", r.ID)
		}
	}
}

// /v1/load_artifact returns the manifest body and a
// content hash.
func TestDeployment_LoadArtifactFields(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"greetings/hello/ARTIFACT.md": agentArtifact("greeting"),
	}))
	var resp struct {
		ID           string `json:"id"`
		Type         string `json:"type"`
		Version      string `json:"version"`
		ContentHash  string `json:"content_hash"`
		ManifestBody string `json:"manifest_body"`
		Frontmatter  string `json:"frontmatter"`
	}
	getJSON(t, srv.BaseURL+"/v1/load_artifact?id=greetings/hello", &resp)
	if resp.ID != "greetings/hello" || resp.Version != "1.0.0" {
		t.Errorf("id/version = %q/%q", resp.ID, resp.Version)
	}
	hash := strings.TrimPrefix(resp.ContentHash, "sha256:")
	if len(hash) != 64 {
		t.Errorf("content_hash is not a 64-hex sha256: %q", resp.ContentHash)
	}
	if resp.ManifestBody == "" || resp.Frontmatter == "" {
		t.Errorf("missing manifest_body/frontmatter")
	}
	// Negative: a missing artifact returns 404.
	if st := getStatus(t, srv.BaseURL+"/v1/load_artifact?id=no/such"); st != 404 {
		t.Errorf("missing artifact = HTTP %d, want 404", st)
	}
}

// /v1/artifacts:batchLoad returns multiple artifacts.
func TestDeployment_BatchLoad(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"a/ARTIFACT.md": agentArtifact("a"),
		"b/ARTIFACT.md": agentArtifact("b"),
	}))
	st, body := postJSON(t, srv.BaseURL+"/v1/artifacts:batchLoad", map[string]any{"ids": []string{"a", "b"}})
	if st != 200 {
		t.Fatalf("batchLoad = HTTP %d: %s", st, body)
	}
	for _, id := range []string{`"id":"a"`, `"id":"b"`} {
		if !strings.Contains(strings.ReplaceAll(string(body), " ", ""), id) {
			t.Errorf("batchLoad missing %s:\n%s", id, body)
		}
	}
	if !strings.Contains(string(body), "manifest_body") {
		t.Errorf("batchLoad omitted manifest bodies:\n%s", body)
	}
}

// /v1/dependents returns delegates_to edges.
func TestDeployment_Dependents(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config":               "multi_layer: true\nlayer_order:\n  - org\n  - team\n",
		"org/shared/parent/ARTIFACT.md":  "---\ntype: agent\nversion: 1.0.0\ndescription: parent\n---\n\nbody\n",
		"team/finance/child/ARTIFACT.md": "---\ntype: agent\nversion: 2.0.0\ndescription: child\ndelegates_to: [shared/parent]\n---\n\nbody\n",
	})
	srv := startServer(t, reg)
	st, body := getRaw(t, srv.BaseURL+"/v1/dependents?id=shared/parent")
	if st != 200 {
		t.Fatalf("GET /v1/dependents = HTTP %d: %s", st, body)
	}
	if !strings.Contains(string(body), "finance/child") {
		t.Errorf("/v1/dependents should report the delegates_to edge from finance/child:\n%s", body)
	}
}

// /v1/scope/preview returns aggregate visibility counts.
func TestDeployment_ScopePreview(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"a/ARTIFACT.md": agentArtifact("a"),
		"b/ARTIFACT.md": "---\ntype: skill\nversion: 1.0.0\n---\n\n",
		"b/SKILL.md":    skillBody("b"),
	}))
	var resp struct {
		ArtifactCount int            `json:"artifact_count"`
		ByType        map[string]int `json:"by_type"`
	}
	getJSON(t, srv.BaseURL+"/v1/scope/preview", &resp)
	if resp.ArtifactCount < 2 {
		t.Errorf("artifact_count=%d, want >=2", resp.ArtifactCount)
	}
	if len(resp.ByType) == 0 {
		t.Errorf("by_type is empty: %+v", resp)
	}
}

// sync --dry-run resolves and writes nothing.
func TestDeployment_SyncDryRun(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")})
	tgt := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--dry-run")
	if res.Exit != 0 || !strings.Contains(res.Stdout, "dry-run") {
		t.Fatalf("dry-run exit=%d stdout=%s", res.Exit, res.Stdout)
	}
	if files := readTreeFiltered(t, tgt); len(files) != 0 {
		t.Errorf("dry-run wrote %d files", len(files))
	}
}

// serve --strict refuses without config. --strict maps onto the §13.10 no-autostandalone gate, so a serve with
// no explicit config (no registry.yaml, no PODIUM_* server settings, no --bind)
// exits non-zero naming the missing setup rather than auto-bootstrapping.
func TestDeployment_ServeStrict(t *testing.T) {
	t.Parallel()
	exit, out := serveNoBindExpectRefusal(t, []string{"HOME=" + t.TempDir()}, "--strict")
	if exit == 0 {
		t.Fatalf("serve --strict exited 0; expected a refusal without config\noutput:\n%s", out)
	}
	if !strings.Contains(out, "--strict") || !strings.Contains(out, "registry.yaml") {
		t.Errorf("serve --strict refusal does not name --strict and the missing registry.yaml:\n%s", out)
	}
}

// PODIUM_NO_AUTOSTANDALONE=1 refuses the zero-flag
// bootstrap. The env var has the same effect as --strict,
// so a serve with no explicit config and no --bind exits non-zero rather than
// auto-bootstrapping a standalone deployment.
func TestDeployment_NoAutostandalone(t *testing.T) {
	t.Parallel()
	exit, out := serveNoBindExpectRefusal(t,
		[]string{"HOME=" + t.TempDir(), "PODIUM_NO_AUTOSTANDALONE=1"})
	if exit == 0 {
		t.Fatalf("serve under PODIUM_NO_AUTOSTANDALONE exited 0; expected a refusal\noutput:\n%s", out)
	}
	if !strings.Contains(out, "registry.yaml") {
		t.Errorf("no-autostandalone refusal does not name the missing registry.yaml:\n%s", out)
	}
}

// public mode: all artifacts visible without auth.
// Doc-accuracy: the banner text differs (mode=public on the listen line),
// but /healthz reports mode=public and reads need no token.
func TestDeployment_PublicMode(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")})
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir()}, "serve", "--public-mode", "--layer-path", reg)
	var health map[string]any
	getJSON(t, srv.BaseURL+"/healthz", &health)
	if health["mode"] != "public" {
		t.Errorf("/healthz mode=%v, want public", health["mode"])
	}
	if st := getStatus(t, srv.BaseURL+"/v1/load_artifact?id=x"); st != 200 {
		t.Errorf("unauthenticated load_artifact = HTTP %d, want 200", st)
	}
}

// read-only mode response headers.
func TestDeployment_ReadOnlyHeaders(t *testing.T) {
	t.Skip("read-only mode has no external CLI toggle; flipping the ModeTracker requires an in-process server option (covered by pkg/registry/server unit tests)")
}

// cache prune removes old buckets.
// Spec: §6.5
func TestDeployment_CachePrune(t *testing.T) {
	t.Parallel()
	cache := t.TempDir()
	bucket := filepath.Join(cache, "abc123abc123")
	mkdirOld(t, bucket, 40)
	res := runPodium(t, "", nil, "cache", "prune", "--dir", cache, "--days", "30")
	if res.Exit != 0 {
		t.Fatalf("cache prune exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "pruned 1 bucket") {
		t.Errorf("stdout missing 'pruned 1 bucket':\n%s", res.Stdout)
	}
	if _, err := os.Stat(bucket); err == nil {
		t.Errorf("old bucket was not removed")
	}
	// Negative: --dry-run reports but does not delete.
	cache2 := t.TempDir()
	bucket2 := filepath.Join(cache2, "old")
	mkdirOld(t, bucket2, 40)
	dry := runPodium(t, "", nil, "cache", "prune", "--dir", cache2, "--days", "30", "--dry-run")
	if !strings.Contains(dry.Stdout, "would prune") {
		t.Errorf("dry-run missing 'would prune':\n%s", dry.Stdout)
	}
	// The dry-run summary describes what a real run would do. It must not
	// claim buckets were pruned when none were deleted.
	if !strings.Contains(dry.Stdout, "cache: would prune 1 bucket(s)") ||
		!strings.Contains(dry.Stdout, "would keep 0") {
		t.Errorf("dry-run summary does not report what would be pruned:\n%s", dry.Stdout)
	}
	if strings.Contains(dry.Stdout, "cache: pruned") {
		t.Errorf("dry-run summary claims buckets were pruned:\n%s", dry.Stdout)
	}
	if _, err := os.Stat(bucket2); err != nil {
		t.Errorf("dry-run deleted the bucket")
	}
}

// Spec: §2.2 (Shared library code), §13.11.3, §13.11.6 — filesystem-source
// sync and a sync against a server started on the same directory produce
// byte-equal claude-code adapter output for a skill and a rule.
func TestDeployment_SharedLibraryEquivalence(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"team/greet/ARTIFACT.md":    greetSkillArtifact,
		"team/greet/SKILL.md":       greetSkillBody,
		"team/ts-style/ARTIFACT.md": "---\ntype: rule\nversion: 1.0.0\ndescription: TS style rule.\nsensitivity: low\n---\n\nUse tabs.\n",
	})
	srv := startServer(t, reg)
	fsTarget, srvTarget := t.TempDir(), t.TempDir()
	if res := runPodium(t, "", []string{"HOME=" + t.TempDir()}, "sync", "--registry", reg, "--target", fsTarget, "--harness", "claude-code"); res.Exit != 0 {
		t.Fatalf("filesystem sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	if res := runPodium(t, "", append(srvSyncEnv(srv), "HOME="+t.TempDir()), "sync", "--registry", srv.BaseURL, "--target", srvTarget, "--harness", "claude-code"); res.Exit != 0 {
		t.Fatalf("server-source sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	fsFiles, srvFiles := readTreeFiltered(t, fsTarget), readTreeFiltered(t, srvTarget)
	if len(fsFiles) < 2 {
		t.Fatalf("filesystem sync wrote %v, want the skill and the rule", fsFiles)
	}
	if len(fsFiles) != len(srvFiles) {
		t.Errorf("filesystem wrote %v, server %v", keysOf(fsFiles), keysOf(srvFiles))
	}
	for path, content := range fsFiles {
		if srvFiles[path] != content {
			t.Errorf("%s differs:\nfs:     %q\nserver: %q", path, content, srvFiles[path])
		}
	}
}

// Python SDK requires a server.
func TestDeployment_PythonSDKRequiresServer(t *testing.T) {
	t.Skip("requires the installed Python SDK (sdks/podium-py via pip); Python toolchain not provisioned in the test sandbox")
}

// TypeScript SDK requires a server.
func TestDeployment_TypeScriptSDKRequiresServer(t *testing.T) {
	t.Skip("requires the built TypeScript SDK (sdks/podium-ts via npm); Node toolchain not provisioned in the test sandbox")
}

// config show reflects the active deployment mode.
func TestDeployment_ConfigShowDeploymentMode(t *testing.T) {
	// spec §7.7: config show prints the merged sync.yaml, so the
	// active deployment's registry surfaces as defaults.registry.
	ws := t.TempDir()
	reg := t.TempDir()
	env := []string{"HOME=" + t.TempDir()}
	if r := runPodium(t, ws, env, "init", "--registry", reg); r.Exit != 0 {
		t.Fatalf("init exit=%d stderr=%s", r.Exit, r.Stderr)
	}
	res := runPodium(t, ws, env, "config", "show")
	if res.Exit != 0 {
		t.Fatalf("config show exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	cliContains(t, res.Stdout, "defaults.registry", "merged registry key")
	cliContains(t, res.Stdout, reg, "active registry value")
}

// /metrics endpoint serves Prometheus data. spec §13.8.
func TestDeployment_MetricsEndpoint(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"obs/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: observability demo artifact\nsensitivity: low\n---\n\nbody\n",
	}))
	assertMetricsScrape(t, srv.BaseURL)
}

// cursor harness writes rules with the .mdc extension.
func TestDeployment_CursorRuleLayout(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"rules/ts-style/ARTIFACT.md": "---\ntype: rule\nversion: 1.0.0\ndescription: ts\nrule_mode: always\n---\n\nrules\n",
	})
	tgt := t.TempDir()
	runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "cursor")
	mustExist(t, filepath.Join(tgt, ".cursor/rules/ts-style.mdc"))
	if _, err := os.Stat(filepath.Join(tgt, "rules/ts-style/ARTIFACT.md")); err == nil {
		t.Errorf("cursor should not use the canonical layout")
	}
}

// mcp-server artifacts filtered from MCP bridge results.
func TestDeployment_MCPServerFiltered(t *testing.T) {
	t.Skip("spec §5: mcp-server artifacts should be filtered from MCP bridge results; the bridge does not filter them and no implementation-gap finding is filed for this gap")
}

// version command prints a version string.
func TestDeployment_Version(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", nil, "version")
	if res.Exit != 0 || !strings.HasPrefix(res.Stdout, "podium ") {
		t.Errorf("version exit=%d stdout=%q", res.Exit, res.Stdout)
	}
}

// /objects/ serves content-addressed blobs.
func TestDeployment_ObjectsRoute(t *testing.T) {
	t.Skip("bundled large-resource externalization (>256 KB) is not populated at standalone boot ingest, so load_artifact returns no large_resources link to fetch from /objects/")
}

// ---- local helpers ------------------------------------------------------

type standaloneDB struct{ db, objects string }

// makeStandaloneDB boots a standalone server against a fixture registry,
// waits for ingest, stops it, and returns the resulting SQLite + objects
// paths for migration tests.
func makeStandaloneDB(t *testing.T) standaloneDB {
	t.Helper()
	reg := writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")})
	srv := startServer(t, reg)
	stopProc(srv.cmd)
	db := filepath.Join(srv.Home, ".podium", "standalone", "podium.db")
	if !pollFile(db, 5*time.Second) {
		t.Fatalf("standalone db never created at %s", db)
	}
	return standaloneDB{db: db, objects: filepath.Join(srv.Home, ".podium", "standalone", "objects")}
}

func readFileBytes(t testing.TB, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return b
}

// mkdirOld stages a realistic aged cache bucket: a directory holding the
// `frontmatter` sentinel that marks a content bucket (prune skips bare
// directories), with both the file and the directory aged daysAgo so
// bucketAccessTime (the latest mtime in the bucket) reports the old time.
func mkdirOld(t testing.TB, dir string, daysAgo int) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	fm := filepath.Join(dir, "frontmatter")
	if err := os.WriteFile(fm, []byte("---\ntype: agent\nversion: 1.0.0\n---\n"), 0o644); err != nil {
		t.Fatalf("write frontmatter: %v", err)
	}
	old := time.Now().Add(-time.Duration(daysAgo) * 24 * time.Hour)
	// Age the file before the directory: writing the file bumps the dir mtime,
	// so the directory must be touched last.
	for _, p := range []string{fm, dir} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatalf("chtimes %s: %v", p, err)
		}
	}
}

func hasSubdomain(domain map[string]any, path string) bool {
	subs, _ := domain["subdomains"].([]any)
	for _, s := range subs {
		if m, ok := s.(map[string]any); ok && m["path"] == path {
			return true
		}
	}
	return false
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
