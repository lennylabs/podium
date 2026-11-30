package manifest

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// fullFlowValue is flowValue without the bounded copy: it renders the whole
// tree and then applies the cap. The bounded copy must give the same string.
func fullFlowValue(n *yaml.Node) string {
	out, err := yaml.Marshal(flowCopy(n, nil))
	if err != nil {
		return nodeKindName(n)
	}
	s := strings.Join(strings.Fields(string(out)), " ")
	if utf8.RuneCountInString(s) > nonStringValueMaxRunes {
		s = string([]rune(s)[:nonStringValueMaxRunes]) + "..."
	}
	return s
}

// randomValue writes a random nested YAML value: flow and block sequences
// and mappings, plain, quoted, empty, spaced, multi-byte, and null scalars,
// tags, comments, and complex keys.
func randomValue(r *rand.Rand, depth int, b *strings.Builder) {
	scalars := []string{"x", "''", `"a  b"`, "~", "!!str 12", "héllo wörld", "'q''uote'", "long" + strings.Repeat("-", r.Intn(60)), "1.5", `"tab\tnl\n"`, "a # comment"}
	switch k := r.Intn(4); {
	case depth > 3 || k == 0:
		b.WriteString(scalars[r.Intn(len(scalars))])
	case k == 1 || k == 2:
		b.WriteString("[")
		for i, n := 0, r.Intn(12); i < n; i++ {
			if i > 0 {
				b.WriteString(", ")
			}
			randomValue(r, depth+1, b)
		}
		b.WriteString("]")
	default:
		b.WriteString("{")
		for i, n := 0, r.Intn(8); i < n; i++ {
			if i > 0 {
				b.WriteString(", ")
			}
			if r.Intn(6) == 0 {
				b.WriteString("? [k" + fmt.Sprint(i) + ", v]: ")
			} else {
				b.WriteString("k" + fmt.Sprint(i) + strings.Repeat("y", r.Intn(30)) + ": ")
			}
			randomValue(r, depth+1, b)
		}
		b.WriteString("}")
	}
}

// Spec: §4.3.4 — the flow form of a nested metadata value is the same
// whether the copy stops at the cap or renders the whole tree, for values
// below, at, and far above the cap.
func TestFlowValue_BoundedCopyMatchesTheFullRendering(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 3000; i++ {
		var b strings.Builder
		randomValue(r, 0, &b)
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte("v: "+b.String()+"\n"), &doc); err != nil {
			continue
		}
		v := doc.Content[0].Content[1]
		if v.Kind == yaml.ScalarNode {
			continue
		}
		if got, want := flowValue(v), fullFlowValue(v); got != want {
			t.Fatalf("value %s:\nbounded = %q\nfull    = %q", b.String(), got, want)
		}
	}
}

// Spec: §4.3.4 — a SKILL.md whose metadata keys alias one large shared node
// parses in time linear in the document: the shared node renders once, and
// each rendering stops at the cap. 8,000 keys aliasing an 8,000-item
// sequence (119 KB) took about 40 s before; the bound leaves a wide margin
// for a slow CI runner.
func TestParseSkill_SharedAliasedMetadataIsLinear(t *testing.T) {
	t.Parallel()
	const n = 8000
	var b strings.Builder
	b.WriteString("---\nname: big\ndescription: d\nmetadata:\n  big: &B [" + strings.TrimSuffix(strings.Repeat("x, ", n), ", ") + "]\n")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "  m%d: *B\n", i)
	}
	b.WriteString("---\n\nbody\n")
	start := time.Now()
	s, err := ParseSkill([]byte(b.String()))
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("ParseSkill = %v", err)
	}
	if elapsed > 5*time.Second {
		t.Errorf("ParseSkill took %v over %d bytes", elapsed, b.Len())
	}
	if len(s.NonStringMetadata) != n+1 {
		t.Fatalf("NonStringMetadata holds %d values, want %d", len(s.NonStringMetadata), n+1)
	}
	want := "&B [" + strings.Repeat("x, ", 200)
	want = string([]rune(want)[:nonStringValueMaxRunes]) + "..."
	for _, v := range []NonStringMetadata{s.NonStringMetadata[0], s.NonStringMetadata[n]} {
		if v.Kind != "sequence" || v.Value != want {
			t.Errorf("value of %s = %q (%s), want %q", v.Key, v.Value, v.Kind, want)
		}
	}
}
