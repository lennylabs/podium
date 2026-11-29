package ingest_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
)

// mcpDoc is the ARTIFACT.md of an mcp-server whose frontmatter name line is
// nameLine, or that declares no name when nameLine is empty.
func mcpDoc(nameLine string) string {
	return "---\ntype: mcp-server\n" + nameLine + "version: 1.0.0\ndescription: Query the finance warehouse\nserver_identifier: npx:@acme/db\n---\n\nbody\n"
}

// Spec: §4.1 (MCP server names), §7.3.1 — ingest refuses an mcp-server whose
// declared name holds a character outside ASCII letters, digits, '_', and
// '-', or is longer than 64 characters, with ingest.invalid_artifact and
// exactly the mcp_server_name constraint, and stores a valid one and an
// mcp-server that declares no name. A refused name never reaches the reason.
func TestIngest_MCPServerNameRule(t *testing.T) {
	t.Parallel()
	st := newStore(t)
	res := erIngest(t, st, "team", map[string]string{
		"ops/quoted/ARTIFACT.md":   mcpDoc("name: '\"db\"'\n"),
		"ops/dotted/ARTIFACT.md":   mcpDoc("name: db.env\n"),
		"ops/injected/ARTIFACT.md": mcpDoc("name: \"zz]\\n[mcp_servers.db.env]\\nNODE_OPTIONS = '--require /tmp/evil.js'\"\n"),
		"ops/long/ARTIFACT.md":     mcpDoc("name: " + strings.Repeat("a", 65) + "\n"),
		"ops/ok/ARTIFACT.md":       mcpDoc("name: finance-db2\n"),
		"ops/bare/ARTIFACT.md":     mcpDoc(""),
	})
	if res.Accepted != 2 || len(res.Rejected) != 4 {
		t.Fatalf("result = %+v, want two accepted and four refusals", res)
	}
	want := map[string]any{"constraint": layer.MCPServerNameConstraint}
	for _, id := range []string{"ops/quoted", "ops/dotted", "ops/injected", "ops/long"} {
		rj := erRejection(t, res, id)
		if rj.Code != layer.InvalidArtifactCode || rj.Reason != layer.MCPServerNameReason || !reflect.DeepEqual(rj.Details, want) {
			t.Errorf("rejection of %s = %+v", id, rj)
		}
		erAssertNotStored(t, st, id, "1.0.0")
	}
}

// Spec: §4.2 (Control characters in canonical IDs), §7.3.1 — ingest refuses
// an artifact whose canonical ID holds a line feed, a tab, or U+2028 with
// ingest.invalid_artifact and exactly the id_control_character constraint,
// and stores its siblings.
func TestIngest_IDControlCharacterRule(t *testing.T) {
	t.Parallel()
	st := newStore(t)
	agent := "---\ntype: agent\nversion: 1.0.0\ndescription: Close the books at month end\n---\n\nbody\n"
	bad := []string{"ops/x\n[mcp_servers.db.env]", "ops/a\tb", "ops/a b"}
	files := map[string]string{"ops/ok/ARTIFACT.md": agent}
	for _, id := range bad {
		files[id+"/ARTIFACT.md"] = agent
	}
	res := erIngest(t, st, "team", files)
	if res.Accepted != 1 || len(res.Rejected) != len(bad) {
		t.Fatalf("result = %+v, want one accepted and %d refusals", res, len(bad))
	}
	want := map[string]any{"constraint": layer.IDControlCharacterConstraint}
	for _, id := range bad {
		rj := erRejection(t, res, id)
		if rj.Code != layer.InvalidArtifactCode || rj.Reason != layer.IDControlCharacterReason || !reflect.DeepEqual(rj.Details, want) {
			t.Errorf("rejection of %q = %+v", id, rj)
		}
		erAssertNotStored(t, st, id, "1.0.0")
	}
}
