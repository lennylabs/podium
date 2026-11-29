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

// Spec: §6.6.1 (Folded form) — review round 1 of #272 (M1): the fold is
// idempotent for every code point, which a table that swapped case pairs,
// as the Cherokee letters were swapped, is not; the capital and the small
// Cherokee letter fold to one value; and U+0130 and U+0131 fold to i.
func TestFoldName_IdempotentAndCherokee(t *testing.T) {
	t.Parallel()
	bad := 0
	for r := rune(0); r <= 0x10FFFF; r++ {
		if (r >= 0xD800 && r <= 0xDFFF) || r == '/' {
			continue
		}
		if x := FoldName(string(r)); FoldName(x) != x {
			bad++
			if bad <= 5 {
				t.Errorf("U+%04X folds to %+q and then to %+q", r, x, FoldName(x))
			}
		}
	}
	for _, pair := range [][2]string{{"Ꭰpay", "ꭰpay"}, {"Ᏸ", "ᏸ"}, {"İ", "i"}, {"ı", "I"}} {
		if FoldName(pair[0]) != FoldName(pair[1]) {
			t.Errorf("%+q and %+q fold apart: %+q, %+q", pair[0], pair[1], FoldName(pair[0]), FoldName(pair[1]))
		}
	}
}

// Spec: §6.6.1 (Folded form) — review round 2 of #272: U+0130 and its
// canonical equivalents I+U+0307 and i+U+0307 fold to one value, i, which
// APFS treats as one name; a U+0307 that another mark of its class blocks
// from the i stays.
func TestFoldName_DottedCapitalIDecomposed(t *testing.T) {
	t.Parallel()
	for _, n := range []string{"aİb", "aİb", "ai̇b", "aIb", "aıb"} {
		if got := FoldName(n); got != "aib" {
			t.Errorf("FoldName(%+q) = %+q, want \"aib\"", n, got)
		}
	}
	if got := FoldName("í̇"); got != "í̇" {
		t.Errorf("a blocked dot = %+q", got)
	}
	if got := FoldName("ị̇"); got != FoldName("Ị̇") || got != "ị" {
		t.Errorf("a dot after a mark below = %+q", got)
	}
	// After_I: U+0327 is class 202, so the dot after it is dropped; a dot
	// after another base stays.
	if got := FoldName("İ̧"); got != "i̧" {
		t.Errorf("I U+0327 U+0307 = %+q", got)
	}
	// A dropped dot does not block the next one; a U+0301 does.
	for _, n := range []string{"i̇̇", "i̇̇̇", "İ̇", "İ̇"} {
		if got := FoldName(n); got != "i" {
			t.Errorf("FoldName(%+q) = %+q, want \"i\"", n, got)
		}
	}
	if got := FoldName("i̇́̇"); got != "í̇" {
		t.Errorf("a U+0301 between two dots = %+q", got)
	}
	if got := FoldName("ȧ"); got != "ȧ" {
		t.Errorf("a U+0307 = %+q", got)
	}
}
