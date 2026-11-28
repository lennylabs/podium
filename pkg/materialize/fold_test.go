package materialize

import "testing"

// Spec: §6.6 (Output ownership) — the folded form keeps a byte that is not
// valid UTF-8 as it is, and an ASCII name with no upper-case letter stays as
// it is.
func TestFoldName_Edges(t *testing.T) {
	t.Parallel()
	if got := FoldName("A\xffB"); got != "a\xffb" {
		t.Errorf("invalid byte = %+q", got)
	}
	if got := FoldName("plain-name_1"); got != "plain-name_1" {
		t.Errorf("stable = %q", got)
	}
	if got := FoldName("ᾀ"); got != FoldName("ᾀ") {
		t.Errorf("combining mark order: %+q != %+q", got, FoldName("ᾀ"))
	}
	if FoldName("") != "" || FoldName(". .") != "" {
		t.Error("empty")
	}
}
