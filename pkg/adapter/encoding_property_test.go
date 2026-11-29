package adapter

import (
	"math/rand"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
	"gopkg.in/yaml.v3"

	"github.com/lennylabs/podium/pkg/manifest"
)

// hostile holds the fragments the property test draws from: line breaks,
// YAML and TOML indicators, frontmatter delimiters, escapes, and control and
// non-printable code points.
var hostile = []string{"\n", "\r", "\r\n", "\u0085", " ", " ", "\ufeff", "￾", "￿",
	"---", "...", "\"", "\\", "'", "\"\"\"", "\"\"", "#", ":", ": ", "- ", "*a", "&a", "!!str", "!tag", "?", "|", ">",
	"%YAML", "{", "}", "[", "]", ",", "\t", "\x00", "\x01", "\x1b", "\x7f", "\u0080", "\u009f", "é", "😀", "\U000E0001",
	"\\u0041", "\\n", "\\x41", "${x}", " ", "\v", "\f", "\b", "\a", "퟿", "", "\U0010FFFF"}

// randStr returns a random valid UTF-8 string built from hostile fragments,
// random code points, and ASCII letters.
func randStr(r *rand.Rand) string {
	var b strings.Builder
	n := r.Intn(12)
	for i := 0; i < n; i++ {
		switch r.Intn(3) {
		case 0:
			b.WriteString(hostile[r.Intn(len(hostile))])
		case 1:
			b.WriteRune(rune(r.Intn(0x110000)))
		default:
			b.WriteByte(byte('a' + r.Intn(26)))
		}
	}
	s := b.String()
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "?")
	}
	return s
}

// Spec: §6.7 (Encoding) — for random hostile strings, yamlDoubleQuote (as a
// frontmatter value and through the frontmatter splitter), strconv.Quote (the
// when_to_use value), tomlKey, tomlBasic, and tomlMultiline each decode back
// to the input as one key or one value beside another key.
func TestEncodingProperty_RoundTrip(t *testing.T) {
	t.Parallel()
	iterations := 200000
	if testing.Short() {
		iterations = 20000
	}
	r := rand.New(rand.NewSource(270))
	for i := 0; i < iterations; i++ {
		s := randStr(r)
		// Surrogates are not representable; Go's string conversion replaced them already.
		// YAML double-quoted through yaml.v3, as a frontmatter value next to another key.
		doc := "a: " + yamlDoubleQuote(s) + "\nb: x\n"
		var m map[string]any
		if err := yaml.Unmarshal([]byte(doc), &m); err != nil {
			t.Fatalf("yaml decode %q: %v\n%s", s, err, doc)
		}
		if m["a"] != s || m["b"] != "x" || len(m) != 2 {
			t.Fatalf("yaml round trip %q -> %#v", s, m)
		}
		// Through the frontmatter splitter.
		full := "---\nk: " + yamlDoubleQuote(s) + "\n---\nbody\n"
		fm, body, err := manifest.SplitFrontmatter([]byte(full))
		if err != nil || string(body) != "body\n" && string(body) != "body" && strings.TrimSpace(string(body)) != "body" {
			t.Fatalf("split %q: %v body=%q", s, err, body)
		}
		var m2 map[string]any
		if err := yaml.Unmarshal(fm, &m2); err != nil || m2["k"] != s {
			t.Fatalf("split yaml %q: %v %#v", s, err, m2)
		}
		// when_to_use uses strconv.Quote.
		var m3 map[string]any
		if err := yaml.Unmarshal([]byte("w: "+strconv.Quote(s)+"\n"), &m3); err != nil || m3["w"] != s {
			t.Errorf("strconv.Quote yaml %q -> %#v err=%v", s, m3["w"], err)
		}
		// TOML basic, key, multiline.
		td := "[t." + tomlKey(s) + "]\nv = " + tomlBasic(s) + "\nm = " + tomlMultiline(s) + "\n[other]\nz = 1\n"
		var tm map[string]any
		if _, err := toml.Decode(td, &tm); err != nil {
			if s == "" { // empty key: quoted "" is legal TOML
				t.Fatalf("toml empty key: %v\n%s", err, td)
			}
			t.Fatalf("toml decode %q: %v\n%s", s, err, td)
		}
		tt := tm["t"].(map[string]any)
		ent, ok := tt[s].(map[string]any)
		if !ok || len(tt) != 1 || len(tm) != 2 {
			t.Fatalf("toml key %q -> %#v", s, tm)
		}
		if ent["v"] != s || ent["m"] != s+"\n" {
			t.Fatalf("toml value %q -> v=%q m=%q", s, ent["v"], ent["m"])
		}
	}
}
