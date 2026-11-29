package manifest

import "strings"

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
