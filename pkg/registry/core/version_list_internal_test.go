package core

import (
	"testing"

	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §7.3.6 (Version list), §7.2 (Deprecation members), §13.4 — a row
// whose bytes resolve is marked as its bytes state, and a row whose bytes do
// not resolve, which a load serves with its stored values, is marked as its
// stored flag states.
func TestServedDeprecated(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		rec  store.ManifestRecord
		want bool
	}{
		{"bytes deprecate, column does not", store.ManifestRecord{Type: "rule", Frontmatter: []byte("---\ntype: rule\ndescription: d\ndeprecated: true\n---\nbody\n")}, true},
		{"column deprecates, bytes do not", store.ManifestRecord{Type: "rule", Deprecated: true, Frontmatter: []byte("---\ntype: rule\ndescription: d\n---\nbody\n")}, false},
		{"bytes do not resolve, column deprecates", store.ManifestRecord{Type: "rule", Deprecated: true}, true},
		{"bytes do not resolve, column does not", store.ManifestRecord{Type: "rule"}, false},
	}
	for _, c := range cases {
		if got := servedDeprecated(c.rec); got != c.want {
			t.Errorf("%s: servedDeprecated = %v, want %v", c.name, got, c.want)
		}
	}
}
