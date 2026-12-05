package main

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/lennylabs/podium/pkg/manifest"
)

// escapeIDControl renders an artifact ID or a reason for a terminal line. A
// string that holds a character of the §4.2 control-character set is written
// as a quoted string in which each such character is an escape sequence, so a
// line feed in a refused ID cannot split the line and an escape sequence
// cannot reach the operator's terminal. Inside the quotes a backslash and a
// double quote are escaped too, so the quoted form reads back to exactly one
// string: without that, a literal backslash followed by n would read as an
// escaped line feed. Every other character is written as itself, and a string
// that holds no such control character is returned unchanged, backslashes and
// quotes included, so the line for an ordinary ID stays as it was.
//
// Spec: §4.2 (Refused IDs in command output)
func escapeIDControl(s string) string {
	if !manifest.HasIDControlCharacter(s) {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		// A byte that is not valid UTF-8 decodes as RuneError with size 1;
		// it is no character of the set, so it is copied as it stands.
		if r == utf8.RuneError && size == 1 {
			b.WriteByte(s[i])
			i++
			continue
		}
		switch {
		case manifest.IsIDControlCharacter(r):
			b.WriteString(controlEscape(r))
		case r == '\\' || r == '"':
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	b.WriteByte('"')
	return b.String()
}

// controlEscape is the escape sequence of one character of the §4.2 set: the
// short form for the C0 controls that have one, \xNN for the rest of C0 and
// for DEL, and \uNNNN for the C1 controls, U+2028, and U+2029.
func controlEscape(r rune) string {
	switch r {
	case '\a':
		return `\a`
	case '\b':
		return `\b`
	case '\t':
		return `\t`
	case '\n':
		return `\n`
	case '\v':
		return `\v`
	case '\f':
		return `\f`
	case '\r':
		return `\r`
	}
	if r < 0x80 {
		return fmt.Sprintf(`\x%02x`, r)
	}
	return fmt.Sprintf(`\u%04x`, r)
}
