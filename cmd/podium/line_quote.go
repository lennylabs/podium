package main

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lennylabs/podium/pkg/lint"
)

// quoteForLine renders an artifact ID or a reason for one line of command
// output. A string that holds a character of the Unicode categories Cc, Cf,
// Zl, or Zp, holds a byte that is not valid UTF-8, or begins with a double
// quote is written as a Go double-quoted string literal; every other string
// is returned unchanged, so the line for an ordinary ID stays as it was.
//
// The literal escapes a backslash, a double quote, every invalid byte, and
// every character that is not printable, and writes each printable
// character, non-ASCII letters included, as itself. A line feed therefore
// cannot split the line, an escape sequence or a bidirectional control cannot
// reach the terminal, and the quoted form reads back to exactly one byte
// string. The leading-quote trigger is what keeps an ID that is literally
// `"ops/bad\nname"` from printing the same line as the ID with a line feed.
//
// The other line helpers of this package follow other rules: oneLine writes
// the attest commands' messages under their own escape, and escapeLine writes
// layer IDs under §4.7.11 Reported strings, so the served-from line of a sync
// quotes its artifact ID here and its layer IDs there.
//
// Spec: §4.2 (Artifact IDs in command output)
func quoteForLine(s string) string {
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

// diagnosticLine is the text line of one lint diagnostic,
// `[<severity>] <artifact-id>: <message> (<rule-code>)`, with the ID and the
// message quoted under §4.2: an accepted ID can hold a format character such
// as U+202E, and a message can quote a segment of it or name other IDs.
// podium lint and podium overlap, which prints in the lint format, share it.
//
// Spec: §4.2 (Artifact IDs in command output), §7.3.1 (`podium lint` output)
func diagnosticLine(d lint.Diagnostic) string {
	if d.ArtifactID != "" {
		return fmt.Sprintf("[%s] %s: %s (%s)", d.Severity, quoteForLine(d.ArtifactID), quoteForLine(d.Message), d.Code)
	}
	return fmt.Sprintf("[%s] %s (%s)", d.Severity, quoteForLine(d.Message), d.Code)
}
