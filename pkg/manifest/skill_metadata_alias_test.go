package manifest

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// legacyFlowCopy is flowCopy as it was before the copy was bounded: it copies
// the whole tree with every collection in flow style and no comments. It is
// kept apart from flowCopy so the equivalence test compares against the old
// code rather than against a mode of the new one.
func legacyFlowCopy(n *yaml.Node) *yaml.Node {
	c := *n
	c.HeadComment, c.LineComment, c.FootComment = "", "", ""
	if c.Kind == yaml.SequenceNode || c.Kind == yaml.MappingNode {
		c.Style |= yaml.FlowStyle
	}
	c.Content = make([]*yaml.Node, len(n.Content))
	for i, child := range n.Content {
		c.Content[i] = legacyFlowCopy(child)
	}
	return &c
}

// fullFlowValue is flowValue as it was before the copy was bounded: it
// renders the whole tree and then applies the cap. The bounded copy must give
// the same string.
func fullFlowValue(n *yaml.Node) string {
	out, err := yaml.Marshal(legacyFlowCopy(n))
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

// sharedAliasSkill returns a SKILL.md whose n metadata keys alias one shared
// sequence of n items.
func sharedAliasSkill(n int) []byte {
	var b strings.Builder
	b.WriteString("---\nname: big\ndescription: d\nmetadata:\n  big: &B [" + strings.TrimSuffix(strings.Repeat("x, ", n), ", ") + "]\n")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "  m%d: *B\n", i)
	}
	b.WriteString("---\n\nbody\n")
	return []byte(b.String())
}

// Spec: §4.3.4 — the copy behind a flow rendering stops at the cap: an
// 8,000-item sequence is copied with at most nonStringValueMaxRunes + 2
// items, because each copied item spends at least one rune of the budget.
func TestFlowCopy_StopsAtTheCap(t *testing.T) {
	t.Parallel()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("v: ["+strings.TrimSuffix(strings.Repeat("x, ", 8000), ", ")+"]\n"), &doc); err != nil {
		t.Fatal(err)
	}
	budget := nonStringValueMaxRunes + 1
	cp := flowCopy(doc.Content[0].Content[1], &budget)
	if n := len(cp.Content); n == 0 || n > nonStringValueMaxRunes+2 {
		t.Errorf("the bounded copy holds %d items, want 1 to %d", n, nonStringValueMaxRunes+2)
	}
}

// Spec: §4.3.4 — a SKILL.md whose metadata keys alias one large shared node
// parses with allocations linear in the document: quadrupling the keys and
// the shared sequence together multiplies the allocations of ParseSkill by
// about 4, below the bound of 8, where a rendering of the whole shared value
// per key multiplies them by about 16. flowValue itself renders a 10,000-item
// sequence with no more allocations than a 1,000-item one, which pins the
// budget it passes to the copy. The rendered values are the capped flow form.
// AllocsPerRun counts the process's allocations, so the test does not run in
// parallel.
func TestParseSkill_SharedAliasedMetadataAllocationsAreLinear(t *testing.T) {
	allocs := func(n int) float64 {
		src := sharedAliasSkill(n)
		return testing.AllocsPerRun(2, func() {
			if _, err := ParseSkill(src); err != nil {
				t.Fatalf("ParseSkill = %v", err)
			}
		})
	}
	small, large := allocs(1000), allocs(4000)
	if ratio := large / small; ratio >= 8 {
		t.Errorf("allocations at 4,000 keys = %.0f, at 1,000 keys = %.0f, a ratio of %.2f; want below 8", large, small, ratio)
	}
	seq := func(n int) *yaml.Node {
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte("v: ["+strings.TrimSuffix(strings.Repeat("x, ", n), ", ")+"]\n"), &doc); err != nil {
			t.Fatal(err)
		}
		return doc.Content[0].Content[1]
	}
	short, long := seq(1000), seq(10000)
	if a, b := testing.AllocsPerRun(2, func() { flowValue(short) }), testing.AllocsPerRun(2, func() { flowValue(long) }); b > a {
		t.Errorf("flowValue allocates %.0f times for 10,000 items and %.0f for 1,000; want no more for the longer sequence", b, a)
	}

	const n = 300
	s, err := ParseSkill(sharedAliasSkill(n))
	if err != nil {
		t.Fatalf("ParseSkill = %v", err)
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
