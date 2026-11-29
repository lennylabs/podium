package vectors_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/lennylabs/podium/pkg/materialize"
)

// foldFile is the layout of fold.json, which tools/foldgen writes from the
// data of the pinned Unicode version. The Python and TypeScript SDKs check
// their folded form against the same file.
type foldFile struct {
	Description    string      `json:"description"`
	UnicodeVersion string      `json:"unicode_version"`
	Cases          [][2]string `json:"cases"`
}

// Spec: §6.6 (Output ownership) — the folded form of the Go consumers
// matches the vector file for every case: each single code point whose
// folded form differs from it, the paths of the spec examples, and strings
// of combining marks, Hangul jamo, and case-folded letters, under the
// pinned Unicode version.
func TestFoldVectors(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("fold.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f foldFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if f.UnicodeVersion != materialize.FoldUnicodeVersion || len(f.Cases) < 6000 {
		t.Fatalf("fold.json: version %s with %d cases, want %s", f.UnicodeVersion, len(f.Cases), materialize.FoldUnicodeVersion)
	}
	failed := 0
	for _, c := range f.Cases {
		if got := materialize.FoldPath(c[0]); got != c[1] {
			failed++
			if failed <= 20 {
				t.Errorf("FoldPath(%+q) = %+q, want %+q", c[0], got, c[1])
			}
		}
	}
	if failed > 0 {
		t.Fatalf("%d of %d cases differ", failed, len(f.Cases))
	}
}
