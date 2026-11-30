package sync

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// laughs returns a body whose key holds twenty nested anchors, each a
// sequence of nine aliases to the one before, which expands to 9^20 scalars.
func laughs(key string) string {
	var b strings.Builder
	b.WriteString(key + ":\n  a0: &a0 [x, x, x, x, x, x, x, x, x]\n")
	for i := 1; i < 20; i++ {
		prev := "*a" + strconv.Itoa(i-1)
		b.WriteString("  a" + strconv.Itoa(i) + ": &a" + strconv.Itoa(i) + " [" + strings.Repeat(prev+", ", 8) + prev + "]\n")
	}
	return b.String()
}

// Spec: §7.5.2 (YAML anchors and aliases) — an anchor on a scalar, a
// mapping, or a sequence, an alias, a merge key that names an alias, and an
// anchor inside a profile or a target are refused with the line of the
// first one, at any depth. An anchor or alias character inside a comment or
// a quoted scalar is text and is not refused.
func TestParseStateYAML_RefusesAnchorsAndAliases(t *testing.T) {
	t.Parallel()
	refused := map[string]string{
		"anchor on a scalar":   "defaults:\n  registry: &r https://podium.acme.com\n",
		"anchor on a mapping":  "defaults: &d\n  registry: r\n",
		"anchor on a sequence": "profiles:\n  dev:\n    include: &i [a]\n",
		"alias of a scalar":    "x: &x 1\ny: *x\n",
		"merge key alias":      "base: &a {registry: r}\ndefaults:\n  <<: *a\n",
		"anchor in a profile":  "profiles:\n  dev:\n    include: [&p \"a/**\"]\n",
		"anchor in a target":   "targets:\n  - id: t\n    profile: &t dev\n",
		"alias to an encloser": "listing_budgets: &a {claude-code: {x: *a}}\n",
		"anchor in a lock":     "version: 2\nartifacts:\n  - &e {id: a}\n",
		"anchor on a key":      "&k defaults: {}\n",
		"deep anchor":          strings.Repeat("[", 200) + "&deep x" + strings.Repeat("]", 200) + "\n",
		"nested laughs":        laughs("listing_budgets"),
	}
	for name, body := range refused {
		_, err := parseStateYAML([]byte(body))
		if !errors.Is(err, ErrYAMLAnchor) {
			t.Errorf("%s: err = %v, want ErrYAMLAnchor", name, err)
			continue
		}
		if !strings.HasPrefix(err.Error(), "line ") {
			t.Errorf("%s: err = %v, want it to lead with the line", name, err)
		}
	}
	accepted := map[string]string{
		"comment":            "# defaults: &d {registry: r}\ndefaults:\n  registry: r # *alias &anchor\n",
		"quoted scalars":     "defaults:\n  registry: \"&r\"\n  harness: '*h'\nprofiles:\n  dev: {include: [\"&a/**\", '*x']}\n",
		"inline merge key":   "defaults:\n  <<: {registry: r}\n",
		"ampersand mid-word": "defaults:\n  registry: a&b*c\n",
		"empty":              "",
	}
	for name, body := range accepted {
		if _, err := parseStateYAML([]byte(body)); err != nil {
			t.Errorf("%s: err = %v, want the body accepted", name, err)
		}
	}
}

// Spec: §7.5.2 (YAML anchors and aliases) — the refusal names the first
// anchor or alias in document order and its line.
func TestParseStateYAML_NamesTheFirstAnchor(t *testing.T) {
	t.Parallel()
	_, err := parseStateYAML([]byte("defaults:\n  registry: r\nprofiles:\n  a: {include: [x]}\n  b: &b {include: [y]}\n  c: *b\n"))
	if err == nil || !strings.HasPrefix(err.Error(), "line 5: anchor &b: ") {
		t.Errorf("err = %v, want line 5 and anchor &b", err)
	}
	_, err = parseStateYAML([]byte("a: [x, *missing]\n"))
	if err == nil || errors.Is(err, ErrYAMLAnchor) {
		t.Errorf("an alias to no anchor: err = %v, want the parser's error", err)
	}
}

// Spec: §7.5.2 (YAML anchors and aliases), §4.7.11 (Machine file) — every
// Go reader of a sync.yaml refuses a file with nested aliases at once, so
// no reader expands them: the workspace reader, the explicit-path reader
// that the merged load and podium-mcp use, the save-as reader, the
// attestation block reader, the repeated-key and known-key checks, and the
// profile editor.
func TestReaders_RefuseAnchorsAtOnce(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"listing_budgets", "profiles", "targets", "x-unknown"} {
		body := laughs(key)
		ws := t.TempDir()
		if err := os.MkdirAll(filepath.Join(ws, ".podium"), 0o755); err != nil {
			t.Fatal(err)
		}
		path := ConfigPath(ws)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		checks := map[string]error{}
		_, checks["ReadConfig"] = ReadConfig(ws)
		_, checks["ReadConfigFile"] = ReadConfigFile(path)
		_, checks["readStateConfig"] = readStateConfig(ws)
		_, _, checks["LoadMergedConfig"] = LoadMergedConfig(ws, "")
		checks["CheckRepeatedKeys"] = CheckRepeatedKeys([]byte(body))
		checks["CheckKnownKeys"] = CheckKnownKeys([]byte(body))
		_, checks["editProfileYAML"] = editProfileYAML(ProfileEditOptions{Target: ws, Profile: "dev", AddInclude: []string{"b/**"}})
		for name, err := range checks {
			if !errors.Is(err, ErrYAMLAnchor) {
				t.Errorf("%s under %s: err = %v, want ErrYAMLAnchor", name, key, err)
			}
		}
		// The attestation reader leads with the consumer's code and the
		// file, and states the refusal.
		_, err := ReadAttestationBlock(path)
		for _, want := range []string{"config.attestation_policy_unavailable: " + path + ": line 2: anchor &a0: ", ErrYAMLAnchor.Error()} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("ReadAttestationBlock under %s: err = %v, want %q", key, err, want)
			}
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("the readers under %s took %v to refuse the file", key, d)
		}
		if got, _ := os.ReadFile(path); string(got) != body {
			t.Errorf("a refused reader under %s rewrote sync.yaml", key)
		}
	}
}

// Spec: §7.5.2 (YAML anchors and aliases) — the walk refuses an alias node
// that a caller built by hand, which a parsed document never reaches first.
func TestRefuseAnchors_AliasNode(t *testing.T) {
	t.Parallel()
	target := &yaml.Node{Kind: yaml.ScalarNode, Value: "x"}
	doc := &yaml.Node{Kind: yaml.SequenceNode, Content: []*yaml.Node{{Kind: yaml.AliasNode, Value: "a", Alias: target, Line: 4}}}
	err := refuseAnchors(doc)
	if !errors.Is(err, ErrYAMLAnchor) || !strings.HasPrefix(err.Error(), "line 4: alias *a: ") {
		t.Errorf("err = %v, want the alias refused with its line", err)
	}
}

// Spec: §7.5.3 — a lock that holds an anchor or an alias cannot be read.
func TestReadLock_RefusesAnchors(t *testing.T) {
	t.Parallel()
	target := t.TempDir()
	if err := os.MkdirAll(filepath.Join(target, ".podium"), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "version: 2\nartifacts:\n  - &e {id: a/b, materialized_path: a.md}\n  - *e\n"
	if err := os.WriteFile(LockFilePath(target), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	lock, err := ReadLock(target)
	if lock != nil || !errors.Is(err, ErrYAMLAnchor) || !strings.Contains(err.Error(), "line 3: anchor &e") {
		t.Fatalf("ReadLock = %+v, %v; want the anchor refused", lock, err)
	}
	if lock, err := readPriorLock(target); lock != nil || err != nil {
		t.Errorf("readPriorLock = %+v, %v; want the run to proceed with no prior lock", lock, err)
	}
}
