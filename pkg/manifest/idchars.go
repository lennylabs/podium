package manifest

import (
	"strings"
	"unicode/utf8"
)

// IsIDControlCharacter reports whether r is a character the §4.2
// control-character rule refuses in a canonical ID: a C0 control, DEL, a C1
// control, U+2028, or U+2029.
//
// Spec: §4.2 (Control characters in canonical IDs)
func IsIDControlCharacter(r rune) bool {
	return r < 0x20 || (r >= 0x7f && r <= 0x9f) || r == 0x2028 || r == 0x2029
}

// HasIDControlCharacter reports whether the canonical ID id holds a
// character the §4.2 control-character rule refuses. A consumer writes the ID
// into the marker comments of shared files, where a line break would end the
// comment line and add the rest of the ID to the file.
//
// Spec: §4.2 (Control characters in canonical IDs)
func HasIDControlCharacter(id string) bool {
	return strings.ContainsFunc(id, IsIDControlCharacter)
}

// MaxIDLength is the §4.2 limit on the length of a canonical ID, in
// characters. It bounds the size of a request that names IDs, so a request
// body at the default PODIUM_REQUEST_MAX_BODY_BYTES holds a full §7.6.2 batch
// of IDs that meet it.
//
// Spec: §4.2 (Length of canonical IDs)
const MaxIDLength = 1024

// IDTooLong reports whether the canonical ID id is longer than MaxIDLength
// characters. The length counts the Unicode code points of the ID's UTF-8
// text, and utf8.RuneCountInString counts a byte that is not part of a valid
// UTF-8 sequence as one character, as the rule does.
//
// Spec: §4.2 (Length of canonical IDs)
func IDTooLong(id string) bool {
	return utf8.RuneCountInString(id) > MaxIDLength
}
