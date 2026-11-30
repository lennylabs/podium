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
	for in, want := range map[string]string{
		"--repo $(id)":      "unquoted '$'",
		"--x <placeholder>": "unquoted '<'",
		"'open":             "unterminated single quote",
		"--x \\":            "trailing backslash",
	} {
		if _, err := ShellWords(in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ShellWords(%q) = %v, want an error naming %s", in, err, want)
		}
	}
}
