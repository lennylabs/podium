package manifest

import (
	"errors"
	"fmt"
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
		"sequence key":                  "x: {? [k]: v}\n",
		"mapping key":                   "x: {? {a: b}: v}\n",
		"key in a sequence":             "x: [{? [k]: v}]\n",
		"alias key":                     "x: &k [a]\ny: {*k : v}\n",
		"key beside a merge":            "x: {1: a, <<: {? [k] : v}}\n",
		"key given twice":               "x: {a: 1, a: 2}\n",
		"merge of a scalar":             "x: {<<: 1}\n",
		"aliases past the limit":        laughs,
		"tag that cannot apply":         "x: !!int abc\n",
		"anchor containing itself":      "x: &a [*a]\n",
		"null key at the top":           "~: hidden\n",
		"null key merged at the top":    "<<: {~: hidden}\n",
		"top keys that decode alike":    "hi: a\n!!binary aGk=: b\n",
		"keys that decode alike":        "x: {1: a, 0x1: b}\n",
		"zero and negative zero":        "x: {0.0: a, -0.0: b}\n",
		"binary key beside its text":    "x: {a: 1, !!binary YQ==: 2}\n",
		"two nested null keys":          "x: {~: a, null: b}\n",
		"null merged into a string map": "x: {a: 1, <<: {~: hidden}}\n",
		"nulls merged from a sequence":  "x: {a: 1, <<: [{~: p}, {~: q}]}\n",
		"anchored source as a value":    "m: &m {0.0: a, -0.0: b}\ny: {a: 1, <<: *m}\n",
		"key whose tag fails":           "x: {!!int abc: v}\n",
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

// Spec: §4.1 (Unparseable manifests), §6.6 — keys that the decode keeps
// apart are accepted: top-level keys compare by their text, so true and
// True, and 1 and 0x1, are two keys, and nested keys compare as Go values,
// so 1 and 1.0 are two keys and a null key below the top level is a key of
// its own.
func TestHookContext_KeepsKeysTheDecodeKeepsApart(t *testing.T) {
	t.Parallel()
	src := []byte("---\n" + hookContextBase + "\"true\": a\nTrue: b\n0x1: c\n1: d\nn: {1: e, 1.0: f}\nz: {~: g, \"\": h}\n---\n\nbody\n")
	if _, err := ParseArtifact(src); err != nil {
		t.Fatalf("ParseArtifact = %v", err)
	}
	m, err := HookContext(src)
	if err != nil {
		t.Fatalf("HookContext = %v, want the keys kept", err)
	}
	for k, want := range map[string]any{"true": "a", "True": "b", "0x1": "c", "1": "d"} {
		if m[k] != want {
			t.Errorf("m[%q] = %v, want %v", k, m[k], want)
		}
	}
	if n, _ := m["n"].(map[any]any); len(n) != 2 {
		t.Errorf("n = %#v, want two keys", m["n"])
	}
	if z, _ := m["z"].(map[any]any); len(z) != 2 || z[nil] != "g" {
		t.Errorf("z = %#v, want the null key and the empty key", m["z"])
	}
}

// Spec: §4.1 (Unparseable manifests), §6.6 — a merge source decodes into
// the map of the mapping that merges it: merged into a mapping whose keys
// are all strings, 1 and 0x1, and 0.0 and -0.0, are keys of their own, as
// at the top level, and the decoded map holds every one of them.
func TestHookContext_MergeSourcesTakeTheKeyTypeOfTheirMap(t *testing.T) {
	t.Parallel()
	src := []byte("---\n" + hookContextBase + "x: {a: 1, <<: {1: b, 0x1: c}}\ny: {a: 1, <<: {0.0: b, -0.0: c}}\n<<: {1: a, 0x1: b}\n---\n\nbody\n")
	if _, err := ParseArtifact(src); err != nil {
		t.Fatalf("ParseArtifact = %v", err)
	}
	m, err := HookContext(src)
	if err != nil {
		t.Fatalf("HookContext = %v, want the merged keys kept", err)
	}
	x, _ := m["x"].(map[string]any)
	y, _ := m["y"].(map[string]any)
	if len(x) != 3 || x["1"] != "b" || x["0x1"] != "c" || len(y) != 3 || y["0.0"] != "b" || y["-0.0"] != "c" {
		t.Errorf("x = %#v, y = %#v, want each merged key kept", m["x"], m["y"])
	}
	if m["1"] != "a" || m["0x1"] != "b" {
		t.Errorf("top level = %v, want the merged keys 1 and 0x1", m)
	}
}

// Spec: §4.1 (Unparseable manifests) — a top-level key whose tag the decoder
// cannot apply does not decode.
func TestHookContext_TopLevelKeyThatDoesNotDecode(t *testing.T) {
	t.Parallel()
	if _, err := HookContext([]byte("---\n!!int abc: v\n---\n")); !errors.Is(err, ErrInvalidYAML) || !strings.Contains(err.Error(), "does not decode") {
		t.Errorf("HookContext = %v, want ErrInvalidYAML naming the key", err)
	}
}

// Spec: §6.6 — HookContext returns the frontmatter as YAML data, with a
// key no field defines and a nested integer key, and an empty map for
// frontmatter with no keys. A merge key keeps the decoder's meaning.
func TestHookContext_DecodesTheFrontmatter(t *testing.T) {
	t.Parallel()
	m, err := HookContext([]byte("---\n" + hookContextBase + "policy: {tier: 2, <<: {tier: 3, extra: x}}\nids: {1: one}\n---\n\nbody\n"))
	if err != nil {
		t.Fatalf("HookContext = %v", err)
	}
	policy, _ := m["policy"].(map[string]any)
	if m["type"] != "agent" || policy["tier"] != 2 || policy["extra"] != "x" || m["ids"] == nil {
		t.Errorf("HookContext = %v, want type and the merged policy", m)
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

// Spec: §6.6, §4.3.4 — the manifest a hook receives for a skill carries the
// values the consumer acts on: a SKILL.md metadata value replaces what a
// merge key in ARTIFACT.md supplies, a plain skill's synthesized document
// gains its metadata values, a field the skill does not resolve is absent,
// and an artifact of another type is its frontmatter as decoded.
func TestHookManifest_CarriesTheResolvedSkillFields(t *testing.T) {
	t.Parallel()
	skill := []byte("---\nname: s\ndescription: d\nmetadata:\n  sensitivity: high\n  tags: a, b\n---\n\nbody\n")
	merged := []byte("---\ntype: skill\nversion: 1.0.0\n<<: {sensitivity: low, deprecated: true}\npolicy: keep\n---\n")
	a, err := ResolveArtifact(merged, skill)
	if err != nil || a.Sensitivity != SensitivityHigh {
		t.Fatalf("ResolveArtifact = %+v, %v, want sensitivity high", a, err)
	}
	m, err := HookManifest(merged, skill, "")
	if err != nil {
		t.Fatalf("HookManifest = %v", err)
	}
	if m["sensitivity"] != "high" || m["policy"] != "keep" || m["version"] != "1.0.0" {
		t.Errorf("HookManifest = %v, want sensitivity high beside policy", m)
	}
	if tags, _ := m["tags"].([]any); len(tags) != 2 || tags[0] != "a" || tags[1] != "b" {
		t.Errorf("tags = %v, want [a b]", m["tags"])
	}
	if a.Deprecated != (m["deprecated"] == true) {
		t.Errorf("deprecated = %v, resolved %v", m["deprecated"], a.Deprecated)
	}
	if _, ok := m["replaced_by"]; ok {
		t.Errorf("HookManifest = %v, want no replaced_by", m)
	}

	synth, err := SynthesizedSkillDocument("1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if m, err := HookManifest(synth, skill, ""); err != nil || m["sensitivity"] != "high" || m["type"] != "skill" {
		t.Errorf("HookManifest of a plain skill = %v, %v, want sensitivity high", m, err)
	}

	agent := []byte("---\ntype: agent\nversion: 1.0.0\n<<: {sensitivity: low}\n---\n\nbody\n")
	if m, err := HookManifest(agent, nil, ""); err != nil || m["sensitivity"] != "low" {
		t.Errorf("HookManifest of an agent = %v, %v, want sensitivity low", m, err)
	}
	if _, err := HookManifest([]byte("---\ntype: agent\nx: {? [k]: v}\n---\n"), nil, ""); !errors.Is(err, ErrInvalidYAML) {
		t.Errorf("HookManifest of undecodable frontmatter = %v, want ErrInvalidYAML", err)
	}
}

// Spec: §6.6 — the served version sets version when the files declare none,
// as for a skill whose version the registry assigned, and never replaces a
// declared one.
func TestHookManifest_TakesTheServedVersion(t *testing.T) {
	t.Parallel()
	plain := []byte("---\nname: s\ndescription: d\n---\n\nbody\n")
	noVersion := []byte("---\ntype: skill\n---\n")
	if m, err := HookManifest(noVersion, plain, "0.0.0-auto.3"); err != nil || m["version"] != "0.0.0-auto.3" {
		t.Errorf("HookManifest = %v, %v, want the served version", m, err)
	}
	declared := []byte("---\ntype: agent\nversion: 1.2.0\n---\n\nbody\n")
	if m, err := HookManifest(declared, nil, "9.9.9"); err != nil || m["version"] != "1.2.0" {
		t.Errorf("HookManifest = %v, %v, want the declared version", m, err)
	}
}

// Spec: §4.1 (Unparseable manifests), §6.6 — a top-level key whose scalar
// is not a string and that a merge source also gives is refused, because the
// decode lets the merged value replace the mapping's own. A string key the
// mapping gives keeps its own value, and a merged non-string key that the
// mapping does not give is kept.
func TestHookContext_TopLevelNonStringKeyAlsoMerged(t *testing.T) {
	t.Parallel()
	for name, doc := range map[string]string{
		"int":                  "<<: {1: source}\n1: parent\n",
		"int before the merge": "1: parent\n<<: {1: source}\n",
		"bool":                 "<<: {true: source}\ntrue: parent\n",
		"float":                "<<: {1.5: source}\n1.5: parent\n",
		"timestamp":            "<<: {2001-12-14: source}\n2001-12-14: parent\n",
		"quoted merged key":    "<<: {\"1\": source}\n1: parent\n",
		"sequence of sources":  "<<: [{a: x}, {1: source}]\n1: parent\n",
		"merge inside a merge": "<<: {<<: {1: source}}\n1: parent\n",
	} {
		_, err := HookContext([]byte("---\n" + doc + "---\n"))
		if !errors.Is(err, ErrInvalidYAML) || !strings.Contains(err.Error(), "also given by a merge source") {
			t.Errorf("%s: HookContext = %v, want ErrInvalidYAML naming the merged key", name, err)
		}
	}

	m, err := HookContext([]byte("---\n<<: {a: source, 2: merged}\na: parent\n1: own\n---\n"))
	if err != nil {
		t.Fatalf("HookContext = %v, want the keys kept", err)
	}
	if m["a"] != "parent" || m["2"] != "merged" || m["1"] != "own" {
		t.Errorf("HookContext = %v, want a: parent, 2: merged, 1: own", m)
	}
	nested, err := HookContext([]byte("---\ny: {<<: {1: source}, 1: parent}\n---\n"))
	if err != nil {
		t.Fatalf("HookContext of a nested merge = %v, want it kept", err)
	}
	if y, _ := nested["y"].(map[any]any); y[1] != "parent" {
		t.Errorf("y = %#v, want the mapping's own 1: parent", nested["y"])
	}
}

// Spec: §4.1 (Unparseable manifests), §6.6 — the merged-key refusal applies
// only to a key of the top level that decodes to a value other than a
// string. A top-level key that decodes to a string, a key of a merge source,
// and a key of a nested mapping keep their own value, as the decoder keeps
// it, and are accepted.
func TestHookContext_MergedKeyRefusalOnlyWhereTheDecodeDiffers(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		doc  string
		path []string
		want any
	}{
		"binary key decoding to a string": {"!!binary aGk=: own\n<<: {hi: merged}\n", []string{"hi"}, "own"},
		"local tag on a field name":       {"!x sensitivity: own\n<<: {sensitivity: merged}\n", []string{"sensitivity"}, "own"},
		"merge source's own key":          {"<<: {1: own, <<: {1: merged}}\n", []string{"1"}, "own"},
		"nested merge source's own key":   {"y:\n  a: b\n  <<: {1: own, <<: {1: merged}}\n", []string{"y", "1"}, "own"},
	} {
		m, err := HookContext([]byte("---\n" + tc.doc + "---\n"))
		if err != nil {
			t.Errorf("%s: HookContext = %v, want it accepted", name, err)
			continue
		}
		var got any = m
		for _, p := range tc.path {
			got, _ = got.(map[string]any)[p]
		}
		if got != tc.want {
			t.Errorf("%s: %v = %#v, want %#v", name, tc.path, got, tc.want)
		}
	}
}

// Spec: §4.1 (Unparseable manifests), §6.6 — an alias to a << scalar is the
// plain key "<<", as the decoder reads it, and never a merge key: it merges
// nothing, and a second "<<" key beside it is two keys that decode to one
// key.
func TestHookContext_AliasToAMergeKeyIsAPlainKey(t *testing.T) {
	t.Parallel()
	m, err := HookContext([]byte("---\nx: {&m <<: {a: 1}}\n*m : {1: z}\n1: own\n---\n"))
	if err != nil {
		t.Fatalf("HookContext = %v, want the alias read as a plain key", err)
	}
	if m["1"] != "own" {
		t.Errorf("1 = %#v, want own", m["1"])
	}
	_, err = HookContext([]byte("---\nx: {&m <<: {a: 1}}\n*m : first\n\"<<\": second\n---\n"))
	if !errors.Is(err, ErrInvalidYAML) || !strings.Contains(err.Error(), "decode to the key") {
		t.Errorf("HookContext = %v, want ErrInvalidYAML for two keys that decode to <<", err)
	}
}

// Spec: §4.1 (Unparseable manifests) — the key check stays linear in the
// size of the frontmatter when merge sources nest, each with a key of its
// own: doubling the nesting at most about doubles the allocations.
func TestHookContext_NestedMergeSourcesStayLinear(t *testing.T) {
	doc := func(n int) []byte {
		var b strings.Builder
		b.WriteString("---\n<<: ")
		for i := 0; i < n; i++ {
			fmt.Fprintf(&b, "{%d: a, <<: ", i)
		}
		b.WriteString("{z: 1}")
		b.WriteString(strings.Repeat("}", n))
		b.WriteString("\n1: own\n---\n")
		return []byte(b.String())
	}
	allocs := func(n int) float64 {
		src := doc(n)
		return testing.AllocsPerRun(1, func() { _, _ = HookContext(src) })
	}
	small, large := allocs(500), allocs(1000)
	if large > 3*small {
		t.Errorf("allocations grow from %.0f at 500 sources to %.0f at 1000, want about double", small, large)
	}
}

// Spec: §4.1 (Unparseable manifests), §6.6 — a scalar tagged !!merge other
// than << is the plain key it spells, as the decoder reads it: it merges
// nothing, its mapping value is checked as a value, and it collides with
// another key that decodes to the same string.
func TestHookContext_MergeTagOnAnotherScalarIsAPlainKey(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		doc  string
		want string
	}{
		"own key beside it":     {"1: own\n!!merge x: {1: m}\n", "own"},
		"null key in its value": {"!!merge x: {~: 1}\n", ""},
	} {
		m, err := HookContext([]byte("---\n" + tc.doc + "---\n"))
		if err != nil {
			t.Errorf("%s: HookContext = %v, want it accepted", name, err)
			continue
		}
		if _, ok := m["x"]; !ok || (tc.want != "" && m["1"] != tc.want) {
			t.Errorf("%s: HookContext = %v, want x kept as a plain key", name, m)
		}
	}
	_, err := HookContext([]byte("---\n!!merge foo: x\n!!binary Zm9v: y\n---\n"))
	if !errors.Is(err, ErrInvalidYAML) || !strings.Contains(err.Error(), "decode to the key foo") {
		t.Errorf("HookContext = %v, want ErrInvalidYAML for two keys that decode to foo", err)
	}
}
