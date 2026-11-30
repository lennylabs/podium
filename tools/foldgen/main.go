// Command foldgen writes the table of the folded form (spec §6.6 Output
// ownership) for one pinned Unicode version, and the vector file that every
// implementation of the folded form checks itself against.
//
// The folded form is NFC(casefold(NFD(x))) with the full case folding of
// CaseFolding.txt (status C and F), the canonical caseless match of Unicode
// chapter 3 (D145) with a final composition. The case folding is read from
// CaseFolding-17.0.0.txt beside this file, whose SHA-256 the generator
// checks, and not from golang.org/x/text cases.Fold, which maps the capital
// Cherokee letters to the small ones and the small ones to the capitals and
// so is not a case folding of CaseFolding.txt. U+0131 folds to "i", and a
// U+0307 whose nearest preceding starter is "i", with no other mark of its
// combining class between them, is dropped after the case folding, so
// U+0130 and its canonical equivalents I+U+0307 and i+U+0307 fold to "i",
// as the NTFS upcase table and APFS resolve them; both only join names
// (fail closed). The decompositions, the combining classes, and the
// composites come from the x/text norm tables of the same version. The
// generator refuses a table whose fold is not idempotent.
//
// Run from this directory with a Go release whose golang.org/x/text tables
// are the pinned version:
//
//	GOFLAGS=-mod=mod go run . -casefolding CaseFolding-17.0.0.txt -table ../../pkg/materialize/fold_tables.go -vectors ../../test/vectors/fold.json
package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"go/format"
	"log"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// pinnedVersion is the Unicode version of the table and the vectors. A
// change of it changes the table of each language and the vector file
// together.
const pinnedVersion = "17.0.0"

// caseFoldingSHA256 is the digest of CaseFolding-17.0.0.txt of the Unicode
// Character Database.
const caseFoldingSHA256 = "ff8d8fefbf123574205085d6714c36149eb946d717a0c585c27f0f4ef58c4183"

// ntfsI are the code points that the fold maps to "i" beyond CaseFolding.txt
// before the decomposition: the NTFS upcase table resolves U+0131 (dotless
// i) to the name of I. U+0130 decomposes to I and U+0307, so dropDotAfterI
// joins it and its canonical equivalents after the case folding instead.
var ntfsI = map[rune]string{0x131: "i"}

// dropDotAfterI drops each U+0307 that follows "i" with no character of
// canonical combining class 0 or 230 between them (the After_I condition of
// Unicode chapter 3), in a decomposed and canonically ordered sequence. A
// dot that the rule drops does not count as a character between.
func dropDotAfterI(s string) string {
	rs := []rune(s)
	out := rs[:0:0]
	starter := -1
	blocked := false
	for _, r := range rs {
		c := norm.NFD.PropertiesString(string(r)).CCC()
		if c == 0 {
			starter, blocked = len(out), false
			out = append(out, r)
			continue
		}
		if r == 0x307 && starter >= 0 && out[starter] == 'i' && !blocked {
			continue
		}
		if c == 230 {
			blocked = true
		}
		out = append(out, r)
	}
	return string(out)
}

// caseFold is the full case folding read from CaseFolding.txt.
var caseFold = map[rune]string{}

const (
	hangulBase  = 0xAC00
	hangulCount = 11172
)

func main() {
	cf := flag.String("casefolding", "CaseFolding-17.0.0.txt", "path of CaseFolding.txt of the pinned version")
	table := flag.String("table", "", "path of the Go table to write")
	vectors := flag.String("vectors", "", "path of the vector file to write")
	flag.Parse()
	if norm.Version != pinnedVersion || unicode.Version != pinnedVersion {
		log.Fatalf("golang.org/x/text norm tables are %s, unicode is %s; the pinned version is %s", norm.Version, unicode.Version, pinnedVersion)
	}
	readCaseFolding(*cf)
	t := build()
	checkIdempotent()
	if *table != "" {
		must(os.WriteFile(*table, t.goSource(), 0o644))
	}
	if *vectors != "" {
		must(os.WriteFile(*vectors, vectorFile(), 0o644))
	}
}

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

// readCaseFolding reads the C and F entries of CaseFolding.txt into
// caseFold, after the checks of its version and digest, and applies ntfsI.
func readCaseFolding(path string) {
	raw, err := os.ReadFile(path)
	must(err)
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); got != caseFoldingSHA256 {
		log.Fatalf("%s: SHA-256 %s, want %s", path, got, caseFoldingSHA256)
	}
	if !bytes.HasPrefix(raw, []byte("# CaseFolding-"+pinnedVersion+".txt")) {
		log.Fatalf("%s is not CaseFolding-%s.txt", path, pinnedVersion)
	}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		line, _, _ := strings.Cut(sc.Text(), "#")
		f := strings.Split(line, ";")
		if len(f) < 3 {
			continue
		}
		status := strings.TrimSpace(f[1])
		if status != "C" && status != "F" {
			continue
		}
		var from rune
		_, err := fmt.Sscanf(strings.TrimSpace(f[0]), "%X", &from)
		must(err)
		var to []rune
		for _, h := range strings.Fields(f[2]) {
			var r rune
			_, err := fmt.Sscanf(h, "%X", &r)
			must(err)
			to = append(to, r)
		}
		caseFold[from] = string(to)
	}
	must(sc.Err())
}

// preFold applies ntfsI before the decomposition.
func preFold(s string) string {
	var b strings.Builder
	for _, r := range s {
		if v, ok := ntfsI[r]; ok {
			b.WriteString(v)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// casefold applies caseFold to each code point of s.
func casefold(s string) string {
	var b strings.Builder
	for _, r := range s {
		if v, ok := caseFold[r]; ok {
			b.WriteString(v)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// checkIdempotent refuses a fold that changes its own result for a single
// code point, which a case folding that swaps pairs would.
func checkIdempotent() {
	bad := 0
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if !utf8.ValidRune(r) || r == '/' {
			continue
		}
		if x := fold(string(r)); fold(x) != x {
			bad++
			if bad <= 10 {
				log.Printf("U+%04X: %+q folds to %+q", r, x, fold(x))
			}
		}
	}
	if bad > 0 {
		log.Fatalf("the fold is not idempotent for %d code points", bad)
	}
}

type tables struct {
	fold    map[rune]string
	decomp  map[rune]string
	ccc     map[rune]uint8
	compose map[[2]rune]rune
}

func isHangul(r rune) bool { return r >= hangulBase && r < hangulBase+hangulCount }

func build() tables {
	t := tables{fold: map[rune]string{}, decomp: map[rune]string{}, ccc: map[rune]uint8{}, compose: map[[2]rune]rune{}}
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if !utf8.ValidRune(r) {
			continue
		}
		s := string(r)
		if v, ok := caseFold[r]; ok && v != s {
			t.fold[r] = v
		}
		if c := norm.NFD.PropertiesString(s).CCC(); c != 0 {
			t.ccc[r] = c
		}
		if isHangul(r) {
			continue
		}
		d := norm.NFD.String(s)
		if d == s {
			continue
		}
		t.decomp[r] = d
		if norm.NFC.String(d) == s {
			a, c, ok := singleStep(r, []rune(d))
			if !ok {
				log.Fatalf("U+%04X: no single-step decomposition", r)
			}
			t.compose[[2]rune{a, c}] = r
		}
	}
	return t
}

// singleStep returns the pair a primary composite r composes from: a code
// point c of its full decomposition d and the single code point that the
// rest of d composes to, such that the pair composes to r. The last code
// point of d is tried first, which is the form of nearly every canonical
// decomposition.
func singleStep(r rune, d []rune) (rune, rune, bool) {
	for i := len(d) - 1; i >= 0; i-- {
		rest := append(slices.Clone(d[:i]), d[i+1:]...)
		a := []rune(norm.NFC.String(string(rest)))
		if len(a) != 1 {
			continue
		}
		if norm.NFC.String(string([]rune{a[0], d[i]})) == string(r) {
			return a[0], d[i], true
		}
	}
	return 0, 0, false
}

func (t tables) goSource() []byte {
	var b bytes.Buffer
	b.WriteString("// Code generated by tools/foldgen from golang.org/x/text at Unicode " + pinnedVersion + ". DO NOT EDIT.\n\n")
	b.WriteString("package materialize\n\n")
	b.WriteString("// FoldUnicodeVersion is the Unicode version of the tables below.\n")
	b.WriteString("const FoldUnicodeVersion = \"" + pinnedVersion + "\"\n\n")
	b.WriteString("// foldPre maps U+0131 to i before the decomposition, as the NTFS upcase\n// table resolves it.\nvar foldPre = map[rune]string{\n")
	for _, r := range sortedKeys(ntfsI) {
		fmt.Fprintf(&b, "0x%04X: %q,\n", r, ntfsI[r])
	}
	b.WriteString("}\n\n")
	b.WriteString("// foldCase maps a code point to its full case folding (CaseFolding.txt\n// status C and F) where it differs.\nvar foldCase = map[rune]string{\n")
	for _, r := range sortedKeys(t.fold) {
		fmt.Fprintf(&b, "0x%04X: %q,\n", r, t.fold[r])
	}
	b.WriteString("}\n\n// foldDecomp maps a code point other than a Hangul syllable to its full\n// canonical decomposition where it differs.\nvar foldDecomp = map[rune]string{\n")
	for _, r := range sortedKeys(t.decomp) {
		fmt.Fprintf(&b, "0x%04X: %q,\n", r, t.decomp[r])
	}
	b.WriteString("}\n\n// foldCCC maps a code point to its canonical combining class where it is\n// not zero.\nvar foldCCC = map[rune]uint8{\n")
	for _, r := range sortedKeys(t.ccc) {
		fmt.Fprintf(&b, "0x%04X: %d,\n", r, t.ccc[r])
	}
	b.WriteString("}\n\n// foldCompose maps a pair of code points to the primary composite it\n// composes to, Hangul syllables apart.\nvar foldCompose = map[[2]rune]rune{\n")
	pairs := make([][2]rune, 0, len(t.compose))
	for p := range t.compose {
		pairs = append(pairs, p)
	}
	slices.SortFunc(pairs, func(x, y [2]rune) int {
		if x[0] != y[0] {
			return int(x[0] - y[0])
		}
		return int(x[1] - y[1])
	})
	for _, p := range pairs {
		fmt.Fprintf(&b, "{0x%04X, 0x%04X}: 0x%04X,\n", p[0], p[1], t.compose[p])
	}
	b.WriteString("}\n")
	src, err := format.Source(b.Bytes())
	must(err)
	return src
}

func sortedKeys[V any](m map[rune]V) []rune {
	out := make([]rune, 0, len(m))
	for r := range m {
		out = append(out, r)
	}
	slices.Sort(out)
	return out
}

// segment is the folded form of one path segment, computed with the
// library: the code points that HFS+ ignores and the trailing dots and
// spaces removed, then NFC(casefold(NFD(x))).
func segment(s string) string {
	s = strings.Map(func(r rune) rune {
		if hfsIgnored(r) {
			return -1
		}
		return r
	}, s)
	s = strings.TrimRight(s, ". ")
	return norm.NFC.String(dropDotAfterI(norm.NFD.String(casefold(norm.NFD.String(preFold(s))))))
}

// fold is the folded form of a path, segment by segment.
func fold(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = segment(s)
	}
	return strings.Join(parts, "/")
}

// hfsIgnored mirrors the set of pkg/materialize, which Git's next_hfs_char
// skips.
func hfsIgnored(r rune) bool {
	return r >= 0x200c && r <= 0x200f || r >= 0x202a && r <= 0x202e || r >= 0x206a && r <= 0x206f || r == 0xfeff
}

type vector struct{ In, Folded string }

// vectorFile lists every single code point whose folded form differs from
// it, a fixed set of paths, and pseudo-random strings of bases, combining
// marks, Hangul jamo, and case-folded letters from a fixed seed.
func vectorFile() []byte {
	var cases []vector
	add := func(s string) { cases = append(cases, vector{In: s, Folded: fold(s)}) }
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if !utf8.ValidRune(r) || r == '/' {
			continue
		}
		if s := string(r); fold(s) != s {
			add(s)
		}
	}
	for _, s := range []string{
		"ᾀ", "ᾀ", "ᾀ", "Finance/Pay", "café/pay", "café/pay",
		"CAFÉ/PAY", ".claude/skills/pay./scripts/x.sh ", "a. . /b", "‌.git/HEAD", ".POD‌IUM/sync.lock",
		"straße", "STRASSE", "\u0130stanbul", "I\u0307stanbul", "i\u0307stanbul", "\u0131stanbul", "Istanbul", "a\u0130b", "aI\u0307b", "ai\u0307b", "i\u0323\u0307", "i\u0301\u0307", "I\u0307\u0301", "I\u0327\u0307", "i\u0307\u0307", "i\u0307\u0307\u0307", "\u0130\u0307", "I\u0307\u0307", "i\u0307\u0301\u0307", "\u0130", "I\u0307", "i\u0307", "a\u0307", "j\u0307", "\u0131\u0307", "\u13A0pay", "\uAB70pay", "\u13F0", "\u13F8", "ﬃx", "각", "각", "Dž", "ǅ",
	} {
		add(s)
	}
	pool := []rune{'a', 'A', 'e', 'E', 'o', 's', 'S', 0xDF, 0x130, 0x3A3, 0x3C2, 0x391, 0x1F00, 0x0300, 0x0301, 0x0302, 0x0308,
		0x0313, 0x0314, 0x0323, 0x0327, 0x0345, 0x0315, 0x031B, 0x05B0, 0x0E38, 0x1100, 0x1161, 0x11A8, 0xAC00, 0xAC01, 0x0CC6,
		0x0CC2, 0x0CD5, 0x0B47, 0x0B3E, 0x0B57, 0x1E63, 0x1E9E, 0x212B, 0x2126, 0xFB01, 0x0344, 0x0F73, 0x0F71, 0x0F72, 0x200D, '.', ' '}
	rng := rand.New(rand.NewPCG(17, 0))
	for range 4000 {
		n := 1 + rng.IntN(7)
		rs := make([]rune, n)
		for i := range rs {
			rs[i] = pool[rng.IntN(len(pool))]
		}
		add(string(rs))
	}
	var b bytes.Buffer
	b.WriteString("{\n \"description\": \"The folded form of spec §6.6 Output ownership: per path segment, the code points HFS+ ignores and the trailing dots and spaces removed, then NFC(casefold(NFD(x))) with the full case folding. Each case is [input, folded form]. Generated by tools/foldgen.\",\n")
	b.WriteString(" \"unicode_version\": \"" + pinnedVersion + "\",\n \"cases\": [\n")
	for i, c := range cases {
		line, err := json.Marshal([]string{c.In, c.Folded})
		must(err)
		b.WriteString("  ")
		b.Write(line)
		if i < len(cases)-1 {
			b.WriteByte(',')
		}
		b.WriteByte('\n')
	}
	b.WriteString(" ]\n}\n")
	return b.Bytes()
}
