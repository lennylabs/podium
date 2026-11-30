package manifest

import (
	"errors"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Spec: §4.5.1 (A DOMAIN.md that does not parse) — unlisted parses only as a
// YAML boolean, given directly, through an alias, or through a merge key. A
// quoted value, yes, a number, null, an empty value, and a collection do not
// parse, and neither does a DOMAIN.md with no frontmatter or one that is not
// valid YAML.
func TestParseDomain_UnlistedMustBeBoolean(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		fm       string
		unlisted bool
		err      error
	}{
		{fm: "unlisted: true", unlisted: true},
		{fm: "unlisted: True", unlisted: true},
		{fm: "unlisted: FALSE"},
		{fm: "unlisted: !!bool true", unlisted: true},
		{fm: "description: d"},
		{fm: ""},
		{fm: "flag: &f true\nunlisted: *f", unlisted: true},
		{fm: "base: &b {unlisted: true}\n<<: *b", unlisted: true},
		{fm: "<<: [{description: d}, {unlisted: false}]"},
		{fm: "unlisted: \"true\"", err: ErrInvalidYAML},
		{fm: "unlisted: yes", err: ErrDomainUnlistedNotBool},
		{fm: "unlisted: no", err: ErrDomainUnlistedNotBool},
		{fm: "unlisted: 1", err: ErrInvalidYAML},
		{fm: "unlisted: null", err: ErrDomainUnlistedNotBool},
		{fm: "unlisted:", err: ErrDomainUnlistedNotBool},
		{fm: "unlisted: [true]", err: ErrInvalidYAML},
		{fm: "word: &w \"true\"\nunlisted: *w", err: ErrInvalidYAML},
		{fm: "base: &b {unlisted: ~}\n<<: *b", err: ErrDomainUnlistedNotBool},
		{fm: "<<: [{description: d}, {unlisted: ~}]", err: ErrDomainUnlistedNotBool},
		{fm: "unlisted: true\ndescription: [x", err: ErrInvalidYAML},
		{fm: "- a", err: ErrInvalidYAML},
		{fm: "unlisted: !!bool \"true\"", err: ErrDomainUnlistedNotBool},
		{fm: "unlisted: !!bool 'false'", err: ErrDomainUnlistedNotBool},
		{fm: "unlisted: !!bool |\n  true", err: ErrDomainUnlistedNotBool},
		{fm: "unlisted: on", err: ErrDomainUnlistedNotBool},
	} {
		d, err := ParseDomain([]byte("---\n" + tc.fm + "\n---\nbody\n"))
		if (tc.err == nil && err != nil) || (tc.err != nil && !errors.Is(err, tc.err)) {
			t.Errorf("%q: err = %v, want %v", tc.fm, err, tc.err)
			continue
		}
		if err == nil && d.Unlisted != tc.unlisted {
			t.Errorf("%q: Unlisted = %v, want %v", tc.fm, d.Unlisted, tc.unlisted)
		}
	}
	if _, err := ParseDomain([]byte("Internal plans.\n")); !errors.Is(err, ErrNoFrontmatter) {
		t.Errorf("no frontmatter: err = %v, want ErrNoFrontmatter", err)
	}
}

// Spec: §4.5.1 (A DOMAIN.md that does not parse) — the error names the kind
// of value unlisted holds: the tag of a scalar and the kind of a collection.
// The decoder refuses a collection before this check runs on a whole
// DOMAIN.md, so the collection cases call the check directly.
func TestUnlistedIsBool_NamesTheKind(t *testing.T) {
	t.Parallel()
	const prefix = "manifest: DOMAIN.md unlisted is not a boolean: it holds a value tagged "
	if _, err := ParseDomain([]byte("---\nunlisted: ~\n---\n")); err == nil || err.Error() != prefix+"!!null" {
		t.Errorf("null: err = %v", err)
	}
	for src, tag := range map[string]string{"unlisted: {a: b}": "!!map", "unlisted: [a]": "!!seq"} {
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(src), &doc); err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		if err := unlistedIsBool(doc.Content[0]); err == nil || err.Error() != prefix+tag {
			t.Errorf("%s: err = %v", src, err)
		}
	}
	if err := unlistedIsBool(&yaml.Node{Kind: yaml.SequenceNode}); err != nil {
		t.Errorf("non-mapping root: err = %v, want nil", err)
	}
	if err := checkDomainUnlisted([]byte("a: [")); !errors.Is(err, ErrInvalidYAML) {
		t.Errorf("invalid YAML: err = %v, want ErrInvalidYAML", err)
	}
}

// Spec: §4.5.1 (A DOMAIN.md that does not parse) — a key the section does not
// define, at the top level, under discovery, or through a merge key, is named
// as unknown, so a misspelled Unlisted is reported rather than read as false.
// A file that does not parse reports no unknown key.
func TestDomainUnknownFields(t *testing.T) {
	t.Parallel()
	for fm, want := range map[string]string{
		"unlisted: true\ndescription: d\ninclude: [a]\nexclude: [b]\ndiscovery:\n  max_depth: 2\n  keywords: [k]": "",
		"Unlisted: true":                             "Unlisted",
		"unlist: true\ntitle: x":                     "title,unlist",
		"discovery:\n  maxdepth: 2\n  featured: [a]": "discovery.maxdepth",
		"base: &b {Unlisted: true}\n<<: *b":          "Unlisted,base",
		"<<: [{summary: d}]":                         "summary",
		"unlisted: \"true\"\nUnlisted: true":         "",
	} {
		got := strings.Join(DomainUnknownFields([]byte("---\n"+fm+"\n---\n")), ",")
		if got != want {
			t.Errorf("%q: unknown fields = %q, want %q", fm, got, want)
		}
	}
	if got := DomainUnknownFields([]byte("no frontmatter\n")); got != nil {
		t.Errorf("no frontmatter: unknown fields = %v, want nil", got)
	}
}
