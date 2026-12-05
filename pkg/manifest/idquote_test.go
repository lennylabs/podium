package manifest

import (
	"strconv"
	"strings"
	"testing"
)

// Spec: §4.2 (Artifact IDs in command output) — a string that holds a
// character of the categories Cc, Cf, Zl, or Zp, holds a byte that is not
// valid UTF-8, or begins with a double quote is written as a Go double-quoted
// string literal, and every other string, including one with a backslash, an
// inner quote, or printable non-ASCII text, is written as itself.
func TestQuoteForLine(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"ops/hello", "ops/hello"},
		{`ops/"q"\b`, `ops/"q"\b`},
		{`ops/back\slash`, `ops/back\slash`},
		{"ops/caf\u00e9", "ops/caf\u00e9"},
		{"ops/\u6587\u6863/\u30ac\u30a4\u30c9", "ops/\u6587\u6863/\u30ac\u30a4\u30c9"},
		{"ops/bad\nname", `"ops/bad\nname"`},
		{"ops/\x1b[31mred", `"ops/\x1b[31mred"`},
		{"a\a\b\t\v\f\r\x00\x7f", `"a\a\b\t\v\f\r\x00\x7f"`},
		{"c1\u0085\u009b", `"c1\u0085\u009b"`},
		{"sep\u2028\u2029", `"sep\u2028\u2029"`},
		// An invalid byte quotes the string and is written as \xHH, a lone
		// 0x9b (8-bit CSI) included.
		{"ops/\x9b31mred", `"ops/\x9b31mred"`},
		{"ops/\xff", `"ops/\xff"`},
		// A Cf bidirectional control quotes the string.
		{"ops/abc\u202edef", `"ops/abc\u202edef"`},
		{"ops/back\\n\nname", `"ops/back\\n\nname"`},
		{"say \"hi\"\t", `"say \"hi\"\t"`},
		// A string that begins with a quote is quoted although it holds no
		// control character, so it cannot read as another ID's quoted form.
		{`"ops/bad\nname"`, `"\"ops/bad\\nname\""`},
		// Inside the quotes a non-ASCII space is not printable and is escaped.
		{"ops/a\u00a0b\n", `"ops/a\u00a0b\n"`},
	} {
		if got := QuoteForLine(tc.in); got != tc.want {
			t.Errorf("QuoteForLine(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if got := QuoteForLine(tc.in); strings.HasPrefix(got, `"`) {
			if back, err := strconv.Unquote(got); err != nil || back != tc.in {
				t.Errorf("Unquote(%q) = %q, %v; want %q", got, back, err, tc.in)
			}
		}
	}
	if QuoteForLine("ops/bad\nname") == QuoteForLine(`"ops/bad\nname"`) {
		t.Error("an ID with a line feed and an ID that is literally its quoted form print the same text")
	}
}
