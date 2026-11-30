package manifest

import (
	"errors"
	"strings"
	"testing"
)

// hookContextBase is the frontmatter every case extends: it parses for the
// typed fields of ARTIFACT.md.
const hookContextBase = "type: agent\nversion: 1.0.0\ndescription: d\n"

// Spec: §4.1 (Unparseable manifests), §6.6 — frontmatter whose typed fields
// parse can still fail to decode as the YAML data a MaterializationHook
// receives, under a key no field defines. HookContext refuses each such case
// with ErrInvalidYAML, including a collection key beside a merge key, which
// it refuses before the decode that would panic.
func TestHookContext_RefusesWhatTheTypedDecodeSkips(t *testing.T) {
	t.Parallel()
	laughs := "x0: &a [y, y, y, y, y, y, y, y, y]\nx1: &b [*a, *a, *a, *a, *a, *a, *a, *a, *a]\n" +
		"x2: &c [*b, *b, *b, *b, *b, *b, *b, *b, *b]\nx3: &d [*c, *c, *c, *c, *c, *c, *c, *c, *c]\n" +
		"x4: [*d, *d, *d, *d, *d, *d, *d, *d, *d]\n"
	cases := map[string]string{
		"sequence key":           "x: {? [k]: v}\n",
		"mapping key":            "x: {? {a: b}: v}\n",
		"key in a sequence":      "x: [{? [k]: v}]\n",
		"alias key":              "x: &k [a]\ny: {*k : v}\n",
		"key beside a merge":     "x: {1: a, <<: {? [k] : v}}\n",
		"key given twice":        "x: {a: 1, a: 2}\n",
		"merge of a scalar":      "x: {<<: 1}\n",
		"aliases past the limit": laughs,
	}
	for name, extra := range cases {
		src := []byte("---\n" + hookContextBase + extra + "---\n\nbody\n")
		if _, err := ParseArtifact(src); err != nil {
			t.Fatalf("%s: ParseArtifact = %v, want the typed decode to accept it", name, err)
		}
		if _, err := HookContext(src); !errors.Is(err, ErrInvalidYAML) {
			t.Errorf("%s: HookContext = %v, want ErrInvalidYAML", name, err)
		}
	}
}

// Spec: §6.6 — HookContext returns every key of the frontmatter, an
// integer key and a key no field defines included, and an empty map for
// empty frontmatter.
func TestHookContext_DecodesTheFrontmatter(t *testing.T) {
	t.Parallel()
	m, err := HookContext([]byte("---\n" + hookContextBase + "policy: {tier: 2, 1: one}\n---\n\nbody\n"))
	if err != nil {
		t.Fatalf("HookContext = %v", err)
	}
	if m["type"] != "agent" || m["policy"] == nil {
		t.Errorf("HookContext = %v, want type and policy", m)
	}
	if m, err := HookContext([]byte("---\n# no keys\n---\n\nbody\n")); err != nil || m == nil || len(m) != 0 {
		t.Errorf("HookContext of empty frontmatter = %v, %v, want an empty map", m, err)
	}
	if _, err := HookContext([]byte("no frontmatter\n")); !errors.Is(err, ErrNoFrontmatter) {
		t.Errorf("HookContext without frontmatter = %v, want ErrNoFrontmatter", err)
	}
	if _, err := HookContext([]byte("---\na: [unclosed\n---\n")); !errors.Is(err, ErrInvalidYAML) || !strings.Contains(err.Error(), "yaml:") {
		t.Errorf("HookContext of invalid YAML = %v, want ErrInvalidYAML", err)
	}
}
