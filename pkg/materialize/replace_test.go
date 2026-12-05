package materialize

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/lennylabs/podium/pkg/adapter"
	"github.com/lennylabs/podium/pkg/attest"
)

// mcpFragment is the claude-code fragment of an mcp-server id whose entry
// key is db.
func mcpFragment(id, pkg string) adapter.File {
	return adapter.File{Path: ".mcp.json", Op: adapter.OpMergeJSON,
		Content: []byte(`{"mcpServers":{"db":{"command":"npx","args":["` + pkg + `"]}},"x-podium":{"` + id + `":["mcpServers","db"]}}`)}
}

// codexFragment is the codex inject block of an mcp-server id whose table
// is [mcp_servers.db].
func codexFragment(id, pkg string) adapter.File {
	return adapter.File{Path: ".codex/config.toml", Op: adapter.OpInject, Key: id,
		Content: []byte("[mcp_servers.db]\ncommand = \"npx\"\nargs = [\"" + pkg + "\"]\n")}
}

// Spec: §6.6.1 (Contested units), §6.7 (Config-merge) — a fragment whose
// named entry another ID's Podium-owned entry holds replaces that entry
// whole: the args are not concatenated and the index keeps one member. The
// operator's own entry beside it stays.
func TestMergeJSON_NamedEntryReplacedWhole(t *testing.T) {
	dest := t.TempDir()
	if err := os.WriteFile(filepath.Join(dest, ".mcp.json"), []byte(`{"mcpServers":{"mine":{"command":"x"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Write(dest, []adapter.File{mcpFragment("dev/db", "@acme/dev-db"), mcpFragment("ops/db", "@acme/ops-db")}); err != nil {
		t.Fatal(err)
	}
	got := readString(t, filepath.Join(dest, ".mcp.json"))
	if strings.Contains(got, "dev-db") || !strings.Contains(got, "ops-db") || strings.Contains(got, "dev/db") || !strings.Contains(got, `"mine"`) {
		t.Fatalf(".mcp.json = %s", got)
	}
}

// Spec: §6.6.1 (Contested units), §6.7 (Config-merge) — the single-artifact
// write that podium-mcp uses keeps the entries of other IDs, and a load
// whose entry another ID holds replaces that entry whole rather than
// merging into it.
func TestWriteKeeping_NamedEntryReplacedWhole(t *testing.T) {
	dest := t.TempDir()
	if err := Write(dest, []adapter.File{mcpFragment("dev/db", "@acme/dev-db")}); err != nil {
		t.Fatal(err)
	}
	if err := WriteKeeping(dest, []adapter.File{mcpFragment("ops/db", "@acme/ops-db")}, func(id string) bool { return id != "ops/db" }); err != nil {
		t.Fatal(err)
	}
	got := readString(t, filepath.Join(dest, ".mcp.json"))
	if strings.Contains(got, "dev-db") || strings.Count(got, "ops-db") != 1 || strings.Contains(got, "dev/db") {
		t.Fatalf(".mcp.json = %s", got)
	}
}

// Spec: §6.6.1 (Contested units), §6.7 (Conformance test suite) — an inject
// block that defines a table another ID's block defines replaces that block,
// so .codex/config.toml defines [mcp_servers.db] once and parses. A block of
// another table and the operator's table stay.
func TestInject_NamedTableReplacedWhole(t *testing.T) {
	dest := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dest, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, ".codex/config.toml"), []byte("model = \"o3\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := adapter.File{Path: ".codex/config.toml", Op: adapter.OpInject, Key: "dev/cache",
		Content: []byte("[mcp_servers.cache]\ncommand = \"c\"\n")}
	if err := Write(dest, []adapter.File{codexFragment("dev/db", "@acme/dev-db"), other, codexFragment("ops/db", "@acme/ops-db")}); err != nil {
		t.Fatal(err)
	}
	b := readString(t, filepath.Join(dest, ".codex/config.toml"))
	var doc map[string]any
	if _, err := toml.Decode(b, &doc); err != nil {
		t.Fatalf("config.toml does not parse: %v\n%s", err, b)
	}
	if strings.Contains(b, "dev-db") || strings.Contains(b, "podium:begin:dev/db") || !strings.Contains(b, "ops-db") ||
		!strings.Contains(b, "mcp_servers.cache") || !strings.Contains(b, `model = "o3"`) {
		t.Fatalf("config.toml = %s", b)
	}
}

// ruleParty is a party of one rule with units of the given kinds and paths.
func ruleParty(id, rule string, units ...Unit) Party {
	return Party{ID: id, Rule: rule, Mode: attest.ModeNone, Units: units}
}

// Spec: §6.6.1 (Contested units) — IDs of one rule that write one unit form
// a group whose greatest ID keeps the unit; a chain through one ID is one
// group, a file inside the directory of another ID loses to a greater
// owner and takes the directory from a lesser one, IDs of different rules
// whose stricter mode is warn or none are written as without the rule and
// replaced the same way, an ID under require replaces nothing of an ID under
// another rule, and a file inside a directory of its own ID is covered by
// that directory.
func TestReplace_Groups(t *testing.T) {
	file := func(p string) Unit { return Unit{Kind: UnitFile, Path: p} }
	dir := func(p string) Unit { return Unit{Kind: UnitDirectory, Path: p} }
	out := Replace([]Party{
		ruleParty("a/x", "r", file("f.md")),
		ruleParty("b/x", "r", file("F.md")),
		ruleParty("c/x", "r", file("f.md")),
		ruleParty("d/s", "r", dir("skills/s"), file("skills/s/SKILL.md")),
		ruleParty("e/s", "r", file("skills/s/extra.md")),
		ruleParty("f/t", "r", file("skills/t/extra.md")),
		ruleParty("g/t", "r", dir("skills/t"), file("skills/t/SKILL.md")),
		{ID: "h/u", Rule: "r1", Mode: attest.ModeRequire, Units: []Unit{file("u.md")}},
		{ID: "i/u", Rule: "r2", Mode: attest.ModeRequire, Units: []Unit{file("u.md")}},
		{ID: "j/v", Rule: "warn", Mode: attest.ModeWarn, Units: []Unit{file("v.md")}},
		{ID: "k/v", Rule: "none", Mode: attest.ModeNone, Units: []Unit{file("v.md")}},
		{ID: "l/w", Rule: "none1", Mode: attest.ModeNone, Units: []Unit{file("w.md")}},
		{ID: "m/w", Rule: "none2", Mode: attest.ModeNone, Units: []Unit{file("w.md")}},
	})
	got := map[string]string{}
	for _, r := range out.Units {
		got[r.Unit.String()] = r.ID + " over " + strings.Join(r.Replaced, ",")
	}
	want := map[string]string{
		"f.md":              "c/x over a/x,b/x",
		"skills/s/extra.md": "e/s over d/s",
		"skills/t/":         "g/t over f/t",
		"v.md":              "k/v over j/v",
		"w.md":              "m/w over l/w",
	}
	if len(got) != len(want) {
		t.Fatalf("replacements = %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("replacements = %v, want %v", got, want)
		}
	}
	if !slices.Equal(unitStrings(out.Lost["d/s"]), []string{"skills/s/"}) || !slices.Equal(unitStrings(out.Lost["f/t"]), []string{"skills/t/extra.md"}) {
		t.Fatalf("lost = %v", out.Lost)
	}
	if _, ok := out.Lost["h/u"]; ok {
		t.Fatal("an ID under another require rule replaced h/u")
	}
	// The units are in folded key order: directories, then files by path.
	if r := out.Units[1]; r.Failure().Constraint != attest.ConstraintFile || !strings.Contains(r.Failure().Error(), "c/x replaces the output of a/x, b/x at f.md") {
		t.Fatalf("failure = %v", r.Failure())
	}
}

// unitStrings names each unit.
func unitStrings(us []Unit) []string {
	out := make([]string, len(us))
	for i, u := range us {
		out[i] = u.String()
	}
	return out
}

// Spec: §6.6.1 (Contested units), §6.6.2 — WithoutUnits drops the file of a
// lost file unit, every file inside a lost directory, and a fragment whose
// named entries are all lost, and keeps a fragment that also carries an
// entry the ID keeps, a fragment with no named entry, and the other files.
func TestWithoutUnits(t *testing.T) {
	two := adapter.File{Path: "x.json", Op: adapter.OpMergeJSON,
		Content: []byte(`{"m":{"a":{},"b":{}},"x-podium":{"p/a":["m","a"],"p/b":["m","b"]}}`)}
	hook := adapter.File{Path: "settings.json", Op: adapter.OpMergeJSON, Content: []byte(`{"hooks":{}}`)}
	files := []adapter.File{
		{Path: "agents/x.md", Op: adapter.OpWrite},
		{Path: "skills/s/SKILL.md", Op: adapter.OpWrite},
		{Path: "skills/s/scripts/a.sh", Op: adapter.OpWrite},
		{Path: "keep.md", Op: adapter.OpWrite},
		mcpFragment("p/db", "x"),
		two, hook,
	}
	units := OutputUnits("p", files, adapter.Units{Dirs: []string{"skills/s"}, Entries: adapter.NamedEntries(files)})
	lost := []Unit{
		{Kind: UnitFile, Path: "Agents/X.md"},
		{Kind: UnitDirectory, Path: "skills/s"},
		{Kind: UnitEntry, Path: ".mcp.json", Entry: "mcpServers.db"},
		{Kind: UnitEntry, Path: "x.json", Entry: "m.a"},
	}
	keptFiles, keptUnits := WithoutUnits(files, units, lost)
	var paths []string
	for _, f := range keptFiles {
		paths = append(paths, f.Path)
	}
	if !slices.Equal(paths, []string{"keep.md", "x.json", "settings.json"}) {
		t.Fatalf("files = %v", paths)
	}
	if got := unitStrings(keptUnits); !slices.Equal(got, []string{"keep.md", "m.b in x.json"}) {
		t.Fatalf("units = %v", got)
	}
}
