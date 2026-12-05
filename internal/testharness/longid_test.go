package testharness

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// LongID returns an ID of exactly the requested number of characters, with no
// empty segment and no segment longer than longIDSegment characters.
func TestLongID(t *testing.T) {
	t.Parallel()
	for _, c := range []string{"a", "é", "😀"} {
		for _, n := range []int{1, 60, 61, 62, 1024, 1025} {
			id := LongID(c, n)
			if got := utf8.RuneCountInString(id); got != n {
				t.Errorf("LongID(%q, %d) has %d characters", c, n, got)
			}
			for _, seg := range strings.Split(id, "/") {
				if k := utf8.RuneCountInString(seg); k == 0 || k > longIDSegment {
					t.Errorf("LongID(%q, %d) has a segment of %d characters", c, n, k)
				}
			}
		}
	}
}

// SkipWithoutLongPath creates a path the platform can hold and leaves the test
// running.
func TestSkipWithoutLongPath_ShortPath(t *testing.T) {
	t.Parallel()
	SkipWithoutLongPath(t, t.TempDir(), "a/b")
}
