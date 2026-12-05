package testharness

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// longIDSegment is the most characters LongID puts in one segment. Sixty
// four-byte characters fit the 255-byte file name limit of the common file
// systems, so a fixture can hold an ID of any length as nested directories.
const longIDSegment = 60

// LongID returns a canonical ID of exactly n characters, n at least 1, made
// of the one-code-point string c and "/" separators. Each "/" counts as one
// character of the ID, as the §4.2 length rule counts it.
func LongID(c string, n int) string {
	var b strings.Builder
	seg := 0
	for i := range n {
		// A full segment ends here, and so does one a character short of
		// full at the next-to-last position, so the ID never ends in "/".
		if seg == longIDSegment || (seg == longIDSegment-1 && i == n-2) {
			b.WriteByte('/')
			seg = 0
			continue
		}
		b.WriteString(c)
		seg++
	}
	return b.String()
}

// SkipWithoutLongPath creates the directory rel under root and skips the test
// when the platform cannot hold the path. macOS refuses a path longer than
// 1024 bytes, so a fixture whose canonical ID is longer than the §4.2 limit
// cannot exist on its file system, and the test runs on Linux.
func SkipWithoutLongPath(t testing.TB, root, rel string) {
	t.Helper()
	err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(rel)), 0o755)
	if errors.Is(err, syscall.ENAMETOOLONG) {
		t.Skipf("the file system cannot hold a %d-byte path", len(root)+len(rel)+1)
	}
	if err != nil {
		t.Fatalf("mkdir %s: %v", rel, err)
	}
}
