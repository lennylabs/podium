package manifest

import (
	"strings"
	"testing"
)

// Spec: §4.1 (MCP server names) — a declared name is 1 to 64 ASCII letters,
// digits, '_', or '-', and only a declared name of an mcp-server is refused.
func TestValidMCPServerName(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"db", "Finance-DB_2", strings.Repeat("a", 64)} {
		if !ValidMCPServerName(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", strings.Repeat("a", 65), `"db"`, "db.env", "a b", "db\n", "café", "a/b", "zz]\n[mcp_servers.db.env]"} {
		if ValidMCPServerName(bad) {
			t.Errorf("%q admitted", bad)
		}
	}
	if !MCPServerNameRefused(&Artifact{Type: TypeMCPServer, Name: "a.b"}) || MCPServerNameRefused(&Artifact{Type: TypeMCPServer}) ||
		MCPServerNameRefused(&Artifact{Type: TypeAgent, Name: "a.b"}) || MCPServerNameRefused(nil) {
		t.Fatal("MCPServerNameRefused misclassifies")
	}
}

// Spec: §4.2 (Control characters in canonical IDs) — C0, DEL, C1, U+2028,
// and U+2029 are refused in an ID; a tab is a C0 control, and other
// characters, such as a space or a backslash, are not.
func TestHasIDControlCharacter(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"a\nb", "a\tb", "a\x00", "a\x7f", "a\u0085", "a\u009f", "a ", "a "} {
		if !HasIDControlCharacter(bad) {
			t.Errorf("%q admitted", bad)
		}
	}
	for _, ok := range []string{"team/a b", `a\b`, "café/ünï", "a b", "x/😀"} {
		if HasIDControlCharacter(ok) {
			t.Errorf("%q refused", ok)
		}
	}
}
