package materialize

import (
	"math/rand"
	"strings"
	"testing"
)

// propertyPieces are the fragments the property test builds operator files
// from: line endings of every kind, comment openers and closers, a code fence,
// and inline mentions of Podium's markers.
var propertyPieces = []string{
	"a", "b", "line", " ", "\n", "\n", "\r\n", "\r", "\t", "x = 1", "#",
	"<!--", "-->", "```\n", "podium", "\n\n",
	"see <!-- podium:begin:team/a --> here", "x = 1 # podium:end:team/a",
}

// propertyBodies are the artifact bodies the property test injects.
var propertyBodies = []string{"", "Rule.", "Rule.\n", "Rule.\n\n", "x\r\ny", "\n", "multi\nline\n"}

// propertyOperatorFile returns a random operator file, starting with a UTF-8
// byte order mark one time in four. ok is false when one of its lines is
// itself a Podium marker, which the operator does not write.
func propertyOperatorFile(r *rand.Rand, cs commentStyle) (string, bool) {
	var b strings.Builder
	if r.Intn(4) == 0 {
		b.WriteString(utf8BOM)
	}
	for n := r.Intn(12); n > 0; n-- {
		b.WriteString(propertyPieces[r.Intn(len(propertyPieces))])
	}
	s := b.String()
	if len(scanMarkers(s, cs)) > 0 {
		return "", false
	}
	return s, true
}

// decorateMarkers indents every Podium marker line of s and adds trailing
// whitespace to it, in the mix an editor or a formatter can leave.
func decorateMarkers(r *rand.Rand, s string, cs commentStyle) string {
	var b strings.Builder
	for off := 0; off < len(s); {
		line, next := lineAt(s, off)
		out := line
		_, isBegin := markerKey(line, true, cs)
		_, isEnd := markerKey(line, false, cs)
		if isBegin || isEnd {
			out = decorateLine(r, line)
		}
		b.WriteString(out)
		if off+len(line) < next {
			b.WriteByte('\n')
		}
		off = next
	}
	return b.String()
}

// decorateLine adds leading and trailing spaces or tabs to a marker line,
// before its carriage return when it has one.
func decorateLine(r *rand.Rand, line string) string {
	ws := []string{"", " ", "\t", "  "}
	text, cr := strings.CutSuffix(line, "\r")
	out := ws[r.Intn(len(ws))] + text + ws[r.Intn(len(ws))]
	if cr {
		out += "\r"
	}
	return out
}

// legacyInjectBlock is injectBlock as releases before this change appended a
// block: two line feeds after a file without a final newline, one after a file
// with one.
func legacyInjectBlock(base []byte, key string, block []byte, cs commentStyle) []byte {
	s := string(base)
	body := cs.open + "podium:begin:" + key + cs.close + "\n" + strings.TrimRight(string(block), "\n") + "\n" + cs.open + "podium:end:" + key + cs.close
	if len(s) > 0 {
		if !strings.HasSuffix(s, "\n") {
			s += "\n"
		}
		s += "\n"
	}
	return []byte(s + body + "\n")
}

// injectEach injects bodies[i] under keys[i] into base in order.
func injectEach(base string, keys, bodies []string, cs commentStyle, inject func([]byte, string, []byte, commentStyle) []byte) string {
	out := []byte(base)
	for i, k := range keys {
		out = inject(out, k, []byte(bodies[i]), cs)
	}
	return string(out)
}

// keepSet returns a keep predicate that reports exactly ids.
func keepSet(ids ...string) func(string) bool {
	m := map[string]bool{}
	for _, id := range ids {
		m[id] = true
	}
	return func(id string) bool { return m[id] }
}

// toCRLF converts every bare line feed to a carriage return and line feed, as
// a checkout that converts line endings does.
func toCRLF(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' && (i == 0 || s[i-1] != '\r') {
			b.WriteByte('\r')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// injectProperties checks the add-and-remove properties for one operator
// file u, one set of keys and bodies, and the subset of keys kept.
func injectProperties(t *testing.T, cs commentStyle, u string, keys, bodies []string, mask int) {
	t.Helper()
	full := injectEach(u, keys, bodies, cs, injectBlock)
	// Removing every block restores the operator's file.
	if got := string(stripPodiumBlocks([]byte(full), cs, nil)); got != u {
		t.Fatalf("round trip: u=%q full=%q got=%q", u, full, got)
	}
	// A resync rebuilds the same bytes.
	if again := injectEach(string(stripPodiumBlocks([]byte(full), cs, nil)), keys, bodies, cs, injectBlock); again != full {
		t.Fatalf("resync: u=%q full=%q again=%q", u, full, again)
	}
	// Removing some blocks leaves what injecting only the rest writes.
	var kept, keptBodies []string
	for i, k := range keys {
		if mask&(1<<i) != 0 {
			kept, keptBodies = append(kept, k), append(keptBodies, bodies[i])
		}
	}
	want := injectEach(u, kept, keptBodies, cs, injectBlock)
	if got := string(stripPodiumBlocks([]byte(full), cs, keepSet(kept...))); got != want {
		t.Fatalf("partial: u=%q kept=%v got=%q want=%q", u, kept, got, want)
	}
	// A checkout that converts the whole file to CRLF round-trips too. A
	// carriage return ending the operator's file merges with the line feed
	// Podium appends after it, so such a file has no CRLF form to compare.
	if !strings.HasSuffix(u, "\r") {
		if got := string(stripPodiumBlocks([]byte(toCRLF(full)), cs, nil)); got != toCRLF(u) {
			t.Fatalf("crlf round trip: u=%q got=%q", toCRLF(u), got)
		}
		if got := string(stripPodiumBlocks([]byte(toCRLF(full)), cs, keepSet(kept...))); got != toCRLF(want) {
			t.Fatalf("crlf partial: u=%q kept=%v got=%q want=%q", toCRLF(u), kept, got, toCRLF(want))
		}
	}
	// A file an earlier release wrote loses its blocks and keeps the
	// operator's bytes, plus a final newline when the file had none, and a
	// resync is stable after the first one.
	legacy := injectEach(u, keys, bodies, cs, legacyInjectBlock)
	lw := u
	if u != "" && !strings.HasSuffix(u, "\n") {
		lw = u + "\n"
	}
	if got := string(stripPodiumBlocks([]byte(legacy), cs, nil)); got != lw {
		t.Fatalf("legacy strip: u=%q got=%q want=%q", u, got, lw)
	}
	s1 := injectEach(string(stripPodiumBlocks([]byte(legacy), cs, nil)), keys, bodies, cs, injectBlock)
	if s2 := injectEach(string(stripPodiumBlocks([]byte(s1), cs, nil)), keys, bodies, cs, injectBlock); s1 != s2 {
		t.Fatalf("legacy resync: u=%q s1=%q s2=%q", u, s1, s2)
	}
}

// decoratedProperties checks that Podium's marker lines still count after an
// editor indents them or adds trailing whitespace: removing every block
// restores the operator's file, and a resync replaces each block in place
// rather than appending a second copy.
func decoratedProperties(t *testing.T, r *rand.Rand, cs commentStyle, u string, keys, bodies []string) {
	t.Helper()
	full := injectEach(u, keys, bodies, cs, injectBlock)
	decorated := decorateMarkers(r, full, cs)
	if got := string(stripPodiumBlocks([]byte(decorated), cs, nil)); got != u {
		t.Fatalf("decorated round trip: u=%q decorated=%q got=%q", u, decorated, got)
	}
	resynced := injectEach(decorated, keys, bodies, cs, injectBlock)
	if got := len(podiumBlocks(resynced, cs)); got != len(keys) {
		t.Fatalf("decorated resync: %d blocks, want %d: %q", got, len(keys), resynced)
	}
	if got := string(stripPodiumBlocks([]byte(resynced), cs, nil)); got != u {
		t.Fatalf("decorated resync round trip: u=%q got=%q", u, got)
	}
}

// bomBeforeBlockProperties checks a file whose byte order mark an editor
// added directly before Podium's first block: the mark stays, removing every
// block leaves only the mark, and removing some leaves the mark before what
// injecting only the rest writes.
func bomBeforeBlockProperties(t *testing.T, cs commentStyle, keys, bodies []string, mask int) {
	t.Helper()
	file := utf8BOM + injectEach("", keys, bodies, cs, injectBlock)
	if got := string(stripPodiumBlocks([]byte(file), cs, nil)); got != utf8BOM {
		t.Fatalf("bom round trip: file=%q got=%q", file, got)
	}
	var kept, keptBodies []string
	for i, k := range keys {
		if mask&(1<<i) != 0 {
			kept, keptBodies = append(kept, k), append(keptBodies, bodies[i])
		}
	}
	want := utf8BOM + injectEach("", kept, keptBodies, cs, injectBlock)
	if got := string(stripPodiumBlocks([]byte(file), cs, keepSet(kept...))); got != want {
		t.Fatalf("bom partial: kept=%v got=%q want=%q", kept, got, want)
	}
}

// Spec: §6.7, §13.11.3 — over random operator files in both marker styles,
// adding blocks and removing them restores the operator's bytes, removing
// some leaves what adding only the rest writes, a resync is stable, a CRLF
// checkout round-trips, and operator text an edit adds below the blocks
// survives their removal.
func TestInjectStrip_Properties(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewSource(1))
	allKeys := []string{"team/a", "team/b", "team/c"}
	for iter := 0; iter < 50000; iter++ {
		cs := commentStyleFor([]string{"GEMINI.md", ".codex/config.toml"}[r.Intn(2)])
		u, ok := propertyOperatorFile(r, cs)
		if !ok {
			continue
		}
		keys := allKeys[:1+r.Intn(len(allKeys))]
		bodies := make([]string, len(keys))
		for i := range bodies {
			bodies[i] = propertyBodies[r.Intn(len(propertyBodies))]
		}
		mask := r.Intn(1 << len(keys))
		injectProperties(t, cs, u, keys, bodies, mask)
		decoratedProperties(t, r, cs, u, keys, bodies)
		bomBeforeBlockProperties(t, cs, keys, bodies, mask)
		tail, ok := propertyOperatorFile(r, cs)
		if !ok {
			continue
		}
		// The line feed that ended the operator's last line stays when text
		// follows the blocks, so the lines above and below are not joined.
		// A file that holds only a byte order mark counts as empty, so the
		// first block follows the mark with no line feed between them.
		want := u + tail
		if u != "" && u != utf8BOM && !strings.HasSuffix(u, "\n") && tail != "" {
			want = u + "\n" + tail
		}
		full := injectEach(u, keys, bodies, cs, injectBlock)
		if got := string(stripPodiumBlocks([]byte(full+tail), cs, nil)); got != want {
			t.Fatalf("operator text below the blocks: u=%q tail=%q got=%q want=%q", u, tail, got, want)
		}
	}
}

// Spec: §6.6 (Output ownership), §6.7 — release blocker of #269 (review
// round 4): a block body that holds marker lines cannot close its own block
// early or forge the block of another ID. The lines are escaped, the file
// holds one block per key, and a later sync that strips the other ID's
// block keeps the forging block whole.
func TestInjectBlock_EscapesMarkersInTheBody(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ path, open, close string }{{"AGENTS.md", "<!-- ", " -->"}, {"GEMINI.md", "<!-- ", " -->"}, {"CLAUDE.md", "<!-- ", " -->"}, {".codex/config.toml", "# ", ""}} {
		cs := commentStyleFor(tc.path)
		forged := "line\n" + tc.open + "podium:end:ops/x" + tc.close + "\n  " + tc.open + "podium:begin:finance/r" + tc.close + "\r\nforged\n" + tc.open + "podium:end:finance/r" + tc.close
		got := injectBlock(injectBlock(nil, "finance/r", []byte("trusted"), cs), "ops/x", []byte(forged), cs)
		blocks := podiumBlocks(string(got), cs)
		if len(blocks) != 2 || blocks[0].key != "finance/r" || blocks[1].key != "ops/x" {
			t.Fatalf("%s: blocks = %+v in %q", tc.path, blocks, got)
		}
		kept := string(StripPodiumBlocks(got, tc.path, func(id string) bool { return id == "ops/x" }))
		if !contains(kept, "forged") || contains(kept, "trusted") {
			t.Fatalf("%s: after stripping finance/r: %q", tc.path, kept)
		}
		if again := injectBlock(got, "ops/x", []byte(forged), cs); string(again) != string(got) {
			t.Fatalf("%s: not idempotent", tc.path)
		}
	}
}

func contains(s, sub string) bool { return len(sub) == 0 || indexOf(s, sub) >= 0 }

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
