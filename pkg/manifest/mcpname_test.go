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

// Spec: §4.2 (Length of canonical IDs) — an ID is at most 1024 characters,
// counted in Unicode code points, and a byte outside a valid UTF-8 sequence
// counts as one character.
func TestIDTooLong(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		id   string
		long bool
	}{
		"ascii at the limit":         {strings.Repeat("a", 1024), false},
		"ascii over the limit":       {strings.Repeat("a", 1025), true},
		"two-byte at the limit":      {strings.Repeat("é", 1024), false},
		"two-byte over the limit":    {strings.Repeat("é", 1025), true},
		"four-byte at the limit":     {strings.Repeat("😀", 1024), false},
		"invalid bytes at the limit": {strings.Repeat("\xff", 1024), false},
		"invalid bytes over":         {strings.Repeat("\xff", 1025), true},
		"mixed over the limit":       {strings.Repeat("é", 1000) + strings.Repeat("\xff", 25), true},
		"empty":                      {"", false},
	} {
		if got := IDTooLong(c.id); got != c.long {
			t.Errorf("%s: IDTooLong = %v, want %v", name, got, c.long)
		}
	}
}
