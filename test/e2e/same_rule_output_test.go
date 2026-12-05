package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
)

// writeSameLeafRegistry writes a filesystem registry in which dev/ and ops/
// each hold an agent plain and an mcp-server db with no name, so both IDs
// of each pair write one agent file and one server entry named db.
func writeSameLeafRegistry(t *testing.T) string {
	t.Helper()
	reg := t.TempDir()
	for _, ns := range []string{"dev", "ops"} {
		for rel, body := range map[string]string{
			ns + "/plain/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: plain\n---\n\nPlain agent from " + ns + ".\n",
			ns + "/db/ARTIFACT.md":    "---\ntype: mcp-server\nversion: 1.0.0\ndescription: db\nserver_identifier: npx:@acme/" + ns + "-db\n---\n\nbody\n",
		} {
			p := filepath.Join(reg, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	return reg
}

// Spec: §6.6.1 (Contested units) — through the binary, IDs of one rule
// (no policy) that write one unit are written in ascending byte order:
// ops/* replaces dev/*. The claude-code agent file holds the ops body,
// .mcp.json holds the ops server alone and parses, the codex config.toml
// defines [mcp_servers.db] once and parses, and the run writes one
// materialize.output_conflict warning per unit on standard error and
// exits 0.
func TestSync_SameRuleOutputReplacement(t *testing.T) {
	reg := writeSameLeafRegistry(t)
	ws := t.TempDir()
	cc := filepath.Join(ws, "cc")
	res := runPodium(t, ws, nil, "sync", "--registry", reg, "--target", cc, "--harness", "claude-code")
	if res.Exit != 0 {
		t.Fatalf("sync = %d\n%s", res.Exit, res.Stderr)
	}
	for _, line := range []string{
		"warning: materialize.output_conflict (file): ops/plain replaces the output of dev/plain at .claude/agents/plain.md\n",
		"warning: materialize.output_conflict (entry): ops/db replaces the output of dev/db at mcpServers.db in .mcp.json\n",
	} {
		if !strings.Contains(res.Stderr, line) {
			t.Fatalf("stderr lacks %q:\n%s", line, res.Stderr)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(cc, ".claude/agents/plain.md")); !strings.Contains(string(b), "from ops.") {
		t.Fatalf("plain.md = %s", b)
	}
	b, _ := os.ReadFile(filepath.Join(cc, ".mcp.json"))
	var doc struct {
		MCPServers map[string]struct {
			Args []string `json:"args"`
		} `json:"mcpServers"`
		Index map[string]any `json:"x-podium"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf(".mcp.json does not parse: %v", err)
	}
	if len(doc.MCPServers) != 1 || strings.Join(doc.MCPServers["db"].Args, " ") != "@acme/ops-db" || len(doc.Index) != 1 {
		t.Fatalf(".mcp.json = %s", b)
	}

	cx := filepath.Join(ws, "cx")
	res = runPodium(t, ws, nil, "sync", "--registry", reg, "--target", cx, "--harness", "codex")
	if res.Exit != 0 || !strings.Contains(res.Stderr, "warning: materialize.output_conflict (entry): ops/db replaces the output of dev/db at mcp_servers.db in .codex/config.toml\n") {
		t.Fatalf("codex sync = %d\n%s", res.Exit, res.Stderr)
	}
	tb, _ := os.ReadFile(filepath.Join(cx, ".codex/config.toml"))
	var tdoc struct {
		MCPServers map[string]struct {
			Args []string `toml:"args"`
		} `toml:"mcp_servers"`
	}
	if _, err := toml.Decode(string(tb), &tdoc); err != nil {
		t.Fatalf("config.toml does not parse: %v\n%s", err, tb)
	}
	if len(tdoc.MCPServers) != 1 || strings.Join(tdoc.MCPServers["db"].Args, " ") != "@acme/ops-db" {
		t.Fatalf("config.toml = %s", tb)
	}
}

// Spec: §6.6.1 (Contested units), §6.6.2 (Content, Release) — under a warn
// policy the output record lists the agent file and the db entry under
// ops/* alone, so `podium output release dev/plain` and `dev/db` find no
// unit and exit 1, and the output of ops/* stays.
func TestSync_SameRuleOutputRecordAndRelease(t *testing.T) {
	reg := writeSameLeafRegistry(t)
	ws := t.TempDir()
	target := filepath.Join(ws, "w")
	env := []string{"PODIUM_ATTESTATION_POLICY=warn"}
	res := runPodium(t, ws, env, "sync", "--registry", reg, "--target", target, "--harness", "claude-code")
	if res.Exit != 0 || !strings.Contains(res.Stderr, "ops/plain replaces the output of dev/plain") {
		t.Fatalf("sync = %d\n%s", res.Exit, res.Stderr)
	}
	rec, _ := os.ReadFile(filepath.Join(target, ".podium/outputs.json"))
	if strings.Contains(string(rec), `"dev/`) || !strings.Contains(string(rec), `"ops/plain"`) || !strings.Contains(string(rec), `"ops/db"`) {
		t.Fatalf("outputs.json = %s", rec)
	}
	for _, id := range []string{"dev/plain", "dev/db"} {
		if r := runPodium(t, ws, env, "output", "release", id, "--target", target); r.Exit != 1 {
			t.Fatalf("release %s = %d\n%s", id, r.Exit, r.Stderr)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(target, ".claude/agents/plain.md")); !strings.Contains(string(b), "from ops.") {
		t.Fatalf("plain.md = %s", b)
	}
	if b, _ := os.ReadFile(filepath.Join(target, ".mcp.json")); !strings.Contains(string(b), "@acme/ops-db") {
		t.Fatalf(".mcp.json = %s", b)
	}
}

// Spec: §6.6.1 (Contested units), §6.6.2 (Release) — dev/* under a warn
// rule and ops/* under a none rule contest the agent file and the db entry.
// The stricter mode is warn, so the sync writes as without the rule: ops/*
// replaces dev/*, standard error carries the contest warning and the
// replacement warning, the run exits 0, the output record lists each unit
// under ops/* alone, and `podium output release dev/plain` exits 1 and
// leaves the ops file.
func TestSync_CrossRuleWarnContestReplacement(t *testing.T) {
	h := sh.New(t)
	reg := writeSameLeafRegistry(t)
	ws := t.TempDir()
	target := filepath.Join(ws, "w")
	env := []string{"PODIUM_ATTESTATION_POLICY_FILE=" + consumerPolicyE2E(t, h,
		consumerRuleE2E("warn", sh.DefaultSAN, "dev/**"), consumerRuleE2E("none", sh.DefaultSAN, "ops/**"))}
	res := runPodium(t, ws, env, "sync", "--registry", reg, "--target", target, "--harness", "claude-code")
	if res.Exit != 0 {
		t.Fatalf("sync = %d\n%s", res.Exit, res.Stderr)
	}
	for _, line := range []string{
		"warning: dev/plain: materialize.output_conflict (constraint file)\n",
		"warning: materialize.output_conflict (file): ops/plain replaces the output of dev/plain at .claude/agents/plain.md\n",
		"warning: materialize.output_conflict (entry): ops/db replaces the output of dev/db at mcpServers.db in .mcp.json\n",
	} {
		if !strings.Contains(res.Stderr, line) {
			t.Fatalf("stderr lacks %q:\n%s", line, res.Stderr)
		}
	}
	rec, _ := os.ReadFile(filepath.Join(target, ".podium/outputs.json"))
	if strings.Contains(string(rec), `"dev/`) || !strings.Contains(string(rec), `"ops/plain"`) {
		t.Fatalf("outputs.json = %s", rec)
	}
	if r := runPodium(t, ws, env, "output", "release", "dev/plain", "--target", target); r.Exit != 1 {
		t.Fatalf("release = %d\n%s", r.Exit, r.Stderr)
	}
	if b, _ := os.ReadFile(filepath.Join(target, ".claude/agents/plain.md")); !strings.Contains(string(b), "from ops.") {
		t.Fatalf("plain.md = %s", b)
	}
	if b, _ := os.ReadFile(filepath.Join(target, ".mcp.json")); strings.Contains(string(b), "dev-db") {
		t.Fatalf(".mcp.json = %s", b)
	}
}
