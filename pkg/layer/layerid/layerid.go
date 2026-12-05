// Package layerid holds the §4.6 layer ID rule: the characters a layer ID may
// hold, the reserved ID, and the derivation of an ID from a directory name.
//
// It imports nothing from the module, so pkg/version (the §4.2 reference
// parser), pkg/layer, the registry, and the consumers share one predicate
// without an import cycle.
package layerid

import (
	"errors"
	"strconv"
	"strings"
)

// MaxLen is the longest layer ID, the bound the §4.1 MCP server name rule
// also uses.
const MaxLen = 64

// Reserved is the layer ID the MCP server uses to name the workspace local
// overlay (§6.4), so no registry-side layer may take it.
const Reserved = "overlay"

// Rule is the human-readable statement of the rule that refusal messages
// carry. It holds no part of the refused ID.
const Rule = "a layer ID is 1 to 64 characters, each a lowercase ASCII letter, an ASCII digit, '-', '_', or '.', begins and ends with a letter or a digit, and is not \"overlay\""

// ErrInvalid reports an ID that breaks the layer ID rule.
var ErrInvalid = errors.New("invalid layer ID: " + Rule)

// ErrUnderivable reports a directory name whose derived ID is empty or the
// reserved ID.
var ErrUnderivable = errors.New("directory name derives no usable layer ID")

func isEnd(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
}

func isChar(c byte) bool {
	return isEnd(c) || c == '-' || c == '_' || c == '.'
}

// ValidChars reports whether id meets the character rule of §4.6: 1 to 64
// characters, each a lowercase ASCII letter, an ASCII digit, '-', '_', or
// '.', with a letter or a digit first and last. It does not check the
// reserved ID.
//
// Spec: §4.6 (Layer IDs)
func ValidChars(id string) bool {
	if id == "" || len(id) > MaxLen {
		return false
	}
	if !isEnd(id[0]) || !isEnd(id[len(id)-1]) {
		return false
	}
	for i := 0; i < len(id); i++ {
		if !isChar(id[i]) {
			return false
		}
	}
	return true
}

// Valid reports whether id meets the §4.6 layer ID rule: the character rule
// and not the reserved ID.
//
// Spec: §4.6 (Layer IDs)
func Valid(id string) bool {
	return ValidChars(id) && id != Reserved
}

// Check returns ErrInvalid when id breaks the layer ID rule.
func Check(id string) error {
	if !Valid(id) {
		return ErrInvalid
	}
	return nil
}

// Derive returns the §4.6 derived ID of a directory name: ASCII uppercase is
// folded to lowercase, each maximal run of bytes outside the admitted
// characters becomes one '-', the ends that are not letters or digits are
// trimmed, and the result is cut to 64 characters and trimmed again. It
// returns ErrUnderivable when the result is empty or the reserved ID.
//
// The derivation works on bytes: every admitted character is ASCII, so a
// multi-byte UTF-8 sequence, or a byte that is not valid UTF-8, is part of a
// run that becomes '-'.
//
// Spec: §4.6 (Layer IDs)
func Derive(name string) (string, error) {
	var b strings.Builder
	inRun := false
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if isChar(c) {
			b.WriteByte(c)
			inRun = false
			continue
		}
		if !inRun {
			b.WriteByte('-')
			inRun = true
		}
	}
	id := trimEnds(b.String())
	if len(id) > MaxLen {
		id = trimEnds(id[:MaxLen])
	}
	if id == "" || id == Reserved {
		return "", ErrUnderivable
	}
	return id, nil
}

func trimEnds(s string) string {
	start, end := 0, len(s)
	for start < end && !isEnd(s[start]) {
		start++
	}
	for end > start && !isEnd(s[end-1]) {
		end--
	}
	return s[start:end]
}

// Quote writes id for a log line: a double-quoted Go string literal in which
// every control character, every non-ASCII character, and every byte that is
// not valid UTF-8 is escaped, so an ID an earlier release stored cannot end or
// forge a line or reorder it with a bidirectional override.
func Quote(id string) string {
	return strconv.QuoteToASCII(id)
}
