package cmdharness

import (
	"errors"
	"fmt"
	"strings"
)

// shellSafe holds the characters a POSIX shell gives no meaning in a word,
// as ghactions.ShellQuote leaves them unquoted.
const shellSafe = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789@%+=:,./_-"

// ShellWords splits a command line a command printed for the operator to
// paste into the words a POSIX shell reads from it, so a test can run what
// the operator would run. It reads the quoting ghactions.ShellQuote writes:
// words of shell-safe characters, single-quoted text, a backslash before a
// character outside quotes, which ShellQuote writes between two quoted runs
// to express an embedded single quote, and a backslash before a line feed,
// which continues the line. Any other unquoted character a shell gives a
// meaning, such as $, ", `, ;, or <, is an error, as is an unquoted "=" that
// begins a word, which zsh expands to a command path. A printed value that a
// paste would expand therefore fails the test rather than splitting
// silently.
func ShellWords(s string) ([]string, error) {
	var words []string
	var cur strings.Builder
	inWord, quoted := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quoted && c == '\'':
			quoted = false
		case quoted:
			cur.WriteByte(c)
		case c == '\'':
			quoted, inWord = true, true
		case c == '\\':
			if i+1 == len(s) {
				return nil, errors.New("shell words: trailing backslash")
			}
			i++
			if s[i] != '\n' {
				cur.WriteByte(s[i])
				inWord = true
			}
		case c == ' ' || c == '\t' || c == '\n':
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		case c == '=' && !inWord:
			// zsh expands an unquoted word that begins with "=" to the path
			// of the command it names.
			return nil, fmt.Errorf("shell words: unquoted '=' that begins a word at byte %d", i)
		case strings.IndexByte(shellSafe, c) >= 0:
			cur.WriteByte(c)
			inWord = true
		default:
			return nil, fmt.Errorf("shell words: unquoted %q at byte %d", c, i)
		}
	}
	if quoted {
		return nil, errors.New("shell words: unterminated single quote")
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words, nil
}
