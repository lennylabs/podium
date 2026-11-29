package materialize

import (
	"errors"
	"testing"

	"github.com/lennylabs/podium/pkg/adapter"
	"github.com/lennylabs/podium/pkg/attest"
)

const (
	req  = attest.ModeRequire
	warn = attest.ModeWarn
	none = attest.ModeNone
)

func fileUnit(id, p string) Unit { return Unit{Kind: UnitFile, Path: p, ID: id} }
func dirUnit(id, p string) Unit  { return Unit{Kind: UnitDirectory, Path: p, ID: id} }

// party builds a run party whose rule is its own ID.
func party(id string, m attest.Mode, units ...Unit) Party {
	return Party{ID: id, Mode: m, Rule: id, Units: units}
}

// Spec: §6.6 (Contested units) — the outcome of a contest over each pair of
// modes, in one run at a destination that holds neither ID: an ID under
// require keeps the unit against a less strict mode, two require IDs are
// both skipped, a stricter mode of warn is a warning, and none against none
// is nothing. The order of the parties changes nothing.
func TestCompare_ModePairs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a, b    attest.Mode
		skipped []string
		warned  bool
	}{
		{req, none, []string{"b"}, false},
		{req, warn, []string{"b"}, false},
		{none, req, []string{"a"}, false},
		{req, req, []string{"a", "b"}, false},
		{warn, none, nil, true},
		{warn, warn, nil, true},
		{none, none, nil, false},
	} {
		for _, order := range [][2]int{{0, 1}, {1, 0}} {
			ps := []Party{party("a", tc.a, fileUnit("a", "x/SKILL.md")), party("b", tc.b, fileUnit("b", "X/skill.md"))}
			out := Compare(Comparison{Run: []Party{ps[order[0]], ps[order[1]]}})
			if len(out.Skipped) != len(tc.skipped) || (len(out.Warnings) > 0) != tc.warned {
				t.Errorf("%s/%s: skipped %v warnings %v", tc.a, tc.b, out.Skipped, out.Warnings)
			}
			for _, id := range tc.skipped {
				if c, ok := out.Skipped[id]; !ok || c.Constraint != attest.ConstraintFile {
					t.Errorf("%s/%s: %s not skipped with file: %+v", tc.a, tc.b, id, out.Skipped)
				}
			}
		}
	}
	same := []Party{{ID: "a", Mode: req, Rule: "r", Units: []Unit{fileUnit("a", "f")}}, {ID: "b", Mode: req, Rule: "r", Units: []Unit{fileUnit("b", "f")}}}
	if out := Compare(Comparison{Run: same}); len(out.Skipped) != 0 {
		t.Errorf("two IDs of one rule contest nothing: %+v", out.Skipped)
	}
	if out := Compare(Comparison{Run: same, Render: true}); len(out.Failures) != 1 {
		t.Errorf("a render fails two IDs of one rule: %+v", out.Failures)
	}
}

// Spec: §6.6 (Contested units) — holders decide between require IDs and a
// require ID takes a unit from a holder under none, which is displaced; a
// blocked record claims nothing, takes nothing, and blocks its units.
func TestCompare_Holders(t *testing.T) {
	t.Parallel()
	resolve := func(m map[string]attest.Mode) Resolver {
		return func(id string) (attest.Mode, string) { return m[id], id }
	}
	held := []Unit{dirUnit("h", "skills/pay"), fileUnit("h", "skills/pay/SKILL.md")}
	newcomer := party("n", req, dirUnit("n", "skills/pay"))
	// A require holder keeps the unit; the require newcomer is skipped.
	out := Compare(Comparison{Run: []Party{newcomer}, Record: held, Resolve: resolve(map[string]attest.Mode{"h": req})})
	if _, ok := out.Skipped["n"]; !ok || len(out.Displaced) != 0 {
		t.Fatalf("require holder: %+v", out)
	}
	// A holder under none is displaced by a require newcomer.
	out = Compare(Comparison{Run: []Party{newcomer}, Record: held, Resolve: resolve(map[string]attest.Mode{"h": none})})
	if len(out.Skipped) != 0 || out.Displaced["h"].Other != "n" {
		t.Fatalf("none holder: %+v", out)
	}
	// A require holder rewritten in the run keeps its unit against a
	// require newcomer.
	out = Compare(Comparison{Run: []Party{party("h", req, held...), newcomer}, Record: held, Resolve: resolve(nil)})
	if _, ok := out.Skipped["n"]; !ok || len(out.Skipped) != 1 {
		t.Fatalf("holder in the run: %+v", out)
	}
	// A reserved unit counts as present.
	reserved := []Unit{{Kind: UnitDirectory, Path: "skills/pay", ID: "h", Reserved: true}}
	out = Compare(Comparison{Run: []Party{party("n", none, fileUnit("n", "skills/pay/x.sh"))}, Record: reserved, Resolve: resolve(map[string]attest.Mode{"h": req})})
	if c := out.Skipped["n"]; c.Constraint != attest.ConstraintDirectory {
		t.Fatalf("reserved: %+v", out)
	}
	// A blocked record blocks a none ID, displaces no holder, and is not
	// itself listed as skipped.
	blocked := Party{ID: "b", Mode: req, Rule: "b", Units: []Unit{dirUnit("b", "skills/pay")}, Blocked: true}
	out = Compare(Comparison{Run: []Party{blocked, party("n", none, dirUnit("n", "skills/pay"))}, Record: held, Resolve: resolve(map[string]attest.Mode{"h": none})})
	if _, ok := out.Skipped["n"]; !ok || len(out.Displaced) != 0 || len(out.Skipped) != 1 {
		t.Fatalf("blocked: %+v", out)
	}
	// Records of IDs outside the run contest nothing among themselves.
	out = Compare(Comparison{Record: append(held, fileUnit("z", "skills/pay/SKILL.md")), Resolve: resolve(map[string]attest.Mode{"h": req})})
	if len(out.Skipped)+len(out.Displaced) != 0 {
		t.Fatalf("record alone: %+v", out)
	}
	// No resolver resolves a holder to none.
	out = Compare(Comparison{Run: []Party{newcomer}, Record: held})
	if out.Displaced["h"].Other != "n" {
		t.Fatalf("no resolver: %+v", out)
	}
}

// Spec: §6.6 (Contested units) — a file belongs to the innermost owned
// directory that contains it, so a nested artifact owns a directory inside
// the directory of the artifact that contains it, and a file written at a
// path that another output uses as a directory contests it. Named entries
// contest when the file and the name fold to one value.
func TestCompare_UnitKinds(t *testing.T) {
	t.Parallel()
	nested := []Party{
		party("a", req, dirUnit("a", "a"), fileUnit("a", "a/ARTIFACT.md")),
		party("a/b", none, dirUnit("a/b", "a/b"), fileUnit("a/b", "a/b/ARTIFACT.md")),
	}
	if out := Compare(Comparison{Run: nested}); len(out.Skipped) != 0 {
		t.Errorf("a nested artifact contests nothing: %+v", out.Skipped)
	}
	intruder := append(nested, party("x", none, fileUnit("x", "A/c.txt")))
	if out := Compare(Comparison{Run: intruder}); out.Skipped["x"].Constraint != attest.ConstraintDirectory {
		t.Errorf("a file inside another ID's directory: %+v", out.Skipped)
	}
	inner := []Party{party("a", none, dirUnit("a", "a"), fileUnit("a", "a/b/x")), party("a/b", req, dirUnit("a/b", "a/b"))}
	if out := Compare(Comparison{Run: inner}); out.Skipped["a"].Constraint != attest.ConstraintDirectory {
		t.Errorf("a file inside a nested artifact's directory: %+v", out.Skipped)
	}
	prefix := []Party{party("a", req, fileUnit("a", "x/y/z")), party("b", none, fileUnit("b", "X/Y"))}
	if out := Compare(Comparison{Run: prefix}); out.Skipped["b"].Constraint != attest.ConstraintDirectory {
		t.Errorf("a file at a directory's path: %+v", out.Skipped)
	}
	entries := []Party{
		party("a", req, Unit{Kind: UnitEntry, Path: ".mcp.json", Entry: "mcpServers.db", ID: "a"}),
		party("b", none, Unit{Kind: UnitEntry, Path: ".MCP.json", Entry: "mcpServers.DB", ID: "b"}),
	}
	if out := Compare(Comparison{Run: entries}); out.Skipped["b"].Constraint != attest.ConstraintEntry {
		t.Errorf("one named entry: %+v", out.Skipped)
	}
	dots := []Party{party("a", req, fileUnit("a", "s/run.sh")), party("b", none, fileUnit("b", "s/run.sh. "))}
	if out := Compare(Comparison{Run: dots}); out.Skipped["b"].Constraint != attest.ConstraintFile {
		t.Errorf("trailing dots and spaces fold away: %+v", out.Skipped)
	}
	if f := (Conflict{ID: "a", Other: "b", Constraint: attest.ConstraintEntry, Unit: entries[0].Units[0]}).Failure(); f.Code != attest.CodeOutputConflict || f.Constraint != attest.ConstraintEntry {
		t.Errorf("failure = %v", f)
	}
}

// Spec: §6.6 (Output ownership) — the units of an output are its whole
// files, its named entries, and its owned directories; a shared file is
// not a unit, and a unit given twice is listed once.
func TestOutputUnits(t *testing.T) {
	t.Parallel()
	got := OutputUnits("a", []adapter.File{{Path: "x/SKILL.md"}, {Path: "X/skill.md"}, {Path: ".mcp.json", Op: adapter.OpMergeJSON}},
		adapter.Units{Dirs: []string{"x"}, Entries: []adapter.Entry{{Path: ".mcp.json", Name: []string{"mcpServers", "db"}}}})
	if len(got) != 3 || got[1].Entry != "mcpServers.db" || got[2].Kind != UnitDirectory {
		t.Fatalf("units = %+v", got)
	}
	if got[0].String() != "x/SKILL.md" || got[1].String() != "mcpServers.db in .mcp.json" || got[2].String() != "x/" {
		t.Fatalf("names = %s %s %s", got[0], got[1], got[2])
	}
}

// Spec: §6.6 (Reserved paths) — a unit under .podium/ outside the stated
// per-artifact tree, a unit named .podium, and a unit with a .git segment in
// folded form are refused; a unit inside .podium/resources/<id>/ passes.
func TestCheckReservedUnit(t *testing.T) {
	t.Parallel()
	for _, u := range []Unit{
		fileUnit("a", ".podium/outputs.json"), fileUnit("a", ".podium/sync.yaml"), fileUnit("a", ".podium/overlay/x/ARTIFACT.md"),
		fileUnit("a", ".PODIUM/sync.lock"), fileUnit("a", ".pod\u200cium/sync.lock"), fileUnit("a", "x/.Git/HEAD"),
		fileUnit("a", "x/\u200c.git/HEAD"), fileUnit("a", "GIT~1/index"), fileUnit("a", ".podium/resources/b/x.sh"),
		fileUnit("a", "x/.podium"), fileUnit("a", "../x"),
	} {
		if err := CheckReservedUnit(u); !errors.Is(err, ErrUnsafeRecordedPath) {
			t.Errorf("%q = %v, want refused", u.Path, err)
		}
	}
	for _, u := range []Unit{fileUnit("a/b", ".podium/resources/a/b/x.sh"), dirUnit("a/b", ".podium/resources/a/b"), fileUnit("a", "x/y")} {
		if err := CheckReservedUnit(u); err != nil {
			t.Errorf("%q = %v", u.Path, err)
		}
	}
}

// Spec: §6.6.1 (Contested units, Reserved paths) — review round 1 of #272
// (nits): a holder under none whose unit two IDs under different require
// rules both claim, which are both skipped, is not displaced, because no
// claimant writes; and the exemption of .podium/resources/<id>/ needs a
// well-formed ID, so a recorded ID ".." does not widen it to .podium/.
func TestCompare_NoDisplacementWithoutAWriterAndReservedIDForm(t *testing.T) {
	t.Parallel()
	held := []Unit{dirUnit("h", "skills/pay")}
	resolve := func(id string) (attest.Mode, string) { return none, id }
	out := Compare(Comparison{Run: []Party{party("a", req, dirUnit("a", "skills/pay")), party("b", req, dirUnit("b", "skills/pay"))}, Record: held, Resolve: resolve})
	if len(out.Skipped) != 2 || len(out.Displaced) != 0 {
		t.Fatalf("outcome = %+v", out)
	}
	for _, id := range []string{"..", "a/..", ""} {
		if err := CheckReservedUnit(fileUnit(id, ".podium/sync.yaml")); err == nil {
			t.Errorf("id %q exempted .podium/sync.yaml", id)
		}
	}
}

// Spec: §6.6.1 (Contested units, Reserved paths), §6.6.2 (A consumer with no
// policy) — further branches of the comparison: a .git segment that only the
// fold reveals, an ID whose cleaned tree would widen the exemption, a
// blocked record that a require holder skips (it is refused already and is
// not listed), a require holder whose ID sorts after the newcomer's, and a
// file inside a recorded owned directory under a consumer with no policy.
func TestCompare_MoreBranches(t *testing.T) {
	t.Parallel()
	if err := CheckReservedUnit(fileUnit("a", "x/.GİT/HEAD")); !errors.Is(err, ErrUnsafeRecordedPath) {
		t.Errorf("a folded .git segment = %v", err)
	}
	if err := CheckReservedUnit(fileUnit("a/..", ".podium/resources/b/x")); !errors.Is(err, ErrUnsafeRecordedPath) {
		t.Errorf("an ID that cleans to resources/ = %v", err)
	}
	resolve := func(id string) (attest.Mode, string) { return req, id }
	held := []Unit{dirUnit("z", "skills/pay")}
	blocked := Party{ID: "b", Mode: req, Rule: "b", Units: []Unit{dirUnit("b", "skills/pay")}, Blocked: true}
	if out := Compare(Comparison{Run: []Party{blocked}, Record: held, Resolve: resolve}); len(out.Skipped) != 0 {
		t.Errorf("a blocked record is listed: %+v", out.Skipped)
	}
	if out := Compare(Comparison{Run: []Party{party("a", req, dirUnit("a", "skills/pay"))}, Record: held, Resolve: resolve}); out.Skipped["a"].Other != "z" {
		t.Errorf("a require holder that sorts later = %+v", out.Skipped)
	}
	if c, ok := TouchesRecord("n", []Unit{fileUnit("n", "Skills/pay/x.sh")}, held); !ok || c.Constraint != attest.ConstraintDirectory {
		t.Errorf("a file inside a recorded directory = %+v, %v", c, ok)
	}
	if _, ok := TouchesRecord("n", []Unit{{Kind: UnitEntry, Path: ".mcp.json", Entry: "mcpServers.x", ID: "n"}}, held); ok {
		t.Error("an entry of another file touches nothing")
	}
}
