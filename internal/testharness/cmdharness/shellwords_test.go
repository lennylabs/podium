package cmdharness

import (
	"reflect"
	"strings"
	"testing"
)

func TestShellWords(t *testing.T) {
	t.Parallel()
	got, err := ShellWords("--ref podium/signed \\\n    --trust-signer 'a=it'\\''s $(id)' ''\t-x\n")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"--ref", "podium/signed", "--trust-signer", "a=it's $(id)", "", "-x"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ShellWords = %q, want %q", got, want)
	}
	// An "=" inside a word, and a quoted one that begins a word, are text in
	// every shell, zsh included.
	if got, err := ShellWords("a=b '=ls'"); err != nil || !reflect.DeepEqual(got, []string{"a=b", "=ls"}) {
		t.Errorf("ShellWords with an inner or quoted = = %q, %v", got, err)
	}
	// The last word ends the input as well as at white space.
	if got, err := ShellWords("a 'b c'"); err != nil || !reflect.DeepEqual(got, []string{"a", "b c"}) {
		t.Errorf("ShellWords without trailing white space = %q, %v", got, err)
	}
	for in, want := range map[string]string{
		"--repo $(id)":      "unquoted '$'",
		"--x <placeholder>": "unquoted '<'",
		"'open":             "unterminated single quote",
		"--x \\":            "trailing backslash",
		"--ref =ls":         "unquoted '=' that begins a word",
	} {
		if _, err := ShellWords(in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ShellWords(%q) = %v, want an error naming %s", in, err, want)
		}
	}
}
