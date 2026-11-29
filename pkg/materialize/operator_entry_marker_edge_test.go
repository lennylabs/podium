package materialize

import (
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/adapter"
)

// Spec: §6.7 — a Codex mcp-server table refuses to merge into an entry the
// operator defined in any TOML form (inline table, dotted key, subtable,
// quoted key) and merges beside an operator server of another name.
func TestCodexOperatorEntry_EveryTOMLForm(t *testing.T) {
	blk := adapter.File{Path: ".codex/config.toml", Op: adapter.OpInject, Key: "t/github", Content: []byte("[mcp_servers.github]\ncommand = \"npx\"\n")}
	for name, base := range map[string]string{
		"inline":    "mcp_servers = { github = { command = \"gh\", env = { T = \"s\" } } }\n",
		"dotted":    "mcp_servers.github.env.T = \"s\"\n",
		"subtable":  "[mcp_servers.github.env]\nT = \"s\"\n",
		"quotedkey": "[mcp_servers.\"github\"]\ncommand = \"gh\"\n",
		"other":     "[mcp_servers.gitlab]\ncommand = \"gl\"\n",
	} {
		_, err := applyOp([]byte(base), blk)
		if wantErr := name != "other"; (err != nil) != wantErr {
			t.Errorf("%s: err = %v, want error %v", name, err, wantErr)
		}
	}
}

// Spec: §6.7 — marker-looking lines in a block body, already escaped,
// indented, carrying trailing whitespace, in the quoted form, or naming
// another ID, are written escaped, so repeated syncs and a final strip leave
// no residue.
func TestInjectBlock_EscapedMarkerForms(t *testing.T) {
	cs := commentStyleFor("AGENTS.md")
	body := "a\n<!-- podium\\:end:team/rule -->\n  <!-- podium:end:team/rule -->\t\r\n<!-- podium:end-q:\"team/rule\" -->\n<!-- podium:begin:other -->\nz\n"
	file := []byte("# Op\n")
	for i := 0; i < 3; i++ {
		file = stripPodiumBlocks(file, cs, nil)
		file = injectBlock(file, "team/rule", []byte(body), cs)
	}
	final := string(stripPodiumBlocks(file, cs, nil))
	if final != "# Op\n" {
		t.Errorf("residue:\n%q\nfile:\n%s", final, file)
	}
}

// Spec: §6.7 — an entry Podium wrote earlier, whether kept with its index or
// tagged in the 0.7.0 form, is not taken for an operator entry.
func TestMergeJSON_PriorPodiumEntryIsNotOperator(t *testing.T) {
	prior := []byte(`{"mcpServers":{"gh":{"command":"a"}},"x-podium":{"t/gh":["mcpServers","gh"]}}`)
	frag := []byte(`{"mcpServers":{"gh":{"command":"b"}},"x-podium":{"t/gh":["mcpServers","gh"]}}`)
	base := stripPodiumOwnedBytes(prior, func(id string) bool { return id == "t/gh" })
	if _, err := mergeJSON(base, frag); err != nil {
		t.Errorf("kept entry with its index treated as operator: %v", err)
	}
	base = stripPodiumOwnedBytes(prior, nil)
	out, err := mergeJSON(base, frag)
	if err != nil || !strings.Contains(string(out), `"b"`) {
		t.Errorf("prior podium entry treated as operator: %v", err)
	}
	// 0.7.0 legacy in-entry tag
	legacy := []byte(`{"mcpServers":{"gh":{"command":"a","x-podium-id":"t/gh"}}}`)
	if _, err := mergeJSON(stripPodiumOwnedBytes(legacy, nil), frag); err != nil {
		t.Errorf("0.7.0 tagged entry treated as operator: %v", err)
	}
}
