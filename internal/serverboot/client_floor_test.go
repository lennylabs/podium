package serverboot

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/clientfloor"
)

// floorNode parses doc and returns the node of its client_min_versions key,
// the form readYAMLConfig hands resolveClientFloor.
func floorNode(t *testing.T, doc string) yaml.Node {
	t.Helper()
	var out struct {
		ClientMinVersions yaml.Node `yaml:"client_min_versions"`
	}
	if err := yaml.Unmarshal([]byte(doc), &out); err != nil {
		t.Fatalf("parse %q: %v", doc, err)
	}
	return out.ClientMinVersions
}

func floorEnv(kv map[string]string) func(string) string {
	return func(k string) string { return kv[k] }
}

// Spec: §7.2.3, §13.12 — the operator minimums come from
// PODIUM_CLIENT_MIN_VERSIONS when it holds a value, which replaces the
// client_min_versions key whole, and from the key otherwise; the message
// comes from PODIUM_CLIENT_UPGRADE_MESSAGE over client_upgrade_message.
func TestResolveClientFloor_Sources(t *testing.T) {
	t.Parallel()
	builtin := clientfloor.BuiltinMinimums()
	file := floorNode(t, "client_min_versions: {cli: 0.8.0, mcp: 0.9.0}\n")

	c := resolveClientFloor(floorEnv(nil), file, "from the file {version}", builtin)
	if c.err() != nil {
		t.Fatalf("file: %v", c.err())
	}
	if c.policy.Minimum("cli") != "0.8.0" || c.policy.Minimum("mcp") != "0.9.0" || c.policy.Minimum("sdk") != builtin["sdk"] {
		t.Errorf("file minimums = %q %q %q", c.policy.Minimum("cli"), c.policy.Minimum("mcp"), c.policy.Minimum("sdk"))
	}
	if r, ok := c.policy.Check("name=cli&version=0.7.0"); !ok || r.Message != "from the file 0.7.0" {
		t.Errorf("file message: %+v %v", r, ok)
	}

	c = resolveClientFloor(floorEnv(map[string]string{
		clientMinVersionsEnv:    "sdk=1.0.0",
		clientUpgradeMessageEnv: "from the env {minimum}",
	}), file, "from the file", builtin)
	if c.err() != nil {
		t.Fatalf("env: %v", c.err())
	}
	if c.policy.Minimum("cli") != builtin["cli"] || c.policy.Minimum("sdk") != "1.0.0" {
		t.Errorf("the variable did not replace the key: cli=%q sdk=%q", c.policy.Minimum("cli"), c.policy.Minimum("sdk"))
	}
	if r, _ := c.policy.Check("name=sdk&version=0.9.0"); r.Message != "from the env 1.0.0" {
		t.Errorf("env message = %q", r.Message)
	}

	// With no operator minimum, the policy is active exactly when the
	// release carries a built-in minimum, as a release from 0.9.0 on does
	// for cli, mcp, and sdk.
	wantActive := false
	for _, v := range builtin {
		if v != "" {
			wantActive = true
		}
	}
	c = resolveClientFloor(floorEnv(nil), yaml.Node{}, "", builtin)
	if c.err() != nil || c.policy.Active() != wantActive {
		t.Errorf("unset: active=%v, want %v, err=%v", c.policy.Active(), wantActive, c.err())
	}
}

// Spec: §13.12 — each invalid value refuses startup with config.invalid
// naming the variable or the config-file key.
func TestResolveClientFloor_Refusals(t *testing.T) {
	t.Parallel()
	none := clientfloor.BuiltinMinimums()
	envCases := map[string]string{
		"no =":           "cli",
		"empty version":  "cli=",
		"unknown client": "web=1.0.0",
		"listed twice":   "cli=0.8.0,cli=0.9.0",
		"not semver":     "cli=v0.8.0",
	}
	for name, raw := range envCases {
		c := resolveClientFloor(floorEnv(map[string]string{clientMinVersionsEnv: raw}), yaml.Node{}, "", none)
		if c.err() == nil || !strings.HasPrefix(c.err().Error(), "config.invalid: PODIUM_CLIENT_MIN_VERSIONS") {
			t.Errorf("%s (%q): err = %v", name, raw, c.err())
		}
	}
	fileCases := map[string]string{
		"a number":       "client_min_versions: {cli: 1}\n",
		"a sequence":     "client_min_versions: [cli]\n",
		"a scalar":       "client_min_versions: cli=0.8.0\n",
		"nested":         "client_min_versions: {cli: {v: 1}}\n",
		"unknown client": "client_min_versions: {web: 1.0.0}\n",
		"not semver":     "client_min_versions: {cli: '0.8'}\n",
		"empty version":  "client_min_versions: {cli: \"\"}\n",
		"blank version":  "client_min_versions: {cli: \" \"}\n",
		"null version":   "client_min_versions: {cli: }\n",
	}
	for name, doc := range fileCases {
		c := resolveClientFloor(floorEnv(nil), floorNode(t, doc), "", none)
		if c.err() == nil || !strings.HasPrefix(c.err().Error(), "config.invalid: registry.yaml client_min_versions") {
			t.Errorf("%s: err = %v", name, c.err())
		}
	}
	dup := yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
		{Kind: yaml.ScalarNode, Tag: "!!str", Value: "cli"}, {Kind: yaml.ScalarNode, Tag: "!!str", Value: "0.8.0"},
		{Kind: yaml.ScalarNode, Tag: "!!str", Value: "cli"}, {Kind: yaml.ScalarNode, Tag: "!!str", Value: "0.9.0"},
	}}
	if c := resolveClientFloor(floorEnv(nil), dup, "", none); c.err() == nil || !strings.Contains(c.err().Error(), "listed twice") {
		t.Errorf("duplicate key: err = %v", c.err())
	}
	c := resolveClientFloor(floorEnv(map[string]string{clientUpgradeMessageEnv: "bad\x1b[2J"}), yaml.Node{}, "", none)
	if c.err() == nil || !strings.HasPrefix(c.err().Error(), "config.invalid: PODIUM_CLIENT_UPGRADE_MESSAGE") || strings.Contains(c.err().Error(), "[2J") {
		t.Errorf("env message: err = %v", c.err())
	}
	c = resolveClientFloor(floorEnv(nil), yaml.Node{}, strings.Repeat("x", 513), none)
	if c.err() == nil || !strings.HasPrefix(c.err().Error(), "config.invalid: registry.yaml client_upgrade_message") {
		t.Errorf("file message: err = %v", c.err())
	}
}

// Spec: §7.2.3, §13.12 — the registry applies the higher of the built-in and
// the operator minimum, and an operator minimum below the built-in one
// refuses startup with an error that names both values.
func TestResolveClientFloor_BuiltinMinimum(t *testing.T) {
	t.Parallel()
	builtin := map[string]string{"cli": "0.8.0", "mcp": "", "sdk": "0.8.0"}
	c := resolveClientFloor(floorEnv(map[string]string{clientMinVersionsEnv: "cli=0.9.0"}), yaml.Node{}, "", builtin)
	if c.err() != nil {
		t.Fatalf("raise: %v", c.err())
	}
	if c.policy.Minimum("cli") != "0.9.0" || c.policy.Minimum("sdk") != "0.8.0" || c.policy.Minimum("mcp") != "" {
		t.Errorf("effective = %q %q %q", c.policy.Minimum("cli"), c.policy.Minimum("sdk"), c.policy.Minimum("mcp"))
	}
	if _, ok := c.policy.Check("name=sdk&version=0.7.0"); !ok {
		t.Error("the built-in sdk minimum did not apply without an operator value")
	}
	c = resolveClientFloor(floorEnv(map[string]string{clientMinVersionsEnv: "cli=0.7.0"}), yaml.Node{}, "", builtin)
	if c.err() == nil {
		t.Fatal("an operator minimum below the built-in one started")
	}
	for _, want := range []string{"config.invalid: PODIUM_CLIENT_MIN_VERSIONS", "cli", "operator minimum 0.7.0", "built-in minimum 0.8.0"} {
		if !strings.Contains(c.err().Error(), want) {
			t.Errorf("error %q does not name %q", c.err(), want)
		}
	}
	c = resolveClientFloor(floorEnv(nil), floorNode(t, "client_min_versions: {sdk: 0.8.0-rc.1}\n"), "", builtin)
	if c.err() == nil || !strings.HasPrefix(c.err().Error(), "config.invalid: registry.yaml client_min_versions") {
		t.Errorf("file below built-in: err = %v", c.err())
	}
}

// Spec: §13.12 — LoadConfig reads both settings from registry.yaml, with
// ${ENV_VAR} interpolation, and validate refuses an invalid value.
func TestLoadConfig_ClientFloorFromFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "registry.yaml")
	doc := "registry:\n  client_min_versions:\n    cli: ${FLOOR_CLI}\n  client_upgrade_message: \"Update podium ({version} < {minimum}).\"\n"
	if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PODIUM_CONFIG_FILE", path)
	t.Setenv("FLOOR_CLI", "0.8.0")
	t.Setenv(clientMinVersionsEnv, "")
	t.Setenv(clientUpgradeMessageEnv, "  ")
	cfg := LoadConfig()
	if cfg.clientFloor.err() != nil {
		t.Fatalf("clientFloor: %v", cfg.clientFloor.err())
	}
	if r, ok := cfg.clientFloor.policy.Check("name=cli&version=0.7.0"); !ok || r.Message != "Update podium (0.7.0 < 0.8.0)." {
		t.Errorf("refusal = %+v %v", r, ok)
	}
	t.Setenv("FLOOR_CLI", "latest")
	cfg = LoadConfig()
	if err := cfg.validate(); err == nil || !strings.HasPrefix(err.Error(), "config.invalid: registry.yaml client_min_versions") {
		t.Errorf("validate = %v", err)
	}
}

// floorGet sends a GET with an X-Podium-Client value and an optional bearer
// token to the booted registry and returns the status and body.
func floorGet(t *testing.T, url, client, token string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if client != "" {
		req.Header.Set(audit.ClientHeader, client)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body
}

// Spec: §7.2.3, §8.1 — through the booted registry's listener, a covered
// client below the minimum is refused with 400 on every covered route, the
// layer routes the boot mux registers included, and records no audit event;
// an admitted request is served; and the exempt routes answer a refused
// client.
// Matrix: §6.10 (registry.client_version_unsupported)
func TestRun_ClientFloorRefusesAndAdmits(t *testing.T) {
	f := newBootFixture(t)
	t.Setenv(clientMinVersionsEnv, "cli=0.8.0,mcp=0.8.0,sdk=0.8.0")
	t.Setenv(clientUpgradeMessageEnv, "Your current version ({version}) is no longer supported. Please update podium.")
	old := "name=cli&version=0.7.0"
	logs, err := f.bootWith(t, func() {
		base := "http://" + f.addr
		for _, path := range []string{"/v1/search_artifacts?query=alpha", "/v1/load_artifact?id=alpha", "/v1/layers", "/v1/events"} {
			status, body := floorGet(t, base+path, old, "")
			if status != http.StatusBadRequest {
				t.Errorf("%s: status = %d, want 400 (%s)", path, status, body)
				continue
			}
			var env struct {
				Code    string            `json:"code"`
				Message string            `json:"message"`
				Details map[string]string `json:"details"`
			}
			if err := json.Unmarshal(body, &env); err != nil {
				t.Fatalf("%s: decode %s: %v", path, body, err)
			}
			if env.Code != clientfloor.Code || env.Message != "Your current version (0.7.0) is no longer supported. Please update podium." ||
				env.Details["client"] != "cli" || env.Details["version"] != "0.7.0" || env.Details["minimum"] != "0.8.0" {
				t.Errorf("%s: envelope = %+v", path, env)
			}
		}
		for _, h := range []string{"", "name=cli&version=0.8.0", "name=web&version=0.1.0", "name=mcp", "name=sdk&version=0.7.0rc1"} {
			if status, body := floorGet(t, base+"/v1/search_artifacts?query=alpha", h, ""); status != http.StatusOK {
				t.Errorf("header %q: status = %d, want 200 (%s)", h, status, body)
			}
		}
		for _, path := range []string{"/healthz", "/readyz"} {
			if status, _ := floorGet(t, base+path, old, ""); status != http.StatusOK {
				t.Errorf("%s: status = %d, want 200", path, status)
			}
		}
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(logs, "client floor: refused cli version 0.7.0, below the minimum 0.8.0") {
		t.Errorf("no refusal log line in:\n%s", logs)
	}
	audit, _ := os.ReadFile(f.auditPath)
	searched := strings.Count(string(audit), `"artifacts.searched"`)
	if searched != 5 {
		t.Errorf("audit log holds %d artifacts.searched events, want 5, one per admitted search", searched)
	}
	if strings.Contains(string(audit), `"version":"0.7.0"`) {
		t.Errorf("a refused request reached the audit log:\n%s", audit)
	}
}

// Spec: §13.12 — an invalid floor setting refuses the start.
func TestRun_ClientFloorRefusesStart(t *testing.T) {
	f := newBootFixture(t)
	t.Setenv(clientMinVersionsEnv, "cli=0.8")
	_, err := f.boot(t)
	if err == nil || !strings.HasPrefix(err.Error(), "config.invalid: PODIUM_CLIENT_MIN_VERSIONS") {
		t.Fatalf("run = %v, want config.invalid naming PODIUM_CLIENT_MIN_VERSIONS", err)
	}
}

// Spec: §7.2.3, §13.12 — under the 0.8.0 built-in table, which sets the mcp
// minimum to 0.8.0, an operator mcp minimum below 0.8.0, from the variable or
// from registry.yaml, refuses the start with config.invalid naming both
// versions, and an equal one starts.
func TestRun_OperatorMCPMinimumBelowBuiltinRefusesStart(t *testing.T) {
	saved := builtinClientMinimums
	t.Cleanup(func() { builtinClientMinimums = saved })
	builtinClientMinimums = func() map[string]string {
		return map[string]string{"cli": "", "mcp": "0.8.0", "sdk": ""}
	}
	f := newBootFixture(t)
	for _, v := range []string{"mcp=0.7.0", "mcp=0.8.0-rc.1"} {
		t.Setenv(clientMinVersionsEnv, v)
		_, err := f.boot(t)
		if err == nil {
			t.Fatalf("%s started under a built-in mcp minimum of 0.8.0", v)
		}
		for _, want := range []string{"config.invalid: PODIUM_CLIENT_MIN_VERSIONS", "mcp", "operator minimum " + strings.TrimPrefix(v, "mcp="), "built-in minimum 0.8.0"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: error %q does not name %q", v, err, want)
			}
		}
	}
	t.Setenv(clientMinVersionsEnv, "mcp=0.8.0")
	c := LoadConfig()
	if err := c.validate(); err != nil || c.clientFloor.policy.Minimum("mcp") != "0.8.0" {
		t.Errorf("mcp=0.8.0: validate = %v, minimum %q; want a start at 0.8.0", err, c.clientFloor.policy.Minimum("mcp"))
	}
}

// settingRow returns the row config show prints for name.
func floorSettingRow(t *testing.T, c *Config, name string) Setting {
	t.Helper()
	for _, s := range c.Settings() {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("Settings has no %s row", name)
	return Setting{}
}

// Spec: §13.12 — `podium config show --server` prints both client version
// settings with their source, the effective minimums including the built-in
// ones, the default message when none is set, and an invalid value marked
// invalid with its refusal among the warnings; an invalid message is not
// printed.
func TestConfigShow_ClientFloorRows(t *testing.T) {
	cases := []struct {
		name         string
		cfg          clientFloorConfig
		wantMin      Setting
		wantMsg      Setting
		wantWarnings int
		warnContains string
	}{
		{
			name:    "unset",
			cfg:     resolveClientFloor(floorEnv(nil), yaml.Node{}, "", map[string]string{"cli": "", "mcp": "", "sdk": ""}),
			wantMin: Setting{clientMinVersionsKey, "none", "default"},
			wantMsg: Setting{clientUpgradeMessageKey, clientfloor.DefaultMessage, "default"},
		},
		{
			name:    "built-in minimum only",
			cfg:     resolveClientFloor(floorEnv(nil), yaml.Node{}, "", map[string]string{"cli": "", "mcp": "0.8.0", "sdk": ""}),
			wantMin: Setting{clientMinVersionsKey, "mcp=0.8.0", "default"},
			wantMsg: Setting{clientUpgradeMessageKey, clientfloor.DefaultMessage, "default"},
		},
		{
			name: "built-in and variable",
			cfg: resolveClientFloor(floorEnv(map[string]string{clientMinVersionsEnv: "cli=0.9.0", clientUpgradeMessageEnv: "Update {version}"}),
				yaml.Node{}, "", map[string]string{"sdk": "0.8.0"}),
			wantMin: Setting{clientMinVersionsKey, "cli=0.9.0,sdk=0.8.0", clientMinVersionsEnv},
			wantMsg: Setting{clientUpgradeMessageKey, "Update {version}", clientUpgradeMessageEnv},
		},
		{
			name:    "file keys",
			cfg:     resolveClientFloor(floorEnv(nil), floorNode(t, "client_min_versions: {mcp: 0.8.0}\n"), "From the file", clientfloor.BuiltinMinimums()),
			wantMin: Setting{clientMinVersionsKey, "cli=0.8.0,mcp=0.8.0,sdk=0.8.0", "registry.yaml:client_min_versions"},
			wantMsg: Setting{clientUpgradeMessageKey, "From the file", "registry.yaml:client_upgrade_message"},
		},
		{
			name: "invalid variable and message",
			cfg: resolveClientFloor(floorEnv(map[string]string{clientMinVersionsEnv: "cli=0.8", clientUpgradeMessageEnv: "bad\x1b[2J"}),
				yaml.Node{}, "", clientfloor.BuiltinMinimums()),
			wantMin:      Setting{clientMinVersionsKey, `"cli=0.8" (invalid)`, clientMinVersionsEnv},
			wantMsg:      Setting{clientUpgradeMessageKey, "(invalid)", clientUpgradeMessageEnv},
			wantWarnings: 2,
			warnContains: "config.invalid: PODIUM_CLIENT_MIN_VERSIONS",
		},
		{
			name:         "invalid file key",
			cfg:          resolveClientFloor(floorEnv(nil), floorNode(t, "client_min_versions: {cli: \"\"}\n"), "", clientfloor.BuiltinMinimums()),
			wantMin:      Setting{clientMinVersionsKey, `"cli=" (invalid)`, "registry.yaml:client_min_versions"},
			wantMsg:      Setting{clientUpgradeMessageKey, clientfloor.DefaultMessage, "default"},
			wantWarnings: 1,
			warnContains: "config.invalid: registry.yaml client_min_versions",
		},
		{
			name:         "below the built-in minimum",
			cfg:          resolveClientFloor(floorEnv(map[string]string{clientMinVersionsEnv: "cli=0.7.0"}), yaml.Node{}, "", map[string]string{"cli": "0.8.0"}),
			wantMin:      Setting{clientMinVersionsKey, `"cli=0.7.0" (invalid)`, clientMinVersionsEnv},
			wantMsg:      Setting{clientUpgradeMessageKey, clientfloor.DefaultMessage, "default"},
			wantWarnings: 1,
			warnContains: "built-in minimum 0.8.0",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &Config{clientFloor: tc.cfg}
			if got := floorSettingRow(t, c, clientMinVersionsKey); got != tc.wantMin {
				t.Errorf("minimums row = %+v, want %+v", got, tc.wantMin)
			}
			if got := floorSettingRow(t, c, clientUpgradeMessageKey); got != tc.wantMsg {
				t.Errorf("message row = %+v, want %+v", got, tc.wantMsg)
			}
			var floorWarnings []error
			for _, err := range c.SettingErrors() {
				if strings.Contains(err.Error(), "CLIENT_") || strings.Contains(err.Error(), "client_") {
					floorWarnings = append(floorWarnings, err)
				}
			}
			if len(floorWarnings) != tc.wantWarnings {
				t.Errorf("floor warnings = %v, want %d", floorWarnings, tc.wantWarnings)
			}
			if tc.warnContains != "" && (len(floorWarnings) == 0 || !strings.Contains(floorWarnings[0].Error(), tc.warnContains)) {
				t.Errorf("warnings %v do not contain %q", floorWarnings, tc.warnContains)
			}
		})
	}
}

// Spec: §7.2.3, §13.12 — an operator value with a control character, in the
// variable or in the config-file key, reaches neither the config show row
// nor the refusal as a raw control character: both quote it.
func TestClientFloor_ControlCharactersAreQuoted(t *testing.T) {
	t.Parallel()
	esc := "\x1b[31mx"
	cases := map[string]clientFloorConfig{
		"variable, listed twice": resolveClientFloor(floorEnv(map[string]string{clientMinVersionsEnv: esc + "=1.0.0," + esc + "=1.0.0"}), yaml.Node{}, "", clientfloor.BuiltinMinimums()),
		"variable, unknown":      resolveClientFloor(floorEnv(map[string]string{clientMinVersionsEnv: esc + "=1.0.0"}), yaml.Node{}, "", clientfloor.BuiltinMinimums()),
		"variable, no =":         resolveClientFloor(floorEnv(map[string]string{clientMinVersionsEnv: esc}), yaml.Node{}, "", clientfloor.BuiltinMinimums()),
		"key, empty version":     resolveClientFloor(floorEnv(nil), floorNode(t, "client_min_versions: {\"\\e[31mx\": \"\"}\n"), "", clientfloor.BuiltinMinimums()),
		"key, listed twice": resolveClientFloor(floorEnv(nil), yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: esc}, {Kind: yaml.ScalarNode, Tag: "!!str", Value: "1.0.0"},
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: esc}, {Kind: yaml.ScalarNode, Tag: "!!str", Value: "1.0.0"},
		}}, "", clientfloor.BuiltinMinimums()),
		"key, unknown": resolveClientFloor(floorEnv(nil), floorNode(t, "client_min_versions: {\"\\e[31mx\": 1.0.0}\n"), "", clientfloor.BuiltinMinimums()),
	}
	for name, c := range cases {
		if c.err() == nil {
			t.Errorf("%s: no refusal", name)
			continue
		}
		if strings.ContainsRune(c.err().Error(), 0x1b) {
			t.Errorf("%s: the refusal carries a raw ESC: %q", name, c.err().Error())
		}
		row := (&Config{clientFloor: c}).Settings()
		for _, s := range row {
			if strings.ContainsRune(s.Value, 0x1b) {
				t.Errorf("%s: the %s row carries a raw ESC: %q", name, s.Name, s.Value)
			}
		}
	}
}
