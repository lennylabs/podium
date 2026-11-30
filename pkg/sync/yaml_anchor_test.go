package sync

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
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
	// An override proceeds as if no prior lock existed and records its
	// toggle in a new lock that holds no anchor.
	res, err := Override(OverrideOptions{Target: target, Add: []string{"finance/x"}})
	if err != nil || len(res.Lock.Toggles.Add) != 1 {
		t.Fatalf("Override over an anchored lock = %+v, %v", res, err)
	}
	if got, _ := os.ReadFile(LockFilePath(target)); strings.ContainsAny(string(got), "&*") || !strings.Contains(string(got), "finance/x") {
		t.Errorf("the lock the override wrote:\n%s", got)
	}
}

// Spec: §7.5.2 (YAML anchors and aliases) — an anchor or alias in a later
// document refuses the file, and a later document that does not parse ends
// the check, as yaml.v3 stops reading the stream there.
func TestParseStateYAML_LaterDocuments(t *testing.T) {
	t.Parallel()
	const first = "defaults:\n  harness: none\n"
	for later, refused := range map[string]bool{
		"---\nx: &a [1]\ny: *a\n":       true,
		"---\nx: 1\n---\ny: &a 1\n":     true,
		"---\nx: [\n---\ny: &a 1\n":     false,
		"---\nx: *nope\n---\ny: &a 1\n": false,
		"---\nx: \"&a\"\n# ---\n":       false,
		"---\n---\n---\nz: |\n  ---\n":  false,
		"...\n---\nk: &late v\n":        true,
		"---\nx: 1\n...\n---\nk: *x\n":  false,
		"---\n- &a x\n":                 true,
		// yaml.v3 breaks lines on CR, NEL, LS, and PS as on LF, so a
		// document marker after any of them starts a later document.
		"x2: 1\r---\rx: &a 1\r":             true,
		"x2: 1\u0085---\u0085x: &a 1\u0085": true,
		"x2: 1\u2028---\u2028x: &a 1\u2028": true,
		"x2: 1\u2029---\u2029x: &a 1\u2029": true,
		"x2: 1\r\n---\r\nx: &a 1\r\n":       true,
	} {
		_, err := parseStateYAML([]byte(first + later))
		if refused != errors.Is(err, ErrYAMLAnchor) || !refused && err != nil {
			t.Errorf("%q: err = %v, want refused %v", later, err, refused)
		}
		if err := CheckRepeatedKeys([]byte(first + later)); refused != errors.Is(err, ErrYAMLAnchor) {
			t.Errorf("%q: CheckRepeatedKeys = %v, want refused %v", later, err, refused)
		}
	}
	for _, text := range []string{"defaults:\r  harness: none\r---\rx: &a 1\r", "x: 1\r---\ry: &a 1\r"} {
		if _, err := parseStateYAML([]byte(text)); !errors.Is(err, ErrYAMLAnchor) {
			t.Errorf("%q: err = %v, want the anchor refused", text, err)
		}
	}
}

// Spec: §7.5.2 (YAML anchors and aliases) — the later-document check holds
// one document at a time, so the heap it maps over a stream of 500,000
// documents stays a few megabytes, and an anchor after them is still found.
// A table of one yaml.Node per document marker, as the check sized it
// before, maps hundreds of megabytes here. The bound reads the heap that is
// mapped and not released (HeapSys minus HeapReleased) after the heap was
// returned to the system, which a peak of live memory raises and garbage
// collected along the way does not, so it holds after an earlier test grew
// the heap. The bound needs the collector to run during the check, so the
// test sets the GC percentage to 100 for its duration, whatever GOGC the
// environment sets (GOGC=off would map every document's garbage).
//
// The test reads the process heap, so it does not run in parallel.
func TestRefuseLaterAnchors_ManyDocumentsStream(t *testing.T) {
	prev := debug.SetGCPercent(100)
	t.Cleanup(func() { debug.SetGCPercent(prev) })
	const docs = 500_000
	data := []byte("defaults: {}\n" + strings.Repeat("---\n", docs) + "x: &a 1\n")
	var before, after runtime.MemStats
	runtime.GC()
	debug.FreeOSMemory()
	runtime.ReadMemStats(&before)
	err := refuseLaterAnchors(data)
	runtime.ReadMemStats(&after)
	if !errors.Is(err, ErrYAMLAnchor) {
		t.Fatalf("an anchor after %d empty documents: %v", docs, err)
	}
	mapped := func(m runtime.MemStats) int64 { return int64(m.HeapSys) - int64(m.HeapReleased) }
	if grew := mapped(after) - mapped(before); grew > 48<<20 {
		t.Errorf("the check over %d documents mapped %d more bytes of heap; want one document held at a time", docs, grew)
	}
}

// Spec: §7.5.2 — a sync.yaml that exists and cannot be read does not load:
// ReadConfigFile returns a *ConfigFileError that names the file, and an
// absent file is no file.
func TestReadConfigFile_Unreadable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if cfg, err := ReadConfigFile(filepath.Join(dir, "absent.yaml")); cfg != nil || err != nil {
		t.Fatalf("absent file = %+v, %v", cfg, err)
	}
	asDir := filepath.Join(dir, "sync.yaml")
	if err := os.Mkdir(asDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := ReadConfigFile(asDir)
	var fe *ConfigFileError
	if !errors.As(err, &fe) || fe.Path != asDir || !strings.HasPrefix(err.Error(), asDir+": cannot read the file: ") {
		t.Fatalf("a directory at the path: %v", err)
	}
	if os.Geteuid() == 0 || runtime.GOOS == "windows" {
		return // root, and Windows, read a file of mode 0
	}
	locked := filepath.Join(dir, "locked.yaml")
	if err := os.WriteFile(locked, []byte("defaults: {}\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadConfigFile(locked); !errors.As(err, &fe) || !errors.Is(err, fs.ErrPermission) {
		t.Errorf("a file the process may not read: %v", err)
	}
}
