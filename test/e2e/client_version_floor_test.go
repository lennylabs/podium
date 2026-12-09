package e2e

// End-to-end tests for docs/deployment/operations/upgrading.md (D-client-floor).
// The page's "Retiring an old client version" procedure sets
// PODIUM_CLIENT_UPGRADE_MESSAGE and PODIUM_CLIENT_MIN_VERSIONS, restarts the
// registry, and confirms the refusal with a request that reports an old
// version. The file also pins the §7.2.3 client version floor through the
// built binaries: the startup refusals, the CLI and MCP surfaces, the order
// before authentication, and the agreement of standalone and standard
// registries.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/buildinfo"
	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/clientfloor"
)

// floorMinimum is above every version a test binary reports, so each Podium
// client the tests run is below it.
const floorMinimum = "99.0.0"

// floorMessage is the operator message the floor tests configure. The
// substituted text pins both placeholders.
const floorMessage = "Your current version ({version}) is no longer supported. Please update podium to {minimum}. More info: https://wiki.acme.com/podium"

// floorWant is floorMessage as the registry substitutes it for a client of
// this build.
func floorWant() string {
	return strings.NewReplacer("{version}", buildinfo.Version, "{minimum}", floorMinimum).Replace(floorMessage)
}

// floorRegistry starts a standalone registry over a one-artifact layer whose
// floor refuses every Podium client of this build.
func floorRegistry(t *testing.T, extraEnv ...string) *serverProc {
	t.Helper()
	reg := writeRegistry(t, map[string]string{
		"ts-style/ARTIFACT.md": "---\ntype: rule\nversion: 1.0.0\ndescription: TypeScript style rule.\nsensitivity: low\n---\n\nUse tabs.\n",
	})
	env := append([]string{
		"HOME=" + t.TempDir(),
		"PODIUM_CLIENT_MIN_VERSIONS=cli=" + floorMinimum + ",mcp=" + floorMinimum + ",sdk=" + floorMinimum,
		"PODIUM_CLIENT_UPGRADE_MESSAGE=" + floorMessage,
	}, extraEnv...)
	return startServerArgs(t, env, "serve", "--standalone", "--layer-path", reg)
}

// Spec: §7.2.3, §13.12 — an invalid PODIUM_CLIENT_MIN_VERSIONS, an invalid
// client_min_versions key, and an invalid message refuse the start of the
// built binary with config.invalid naming the setting.
func TestClientFloor_InvalidSettingsRefuseStart(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	cfg := filepath.Join(home, "registry.yaml")
	if err := os.WriteFile(cfg, []byte("registry:\n  client_min_versions:\n    web: 1.0.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		env  []string
		want string
	}{
		{"not semver", []string{"PODIUM_CLIENT_MIN_VERSIONS=cli=0.8"}, "config.invalid: PODIUM_CLIENT_MIN_VERSIONS"},
		{"unknown client", []string{"PODIUM_CLIENT_MIN_VERSIONS=web=1.0.0"}, "config.invalid: PODIUM_CLIENT_MIN_VERSIONS"},
		{"file key", []string{"PODIUM_CONFIG_FILE=" + cfg}, "config.invalid: registry.yaml client_min_versions"},
		{"message", []string{"PODIUM_CLIENT_UPGRADE_MESSAGE=" + strings.Repeat("x", 513)}, "config.invalid: PODIUM_CLIENT_UPGRADE_MESSAGE"},
		// Spec: §7.2.3 — the built-in minimums of cli and sdk are 0.8.0, so
		// an operator minimum below them refuses the start.
		{"cli below the built-in minimum", []string{"PODIUM_CLIENT_MIN_VERSIONS=cli=0.7.0"}, "built-in minimum 0.8.0"},
		{"sdk below the built-in minimum", []string{"PODIUM_CLIENT_MIN_VERSIONS=sdk=0.8.0-rc.1"}, "built-in minimum 0.8.0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := append([]string{"HOME=" + t.TempDir(), "PODIUM_BIND=127.0.0.1:0"}, tc.env...)
			res := runPodium(t, "", env, "serve", "--standalone", "--layer-path", t.TempDir())
			if res.Exit == 0 || !strings.Contains(res.Stderr, tc.want) {
				t.Errorf("exit = %d, stderr = %q, want a non-zero exit naming %q", res.Exit, res.Stderr, tc.want)
			}
		})
	}
}

// Spec: §7.2.3 — the podium CLI, a read command and a one-shot podium sync
// alike, writes the rendered message alone on standard error and exits 1,
// and podium sync writes no file.
func TestClientFloor_CLIPrintsTheMessageAndExits(t *testing.T) {
	t.Parallel()
	srv := floorRegistry(t)
	want := floorWant() + "\n"

	search := runPodium(t, "", nil, "search", "--registry", srv.BaseURL, "typescript")
	if search.Exit != 1 || search.Stderr != want || search.Stdout != "" {
		t.Errorf("podium search: exit=%d stdout=%q stderr=%q, want exit 1 and stderr %q", search.Exit, search.Stdout, search.Stderr, want)
	}
	jsonSearch := runPodium(t, "", nil, "search", "--json", "--registry", srv.BaseURL, "typescript")
	if jsonSearch.Exit != 1 || jsonSearch.Stderr != want || jsonSearch.Stdout != "" {
		t.Errorf("podium search --json: exit=%d stdout=%q stderr=%q", jsonSearch.Exit, jsonSearch.Stdout, jsonSearch.Stderr)
	}

	target := t.TempDir()
	sync := runPodium(t, "", append(srvSyncEnv(srv), "HOME="+t.TempDir()),
		"sync", "--registry", srv.BaseURL, "--target", target, "--harness", "claude-code")
	if sync.Exit != 1 || sync.Stderr != want {
		t.Errorf("podium sync: exit=%d stdout=%q stderr=%q, want exit 1 and stderr %q", sync.Exit, sync.Stdout, sync.Stderr, want)
	}
	entries, _ := os.ReadDir(target)
	for _, e := range entries {
		if e.Name() != ".podium" {
			t.Errorf("podium sync wrote %s after the refusal", e.Name())
		}
	}
}

// Spec: §7.2.3, §4.6 (Layer-qualified reads) — the floor covers the reads
// that name one layer's copy: podium verify of a layer-qualified reference
// writes the rendered message alone on standard error and exits 1, and a
// podium-mcp resources/read of an @layer: URI answers with the refusal as a
// JSON-RPC error.
func TestClientFloor_LayerQualifiedReads(t *testing.T) {
	t.Parallel()
	srv := floorRegistry(t)
	want := floorWant() + "\n"
	verify := runPodium(t, "", []string{"HOME=" + t.TempDir()}, "verify", "--registry", srv.BaseURL, "ts-style@layer:local")
	if verify.Exit != 1 || verify.Stderr != want || verify.Stdout != "" {
		t.Errorf("podium verify: exit=%d stdout=%q stderr=%q, want exit 1 and stderr %q", verify.Exit, verify.Stdout, verify.Stderr, want)
	}
	res := mcpExec(t, resourceErrorEnv(t, srv.BaseURL),
		rpcReq{ID: 1, Method: "initialize", Params: map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "cursor", "version": "2.0"}}},
		rpcReq{ID: 2, Method: "resources/read", Params: map[string]any{"uri": "podium://artifact/ts-style@layer:local"}},
	)
	cliWantExit(t, res, 0, "podium-mcp resources/read")
	code, message, data := rpcResourceError(t, res.Stdout, 2)
	if code != -32603 || message != floorWant() || data["code"] != "registry.client_version_unsupported" {
		t.Errorf("resources/read: error = %d %q %v", code, message, data)
	}
}

// Spec: §7.2.3 — a client removes the control characters of a message
// whatever the registry sends, so a registry cannot write a terminal escape
// sequence through the CLI.
func TestClientFloor_CLIRemovesControlCharacters(t *testing.T) {
	t.Parallel()
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"code":"registry.client_version_unsupported","message":"\u001b[2J\u001b]0;pwned\u0007Update\u009b31m podium.\r\n","details":{"client":"cli","version":"0.7.0","minimum":"0.8.0"},"retryable":false}`)
	}))
	t.Cleanup(fake.Close)
	res := runPodium(t, "", nil, "search", "--registry", fake.URL, "typescript")
	if want := "[2J]0;pwnedUpdate31m podium.\n"; res.Exit != 1 || res.Stderr != want {
		t.Errorf("exit=%d stderr=%q, want exit 1 and stderr %q", res.Exit, res.Stderr, want)
	}
}

// Spec: §6.1.1, §7.2.3 — podium-mcp returns the refusal as the tool error:
// isError is set, the content text block is the rendered message alone, and
// structuredContent carries the envelope with its details.
func TestClientFloor_MCPReturnsTheToolError(t *testing.T) {
	t.Parallel()
	srv := floorRegistry(t)
	env := []string{
		"PODIUM_REGISTRY=" + srv.BaseURL,
		"PODIUM_HARNESS=claude-code",
		"PODIUM_MATERIALIZE_ROOT=" + t.TempDir(),
		"PODIUM_CACHE_DIR=" + t.TempDir(),
		"PODIUM_VERIFY_SIGNATURES=never",
	}
	res := mcpExec(t, env,
		rpcReq{ID: 1, Method: "initialize", Params: map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "cursor", "version": "2.0"}}},
		toolCall(2, "search_artifacts", map[string]any{"query": "typescript"}),
		toolCall(3, "load_artifact", map[string]any{"id": "ts-style"}),
	)
	for _, id := range []int{2, 3} {
		env := rpcEnvelope(t, res.Stdout, id)
		result, _ := env["result"].(map[string]any)
		if result["isError"] != true {
			t.Errorf("id=%d: isError = %v, want true\n%s", id, result["isError"], res.Stdout)
		}
		content, _ := result["content"].([]any)
		if len(content) != 1 {
			t.Fatalf("id=%d: content = %v", id, result["content"])
		}
		block, _ := content[0].(map[string]any)
		if block["text"] != floorWant() {
			t.Errorf("id=%d: content text = %q, want %q", id, block["text"], floorWant())
		}
		sc, _ := result["structuredContent"].(map[string]any)
		details, _ := sc["details"].(map[string]any)
		if sc["code"] != "registry.client_version_unsupported" || sc["message"] != floorWant() ||
			details["client"] != "mcp" || details["version"] != buildinfo.Version || details["minimum"] != floorMinimum {
			t.Errorf("id=%d: structuredContent = %v", id, sc)
		}
	}
}

// floorRequest sends one request to base+path with the given client header
// and bearer token and returns the status and body.
func floorRequest(t *testing.T, base, path, client, token string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if client != "" {
		req.Header.Set(audit.ClientHeader, client)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// Spec: §7.2.3, §6.3.2 — the floor runs before authentication: an old
// client presenting an expired token reads the upgrade notice, and the same
// token from a current client is refused by authentication.
func TestClientFloor_RefusesBeforeAuthentication(t *testing.T) {
	t.Parallel()
	priv, pemPath := injKeyPair(t)
	reg := writeRegistry(t, map[string]string{"finance/ledger/ARTIFACT.md": agentArtifact("quarterly ledger")})
	srv := startServerArgs(t, []string{
		"HOME=" + t.TempDir(),
		"PODIUM_IDENTITY_PROVIDER=injected-session-token",
		"PODIUM_OAUTH_AUDIENCE=" + injAudience,
		"PODIUM_RUNTIME_KEYS_PATH=" + injSeedRuntimeKeys(t, pemPath),
		"PODIUM_DEFAULT_LAYER_VISIBILITY=public",
		"PODIUM_CLIENT_MIN_VERSIONS=mcp=0.8.0",
	}, "serve", "--standalone", "--layer-path", reg)
	claims := injClaims("alice@acme.com")
	claims["exp"] = time.Now().Add(-time.Hour).Unix()
	expired := injSignJWT(t, priv, claims)

	status, body := floorRequest(t, srv.BaseURL, "/v1/search_artifacts?query=ledger", "name=mcp&version=0.7.0", expired)
	if status != http.StatusBadRequest || !strings.Contains(body, `"registry.client_version_unsupported"`) {
		t.Errorf("old client with an expired token: %d %s, want the 400 refusal", status, body)
	}
	status, body = floorRequest(t, srv.BaseURL, "/v1/search_artifacts?query=ledger", "name=mcp&version=0.8.0", expired)
	if status != http.StatusUnauthorized || !strings.Contains(body, "auth.token_expired") {
		t.Errorf("current client with an expired token: %d %s, want 401 auth.token_expired", status, body)
	}
}

// Spec: §7.2.3, §11 — a standalone registry and a standard registry started
// with the same floor settings refuse and admit the same requests with the
// same status and body.
func TestClientFloor_StandaloneAndStandardAgree(t *testing.T) {
	t.Parallel()
	layerRoot := writeRegistry(t, map[string]string{"welcome/ARTIFACT.md": agentArtifact("public welcome")})
	floorEnv := []string{
		"PODIUM_CLIENT_MIN_VERSIONS=cli=0.8.0,sdk=0.9.0-rc.2",
		"PODIUM_CLIENT_UPGRADE_MESSAGE=" + floorMessage,
		"PODIUM_SIGN=none",
	}
	standalone := startServerArgs(t, append([]string{"HOME=" + t.TempDir()}, floorEnv...), "serve", "--standalone", "--layer-path", layerRoot)

	home := t.TempDir()
	cfg := filepath.Join(home, "registry.yaml")
	doc := "registry:\n  layers:\n    - id: welcome\n      source:\n        local:\n          path: " + layerRoot + "\n      visibility:\n        public: true\n"
	if err := os.WriteFile(cfg, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	standard := startServerArgs(t, append([]string{
		"HOME=" + home,
		"PODIUM_CONFIG_FILE=" + cfg,
		"PODIUM_REGISTRY_STORE=sqlite",
		"PODIUM_SQLITE_PATH=" + filepath.Join(home, "podium.db"),
		"PODIUM_NO_AUTOSTANDALONE=1",
		"PODIUM_INGEST_OFFLINE=true",
	}, floorEnv...), "serve")

	requests := []struct{ path, client string }{
		{"/v1/search_artifacts?query=welcome", "name=cli&version=0.7.0"},
		{"/v1/search_artifacts?query=welcome", "name=sdk&version=0.9.0-rc.1"},
		{"/v1/search_artifacts?query=welcome", "name=sdk&version=0.9.0-rc.2"},
		{"/v1/search_artifacts?query=welcome", "name=sdk&version=0.0.0-dev"},
		{"/v1/search_artifacts?query=welcome", "name=cli&version=0.8.0"},
		{"/v1/search_artifacts?query=welcome", "name=mcp&version=0.1.0"},
		{"/v1/search_artifacts?query=welcome", "name=mcp&version=v0.7.0"},
		{"/v1/search_artifacts?query=welcome", ""},
		{"/v1/load_domain", "name=cli&version=0.1.0"},
		{"/healthz", "name=cli&version=0.1.0"},
	}
	for _, r := range requests {
		s1, b1 := floorRequest(t, standalone.BaseURL, r.path, r.client, "")
		s2, b2 := floorRequest(t, standard.BaseURL, r.path, r.client, "")
		if s1 != s2 {
			t.Errorf("%s %q: standalone %d, standard %d", r.path, r.client, s1, s2)
		}
		if s1 == http.StatusBadRequest && b1 != b2 {
			t.Errorf("%s %q: refusal bodies differ:\n%s\n%s", r.path, r.client, b1, b2)
		}
		var env struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal([]byte(b1), &env)
		refused := env.Code == "registry.client_version_unsupported"
		// The built-in mcp minimum of 0.8.0 refuses the 0.1.0 and 0.7.0 MCP
		// server on both registries, and the 0.0.0 rule admits a source
		// tree's SDK.
		builtinMCP := clientfloor.BuiltinMinimums()["mcp"] != ""
		wantRefused := r.client == "name=cli&version=0.7.0" || r.client == "name=sdk&version=0.9.0-rc.1" || (r.path == "/v1/load_domain") || (builtinMCP && (r.client == "name=mcp&version=0.1.0" || r.client == "name=mcp&version=v0.7.0"))
		if refused != wantRefused {
			t.Errorf("%s %q: refused = %v, want %v (%d %s)", r.path, r.client, refused, wantRefused, s1, b1)
		}
	}
}

// Spec: §7.2.3 — the documented retirement procedure: with the message and
// the minimums set as the page shows, a request that reports cli 0.7.0 is
// refused with 400, the substituted message, and a log line that starts with
// "client floor: refused", and the health check stays open to it.
func TestClientFloor_RetireAClientVersion(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"welcome/ARTIFACT.md": agentArtifact("public welcome")})
	srv := startServerArgs(t, []string{
		"HOME=" + t.TempDir(),
		"PODIUM_CLIENT_UPGRADE_MESSAGE=Your current version ({version}) is no longer supported. Please update podium to {minimum} or later. More info: https://wiki.acme.com/podium",
		"PODIUM_CLIENT_MIN_VERSIONS=cli=0.9.0,mcp=0.9.0",
	}, "serve", "--standalone", "--layer-path", reg)

	status, body := floorRequest(t, srv.BaseURL, "/v1/search_artifacts?query=x", "name=cli&version=0.8.0", "")
	var env struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal([]byte(body), &env)
	want := "Your current version (0.8.0) is no longer supported. Please update podium to 0.9.0 or later. More info: https://wiki.acme.com/podium"
	if status != http.StatusBadRequest || env.Code != "registry.client_version_unsupported" || env.Message != want {
		t.Errorf("refusal = %d %s", status, body)
	}
	if !strings.Contains(srv.log(), "client floor: refused cli version 0.8.0") {
		t.Errorf("no refusal log line in:\n%s", srv.log())
	}
	if status, _ := floorRequest(t, srv.BaseURL, "/healthz", "name=cli&version=0.8.0", ""); status != http.StatusOK {
		t.Errorf("/healthz = %d, want 200", status)
	}
	if status, _ := floorRequest(t, srv.BaseURL, "/v1/search_artifacts?query=x", "name=sdk&version=0.8.0", ""); status != http.StatusOK {
		t.Errorf("an sdk request = %d, want 200 because the procedure retires cli and mcp only", status)
	}
}

// Spec: §7.2.3, §4.7.10 (Record version changes) — with no operator minimum
// a registry refuses a 0.7.0 podium CLI and SDK under the built-in minimum of
// 0.8.0, because it serves no delivery record version 2, and admits 0.8.0, a
// source tree's 0.0.0-dev SDK, and an SDK that reports no version.
func TestClientFloor_BuiltinMinimumsRefuse070Clients(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"welcome/ARTIFACT.md": agentArtifact("public welcome")})
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir()}, "serve", "--standalone", "--layer-path", reg)
	for client, wantRefused := range map[string]bool{
		"name=cli&version=0.7.0":     true,
		"name=cli&version=v0.7.0":    true,
		"name=sdk&version=0.7.0":     true,
		"name=mcp&version=0.7.0":     true,
		"name=cli&version=0.8.0":     false,
		"name=sdk&version=0.8.0":     false,
		"name=sdk&version=0.0.0-dev": false,
		"name=sdk":                   false,
		"name=my-app&version=0.7.0":  false,
	} {
		status, body := floorRequest(t, srv.BaseURL, "/v1/search_artifacts?query=welcome", client, "")
		refused := status == http.StatusBadRequest && strings.Contains(body, `"registry.client_version_unsupported"`)
		if refused != wantRefused {
			t.Errorf("%s: %d %s, want refused %v", client, status, body, wantRefused)
		}
		if refused && !strings.Contains(body, `"minimum":"0.8.0"`) {
			t.Errorf("%s: refusal %s does not name the minimum 0.8.0", client, body)
		}
	}
}

// Spec: §13.12 — `podium config show --server` prints both client version
// settings with their source, and for a value `podium serve` would refuse it
// marks the row invalid, prints the refusal as a warning, and exits 0.
func TestClientFloor_ConfigShowServer(t *testing.T) {
	t.Parallel()
	absent := filepath.Join(t.TempDir(), "absent.yaml")
	res := runPodium(t, "", []string{
		"HOME=" + t.TempDir(),
		"PODIUM_CONFIG_FILE=" + absent,
		"PODIUM_CLIENT_MIN_VERSIONS=cli=0.8.0,mcp=0.8.0",
		"PODIUM_CLIENT_UPGRADE_MESSAGE=Update",
	}, "config", "show", "--server")
	if res.Exit != 0 {
		t.Fatalf("config show exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	if v, src := settingRow(t, res.Stdout, "client_min_versions"); v != "cli=0.8.0,mcp=0.8.0,sdk=0.8.0" || src != "PODIUM_CLIENT_MIN_VERSIONS" {
		t.Errorf("client_min_versions = (%q, %q)\n%s", v, src, res.Stdout)
	}
	if v, src := settingRow(t, res.Stdout, "client_upgrade_message"); v != "Update" || src != "PODIUM_CLIENT_UPGRADE_MESSAGE" {
		t.Errorf("client_upgrade_message = (%q, %q)\n%s", v, src, res.Stdout)
	}

	bad := runPodium(t, "", []string{
		"HOME=" + t.TempDir(),
		"PODIUM_CONFIG_FILE=" + absent,
		"PODIUM_CLIENT_MIN_VERSIONS=cli=0.8",
	}, "config", "show", "--server")
	if bad.Exit != 0 {
		t.Fatalf("config show exit=%d stderr=%s", bad.Exit, bad.Stderr)
	}
	if !strings.Contains(bad.Stderr, "warning: config.invalid: PODIUM_CLIENT_MIN_VERSIONS") {
		t.Errorf("stderr lacks the warning:\n%s", bad.Stderr)
	}
	if !strings.Contains(bad.Stdout, `"cli=0.8" (invalid)`) {
		t.Errorf("stdout lacks the marked row:\n%s", bad.Stdout)
	}

	// A control character in the variable or in the config-file key is
	// quoted in the row and in the warning, and in the refusal of a start.
	home := t.TempDir()
	cfg := filepath.Join(home, "registry.yaml")
	if err := os.WriteFile(cfg, []byte("registry:\n  client_min_versions:\n    \"\\e[31mx\": \"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, env := range map[string][]string{
		"variable": {"HOME=" + t.TempDir(), "PODIUM_CONFIG_FILE=" + absent, "PODIUM_CLIENT_MIN_VERSIONS=\x1b[31mx=1.0.0,\x1b[31mx=1.0.0"},
		"key":      {"HOME=" + home, "PODIUM_CONFIG_FILE=" + cfg},
	} {
		show := runPodium(t, "", env, "config", "show", "--server")
		if strings.ContainsRune(show.Stdout, 0x1b) || strings.ContainsRune(show.Stderr, 0x1b) {
			t.Errorf("%s: config show wrote a raw ESC:\nstdout: %q\nstderr: %q", name, show.Stdout, show.Stderr)
		}
		if !strings.Contains(show.Stderr, "warning: config.invalid:") {
			t.Errorf("%s: no warning:\n%s", name, show.Stderr)
		}
		serveEnv := []string{"PODIUM_BIND=127.0.0.1:0"}
		for _, kv := range env {
			// The absent file config show reads would refuse the start
			// before the floor setting is read.
			if kv != "PODIUM_CONFIG_FILE="+absent {
				serveEnv = append(serveEnv, kv)
			}
		}
		serve := runPodium(t, "", serveEnv, "serve", "--standalone", "--layer-path", t.TempDir())
		if serve.Exit == 0 || strings.ContainsRune(serve.Stderr, 0x1b) || !strings.Contains(serve.Stderr, "config.invalid") {
			t.Errorf("%s: serve exit=%d stderr=%q, want a refusal with no raw ESC", name, serve.Exit, serve.Stderr)
		}
	}
}

// Spec: §7.2.3 — podium status prints its local lines and the reachability
// of /healthz, which the floor admits, and then, on the refused scope
// preview, the message alone: no scope-preview header is left behind.
func TestClientFloor_StatusLeavesNoDanglingHeader(t *testing.T) {
	t.Parallel()
	srv := floorRegistry(t)
	res := runPodium(t, "", nil, "status", "--registry", srv.BaseURL)
	if res.Exit != 1 || res.Stderr != floorWant()+"\n" {
		t.Errorf("exit=%d stderr=%q, want exit 1 and the message alone", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "reachability:       OK") {
		t.Errorf("stdout lacks the reachability line:\n%s", res.Stdout)
	}
	if strings.Contains(res.Stdout, "scope preview:") {
		t.Errorf("stdout carries the scope preview header of a refused request:\n%s", res.Stdout)
	}
}
