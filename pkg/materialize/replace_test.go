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

// Spec: §6.6 (Shared files) — the single-artifact write that podium-mcp
// uses removes no entry other than the loaded artifact's own: another ID's
// Podium-owned entry and its index member stay. The replacement of §6.6.1
// runs on the fragments of a sync (WithoutUnits), never in this write.
func TestWriteKeeping_KeepsAnotherIDsEntry(t *testing.T) {
	dest := t.TempDir()
	if err := Write(dest, []adapter.File{mcpFragment("dev/db", "@acme/dev-db")}); err != nil {
		t.Fatal(err)
	}
	if err := WriteKeeping(dest, []adapter.File{mcpFragment("ops/db", "@acme/ops-db")}, func(id string) bool { return id != "ops/db" }); err != nil {
		t.Fatal(err)
	}
	if idx := IndexedEntries([]byte(readString(t, filepath.Join(dest, ".mcp.json")))); len(idx["dev/db"]) == 0 || len(idx["ops/db"]) == 0 {
		t.Fatalf("index = %v", idx)
	}
}

// Spec: §6.6.1 (Contested units), §6.7 (Conformance test suite) — the
// fragments a sync writes after WithoutUnits removed the replaced ID's entry
// leave .mcp.json with the greatest ID's server alone and one index member,
// beside the operator's entry, and .codex/config.toml with one
// [mcp_servers.db] table that parses, beside another block and the
// operator's key.
func TestWithoutUnits_SyncFragmentsWriteOneEntry(t *testing.T) {
	dest := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dest, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	for rel, body := range map[string]string{".mcp.json": `{"mcpServers":{"mine":{"command":"x"}}}`, ".codex/config.toml": "model = \"o3\"\n"} {
		if err := os.WriteFile(filepath.Join(dest, rel), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	lost := []Unit{{Kind: UnitEntry, Path: ".mcp.json", Entry: "mcpServers.db"}, {Kind: UnitEntry, Path: ".codex/config.toml", Entry: "mcp_servers.db"}}
	devFiles := []adapter.File{mcpFragment("dev/db", "@acme/dev-db"), codexFragment("dev/db", "@acme/dev-db")}
	devFiles, _, _ = WithoutUnits(devFiles, nil, lost)
	other := adapter.File{Path: ".codex/config.toml", Op: adapter.OpInject, Key: "dev/cache", Content: []byte("[mcp_servers.cache]\ncommand = \"c\"\n")}
	files := append(devFiles, other, mcpFragment("ops/db", "@acme/ops-db"), codexFragment("ops/db", "@acme/ops-db"))
	if err := Write(dest, files); err != nil {
		t.Fatal(err)
	}
	got := readString(t, filepath.Join(dest, ".mcp.json"))
	if strings.Contains(got, "dev-db") || !strings.Contains(got, "ops-db") || strings.Contains(got, "dev/db") || !strings.Contains(got, `"mine"`) {
		t.Fatalf(".mcp.json = %s", got)
	}
	b := readString(t, filepath.Join(dest, ".codex/config.toml"))
	var doc map[string]any
	if _, err := toml.Decode(b, &doc); err != nil {
		t.Fatalf("config.toml does not parse: %v\n%s", err, b)
	}
	if strings.Contains(b, "dev-db") || !strings.Contains(b, "ops-db") || !strings.Contains(b, "mcp_servers.cache") || !strings.Contains(b, `model = "o3"`) {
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
// named entries are all lost. A JSON fragment and a TOML block that also
// carry an entry the ID keeps lose only the lost entry, with its index
// member, and a fragment with no named entry and the other files stay.
func TestWithoutUnits(t *testing.T) {
	two := adapter.File{Path: "x.json", Op: adapter.OpMergeJSON,
		Content: []byte(`{"m":{"a":{},"b":{}},"x-podium":{"p/a":["m","a"],"p/b":["m","b"]}}`)}
	hook := adapter.File{Path: "settings.json", Op: adapter.OpMergeJSON, Content: []byte(`{"hooks":{}}`)}
	block := adapter.File{Path: "c.toml", Op: adapter.OpInject, Key: "p", Content: []byte("[t.a]\nx = 1\n[t.b]\ny = 2\n")}
	files := []adapter.File{
		{Path: "agents/x.md", Op: adapter.OpWrite},
		{Path: "skills/s/SKILL.md", Op: adapter.OpWrite},
		{Path: "skills/s/scripts/a.sh", Op: adapter.OpWrite},
		{Path: "keep.md", Op: adapter.OpWrite},
		mcpFragment("p/db", "x"),
		two, hook, block,
	}
	units := OutputUnits("p", files, adapter.Units{Dirs: []string{"skills/s"}, Entries: adapter.NamedEntries(files)})
	lost := []Unit{
		{Kind: UnitFile, Path: "Agents/X.md"},
		{Kind: UnitDirectory, Path: "skills/s"},
		{Kind: UnitEntry, Path: ".mcp.json", Entry: "mcpServers.db"},
		{Kind: UnitEntry, Path: "x.json", Entry: "m.a"},
		{Kind: UnitEntry, Path: "c.toml", Entry: "t.a"},
	}
	keptFiles, keptUnits, whole := WithoutUnits(files, units, lost)
	if len(whole) != 0 {
		t.Fatalf("whole = %v", whole)
	}
	var paths []string
	for _, f := range keptFiles {
		paths = append(paths, f.Path)
	}
	if !slices.Equal(paths, []string{"keep.md", "x.json", "settings.json", "c.toml"}) {
		t.Fatalf("files = %v", paths)
	}
	if got := string(keptFiles[1].Content); got != `{"m":{"b":{}},"x-podium":{"p/b":["m","b"]}}` {
		t.Fatalf("x.json fragment = %s", got)
	}
	if got := string(keptFiles[2].Content); got != `{"hooks":{}}` {
		t.Fatalf("a fragment with no named entry changed: %s", got)
	}
	var doc map[string]map[string]any
	if _, err := toml.Decode(string(keptFiles[3].Content), &doc); err != nil || len(doc["t"]) != 1 || doc["t"]["b"] == nil {
		t.Fatalf("c.toml block = %s (%v)", keptFiles[3].Content, err)
	}
	if got := unitStrings(keptUnits); !slices.Equal(got, []string{"keep.md", "m.b in x.json", "t.b in c.toml"}) {
		t.Fatalf("units = %v", got)
	}
}

// Spec: §6.6.1 (Contested units), §6.7 (Conformance test suite) — a TOML
// block that keeps a table beside the lost one loses the text of the lost
// table and its subtable alone: the kept table keeps its own header and its
// comment, and no parent [mcp_servers] header is added, so the block injects
// into a file that already declares [mcp_servers], and two such blocks
// inject into one file, and the file parses. A cut that a table header
// inside a multi-line string would mislead leaves out the whole block.
func TestWithoutUnits_PartialTOMLBlockKeepsItsText(t *testing.T) {
	lost := map[string]bool{Unit{Kind: UnitEntry, Path: ".codex/config.toml", Entry: "mcp_servers.db"}.key(): true}
	block := func(key, other string) adapter.File {
		return adapter.File{Path: ".codex/config.toml", Op: adapter.OpInject, Key: key, Content: []byte(
			"[mcp_servers.db]\ncommand = \"npx\"\n[mcp_servers.db.env]\nX = \"1\"\n# the " + other + " server\n[mcp_servers." + other + "]\ncommand = \"uvx\"\n")}
	}
	a, keepA, _ := withoutEntries(block("dev/a", "alpha"), lost)
	b, keepB, _ := withoutEntries(block("dev/b", "beta"), lost)
	if !keepA || !keepB || string(a.Content) != "# the alpha server\n[mcp_servers.alpha]\ncommand = \"uvx\"\n" {
		t.Fatalf("block = %q (%v, %v)", a.Content, keepA, keepB)
	}
	dest := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dest, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	base := "model = \"o3\"\n\n[mcp_servers]\n\n[mcp_servers.github]\ncommand = \"gh\"\n"
	if err := os.WriteFile(filepath.Join(dest, ".codex/config.toml"), []byte(base), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Write(dest, []adapter.File{a, b}); err != nil {
		t.Fatal(err)
	}
	got := readString(t, filepath.Join(dest, ".codex/config.toml"))
	var doc struct {
		MCPServers map[string]any `toml:"mcp_servers"`
	}
	if _, err := toml.Decode(got, &doc); err != nil {
		t.Fatalf("config.toml does not parse: %v\n%s", err, got)
	}
	if len(doc.MCPServers) != 3 || doc.MCPServers["db"] != nil || !strings.Contains(got, "# the beta server") {
		t.Fatalf("config.toml = %s", got)
	}
	tricky := adapter.File{Path: ".codex/config.toml", Op: adapter.OpInject, Key: "dev/c", Content: []byte(
		"[mcp_servers.other]\ncommand = \"\"\"\n[mcp_servers.db]\n\"\"\"\n[mcp_servers.db]\ncommand = \"npx\"\n")}
	if _, keep, whole := withoutEntries(tricky, lost); keep || !whole {
		t.Fatalf("a misled cut: keep %v whole %v", keep, whole)
	}
}

// Spec: §13.11.3, §6.6.1 (Output units) — BlockEntries names the tables of
// the block of one ID and nothing for an ID with no block in the file.
func TestBlockEntries(t *testing.T) {
	doc := []byte("# podium:begin:srv/a\n[mcp_servers.a]\ncommand = \"a\"\n# podium:end:srv/a\n")
	if got := BlockEntries(doc, "c.toml", "srv/a"); len(got) != 1 || !slices.Equal(got[0].Name, []string{"mcp_servers", "a"}) {
		t.Fatalf("srv/a = %+v", got)
	}
	if got := BlockEntries(doc, "c.toml", "srv/b"); got != nil {
		t.Fatalf("srv/b = %+v", got)
	}
}

// Spec: §6.6.1 (Contested units), §6.6.2 (Content) — WithoutUnits leaves
// out a TOML block whose lost table the text cut cannot separate from a
// kept one, reports its path, and drops the kept entry from the units, so
// the output record lists no entry the file does not hold.
func TestWithoutUnits_WholeBlockDropsKeptEntries(t *testing.T) {
	files := []adapter.File{{Path: ".codex/config.toml", Op: adapter.OpInject, Key: "dev/x",
		Content: []byte("[mcp_servers]\ndb.command = \"npx\"\nkeep.command = \"uvx\"\n")}}
	units := OutputUnits("dev/x", files, adapter.Units{Entries: adapter.NamedEntries(files)})
	if len(units) != 2 {
		t.Fatalf("units = %+v", units)
	}
	keptFiles, keptUnits, whole := WithoutUnits(files, units, []Unit{{Kind: UnitEntry, Path: ".codex/config.toml", Entry: "mcp_servers.db"}})
	if len(keptFiles) != 0 || len(keptUnits) != 0 || !slices.Equal(whole, []string{".codex/config.toml"}) {
		t.Fatalf("files %+v units %+v whole %v", keptFiles, keptUnits, whole)
	}
}

// Spec: §4.2 (Artifact IDs in command output) — the replacement warning and
// the whole-block warning write each ID under the §4.2 rule, so an ID that
// holds a line feed or a Cf character is a double-quoted string and the
// warning stays on one line, and an ordinary ID is written as itself.
func TestReplacementWarningsQuoteIDs(t *testing.T) {
	r := Replacement{ID: "ops/\u200bx", Replaced: []string{"dev/a\nb", "dev/c"}, Unit: Unit{Kind: UnitFile, Path: "agents/x.md"}}
	got := r.Failure().Error()
	want := `materialize.output_conflict (file): "ops/\u200bx" replaces the output of "dev/a\nb", dev/c at agents/x.md`
	if got != want {
		t.Fatalf("replacement = %q\nwant %q", got, want)
	}
	got = WholeBlockFailure("dev/a\nb", ".codex/config.toml").Error()
	if strings.Contains(got, "\n") || !strings.Contains(got, `"dev/a\nb" loses its whole block`) {
		t.Fatalf("whole block = %q", got)
	}
}
