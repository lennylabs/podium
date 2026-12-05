package manifest

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// QuoteForLine renders an artifact ID, or a reason or message that a command
// writes beside one, for one line of command output. A string that holds a
// character of the Unicode categories Cc, Cf, Zl, or Zp, holds a byte that is
// not valid UTF-8, or begins with a double quote is written as a Go
// double-quoted string literal; every other string is returned unchanged, so
// the line for an ordinary ID stays as it was.
//
// The literal escapes a backslash, a double quote, every invalid byte, and
// every character that is not printable, and writes each printable
// character, non-ASCII letters included, as itself. A line feed therefore
// cannot split the line, an escape sequence or a bidirectional control cannot
// reach the terminal, and the quoted form reads back to exactly one byte
// string. The leading-quote trigger is what keeps an ID that is literally
// `"ops/bad\nname"` from printing the same line as the ID with a line feed.
//
// It lives beside the §4.2 ID character rules because both the CLI and the
// sync library, which builds the CLI's warning and lock lines, write IDs
// under it. A string that §4.7.11 Reported strings governs, such as one taken
// from a bundle, follows attest.ReportString instead.
//
// Spec: §4.2 (Artifact IDs in command output)
func QuoteForLine(s string) string {
	if !needsLineQuote(s) {
		return s
	}
	return strconv.Quote(s)
}

// needsLineQuote reports whether s must be quoted under §4.2.
func needsLineQuote(s string) bool {
	return strings.HasPrefix(s, `"`) || !utf8.ValidString(s) || strings.ContainsFunc(s, isLineUnsafe)
}

// isLineUnsafe reports whether r is of the Unicode category Cc, Cf, Zl, or Zp.
func isLineUnsafe(r rune) bool {
	return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp)
}
