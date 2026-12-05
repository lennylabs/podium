package materialize

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/lennylabs/podium/pkg/adapter"
	"github.com/lennylabs/podium/pkg/attest"
)

// This file holds the comparison of spec §6.6 (Output ownership). A
// consumer writes the output of a record where its adapter places it, and
// the built-in adapters build that place from the last segment of the ID, so
// finance/close-books and personal/close-books both adapt to
// .claude/skills/close-books/. The comparison keeps an ID under one trust
// policy rule from replacing or joining the output that an ID under another
// rule of the same or a stricter mode holds.

// UnitKind is the kind of an output unit.
type UnitKind string

// The kinds of output unit.
const (
	// UnitFile is a file that an output writes whole.
	UnitFile UnitKind = "file"
	// UnitEntry is a named entry that an output adds to a shared file.
	UnitEntry UnitKind = "entry"
	// UnitDirectory is a directory that an output owns.
	UnitDirectory UnitKind = "directory"
)

// Unit is one output unit of an ID at a destination, as the output record
// lists it. Path is relative to the destination root and slash-separated.
// Entry is the name of a named entry, its parsed key levels joined by ".".
type Unit struct {
	Kind     UnitKind `json:"kind"`
	Path     string   `json:"path"`
	Entry    string   `json:"entry,omitempty"`
	ID       string   `json:"id"`
	Reserved bool     `json:"reserved"`
}

// key returns the unit in folded form, without its ID, so two units that a
// file system or a configuration reader resolves to one place have one key.
func (u Unit) key() string {
	k := string(u.Kind) + "\x00" + FoldPath(u.Path)
	if u.Kind == UnitEntry {
		k += "\x00" + FoldPath(strings.ReplaceAll(u.Entry, ".", "/"))
	}
	return k
}

// String names the unit for a report.
func (u Unit) String() string {
	if u.Kind == UnitEntry {
		return u.Entry + " in " + u.Path
	}
	if u.Kind == UnitDirectory {
		return u.Path + "/"
	}
	return u.Path
}

// OutputUnits returns the units of one adapted output of id: a file unit for
// each file the output writes whole, an entry unit for each named entry, and
// a directory unit for each owned directory that the adapter states. A file
// that a §6.7 config merge or inject shares between artifacts by design is
// not a unit; its named entries are.
//
// Spec: §6.6 (Output ownership)
func OutputUnits(id string, files []adapter.File, stated adapter.Units) []Unit {
	var out []Unit
	seen := map[string]bool{}
	add := func(u Unit) {
		if k := u.key(); !seen[k] {
			seen[k] = true
			out = append(out, u)
		}
	}
	for _, f := range files {
		if f.Op == adapter.OpWrite {
			add(Unit{Kind: UnitFile, Path: f.Path, ID: id})
		}
	}
	for _, e := range stated.Entries {
		add(Unit{Kind: UnitEntry, Path: e.Path, Entry: strings.Join(e.Name, "."), ID: id})
	}
	for _, d := range stated.Dirs {
		add(Unit{Kind: UnitDirectory, Path: d, ID: id})
	}
	return out
}

// CheckReservedUnit applies the reserved-path rule of §6.6 to a unit of id:
// no unit lies under .podium/ at the destination root in folded form, apart
// from a unit inside .podium/resources/<id>/, the per-artifact tree of that
// ID, no unit uses .podium as a file name, and no unit has a .git segment in
// folded form. It is the §7.5.3 rule for recorded paths, which sync applies
// to each path it writes, applied to the units before any write and in
// folded form, so .POD<U+200C>IUM/sync.lock and .Git/HEAD are refused with
// the forms that CheckRecordedPath refuses. The reservation covers the
// output record, its lock, the sync lock, sync.yaml, sync.local.yaml, the
// workspace overlay, and the change summary.
//
// Spec: §6.6 (Output ownership, Reserved paths)
func CheckReservedUnit(u Unit) error {
	if err := CheckRecordedPath(u.Path); err != nil {
		return err
	}
	folded := strings.Split(FoldPath(u.Path), "/")
	for _, s := range folded {
		if s == ".git" {
			return fmt.Errorf("%w: .git segment in %q", ErrUnsafeRecordedPath, u.Path)
		}
	}
	// The exemption of the per-artifact tree needs a well-formed ID: an
	// ID of the output record such as ".." would otherwise widen the tree
	// to .podium/ itself.
	tree := FoldPath(path.Join(".podium", "resources", u.ID)) + "/"
	if attest.CheckRequestedID(u.ID) != nil {
		tree = "\x00"
	}
	switch {
	case folded[0] == ".podium" && !strings.HasPrefix(strings.Join(folded, "/")+"/", tree):
		return fmt.Errorf("%w: %q lies under .podium/ outside .podium/resources/%s/", ErrUnsafeRecordedPath, u.Path, u.ID)
	case u.Kind != UnitDirectory && folded[len(folded)-1] == ".podium":
		return fmt.Errorf("%w: %q uses .podium as a file name", ErrUnsafeRecordedPath, u.Path)
	}
	return nil
}

// Party is an ID that takes part in a comparison: a record of the run that
// claims units, or a record of the run that the attestation check refused
// under require, whose units are blocked.
type Party struct {
	ID string
	// Mode and Rule are the mode of the ID and the key of the rule it
	// resolves to (attest.Resolution.RuleKey) under the consumer's policy
	// at the comparison. Two IDs with one Rule resolve to one rule.
	Mode attest.Mode
	Rule string
	// Units are the units that the record's adapter output would write.
	Units []Unit
	// Blocked marks a record that the attestation check refused under
	// require: it claims nothing and writes nothing, and each of its units
	// is treated as a unit that it claims in the run without holding it.
	Blocked bool
}

// Resolver returns the mode and the rule key of an ID under the consumer's
// policy, for an ID of the output record that the run does not carry.
type Resolver func(id string) (attest.Mode, string)

// Comparison is the input of Compare.
type Comparison struct {
	// Run are the parties of the run: every record of a sync that the run
	// delivers, the blocked records, and in a podium-mcp load or an SDK
	// materialize call the one record.
	Run []Party
	// Record are the units of the output record of the destination,
	// present and reserved. A render passes none.
	Record []Unit
	// Resolve gives the mode and the rule of an ID of the record.
	Resolve Resolver
	// Render applies the rule of a marketplace render: every contest fails
	// the target, two IDs of one rule included, whatever the modes.
	Render bool
}

// Conflict is one contest of an ID with another ID over a unit.
type Conflict struct {
	ID, Other string
	// Constraint is file, entry, or directory.
	Constraint string
	// Unit is the unit of ID that the contest is over.
	Unit Unit
}

// Failure returns the materialize.output_conflict failure of the conflict.
// A consumer with no policy refuses an ID whose output the record lists
// under that same ID (§6.6.2), so that conflict names the ID once.
func (c Conflict) Failure() *attest.Failure {
	unit := attest.ReportString(c.Unit.String())
	if c.ID == c.Other {
		return attest.NewFailure(attest.CodeOutputConflict, c.Constraint,
			fmt.Sprintf("%s would write %s over output that the output record lists under the same ID", c.ID, unit))
	}
	return attest.NewFailure(attest.CodeOutputConflict, c.Constraint,
		fmt.Sprintf("%s and %s contest %s", c.ID, c.Other, unit))
}

// Outcome is the result of Compare.
type Outcome struct {
	// Skipped are the IDs of the run that are skipped, each with its first
	// conflict. A blocked party is never listed: it is refused already.
	Skipped map[string]Conflict
	// Displaced are the IDs of the output record under warn or none whose
	// unit an ID under require takes: the consumer removes every output
	// that the record lists under such an ID and drops its units.
	Displaced map[string]Conflict
	// Warnings are the contests whose stricter mode is warn.
	Warnings []Conflict
	// Failures are the contests of a render, each of which fails the
	// target.
	Failures []Conflict
	// takers are the IDs under require that take a unit of each displaced
	// ID, which Compare reads once the skips are known.
	takers map[string][]string
}

// side is one party of a contest: an ID with the unit it brings, and whether
// that unit comes from the output record.
type side struct {
	id   string
	unit Unit
	held bool
}

// Compare decides the contests of the run against each other and against
// the output record, by the modes of the rules of the two IDs and by which
// of them holds the unit, as §6.6 states. Two IDs contest a unit when they
// resolve to different rules and both write one file path, both add one
// named entry to one file, both own one directory, one writes a file that
// belongs to a directory the other owns, or one writes a file at a path
// that the output of the other uses as a directory. Paths and entry names
// are compared in folded form. A file belongs to the innermost owned
// directory that contains it, so a nested artifact owns a directory inside
// the directory of the artifact that contains it.
//
// Spec: §6.6 (Output ownership, Contested units)
func Compare(c Comparison) Outcome {
	out := Outcome{Skipped: map[string]Conflict{}, Displaced: map[string]Conflict{}}
	parties := map[string]Party{}
	var sides []side
	for _, p := range c.Run {
		parties[p.ID] = p
		for _, u := range p.Units {
			u.ID = p.ID
			sides = append(sides, side{id: p.ID, unit: u})
		}
	}
	holders := map[string]map[string]bool{}
	for _, u := range c.Record {
		if holders[u.ID] == nil {
			holders[u.ID] = map[string]bool{}
		}
		holders[u.ID][u.key()] = true
		sides = append(sides, side{id: u.ID, unit: u, held: true})
	}
	mode := func(id string) (attest.Mode, string) {
		if p, ok := parties[id]; ok {
			return p.Mode, p.Rule
		}
		if c.Resolve == nil {
			return attest.ModeNone, ""
		}
		return c.Resolve(id)
	}
	holds := func(s side) bool { return s.held || holders[s.id][s.unit.key()] }
	for _, ct := range contests(sides) {
		a, b := ct.a, ct.b
		_, aRun := parties[a.id]
		_, bRun := parties[b.id]
		if !aRun && !bRun {
			continue
		}
		ma, ra := mode(a.id)
		mb, rb := mode(b.id)
		if c.Render {
			out.Failures = append(out.Failures, Conflict{ID: a.id, Other: b.id, Constraint: ct.constraint, Unit: a.unit})
			continue
		}
		if ra == rb {
			continue
		}
		decide(&out, parties, ct.constraint, side3{a, ma, holds(a)}, side3{b, mb, holds(b)})
	}
	// A holder is displaced only by an ID under require that is written: a
	// taker that another contest skips takes no unit and removes nothing.
	for id, c := range out.Displaced {
		written := false
		for _, taker := range out.takers[id] {
			if _, skipped := out.Skipped[taker]; !skipped {
				written = true
			}
		}
		if !written {
			delete(out.Displaced, id)
			continue
		}
		out.Displaced[id] = c
	}
	out.takers = nil
	for id := range out.Skipped {
		if parties[id].Blocked {
			delete(out.Skipped, id)
		}
	}
	return out
}

// side3 is a side of a contest with its mode and whether it holds the unit.
type side3 struct {
	side
	mode  attest.Mode
	holds bool
}

// decide applies the outcome of one contest between a and b, which resolve
// to different rules.
func decide(out *Outcome, parties map[string]Party, constraint string, a, b side3) {
	skip := func(x, other side3) {
		if _, ok := parties[x.id]; !ok {
			return
		}
		if _, done := out.Skipped[x.id]; !done {
			out.Skipped[x.id] = Conflict{ID: x.id, Other: other.id, Constraint: constraint, Unit: x.unit}
		}
	}
	// take records that the require side x takes the unit that y, under a
	// less strict mode, holds: y is displaced unless x is blocked, which
	// takes no unit and removes no output.
	take := func(x, y side3) {
		skip(y, x)
		if y.holds && !parties[x.id].Blocked {
			if _, done := out.Displaced[y.id]; !done {
				out.Displaced[y.id] = Conflict{ID: y.id, Other: x.id, Constraint: constraint, Unit: y.unit}
			}
			if out.takers == nil {
				out.takers = map[string][]string{}
			}
			out.takers[y.id] = append(out.takers[y.id], x.id)
		}
	}
	switch {
	case a.mode == attest.ModeRequire && b.mode != attest.ModeRequire:
		take(a, b)
	case b.mode == attest.ModeRequire && a.mode != attest.ModeRequire:
		take(b, a)
	case a.mode == attest.ModeRequire:
		switch {
		case a.holds && !b.holds:
			skip(b, a)
		case b.holds && !a.holds:
			skip(a, b)
		default:
			skip(a, b)
			skip(b, a)
		}
	case a.mode == attest.ModeWarn || b.mode == attest.ModeWarn:
		out.Warnings = append(out.Warnings, Conflict{ID: a.id, Other: b.id, Constraint: constraint, Unit: a.unit})
	}
}

// contest is one pair of sides of distinct IDs that contest a unit.
type contest struct {
	a, b       side
	constraint string
}

// contests returns every pair of sides of distinct IDs that contest a unit,
// in a deterministic order.
func contests(sides []side) []contest {
	var out []contest
	seen := map[string]bool{}
	add := func(a, b side, constraint string) {
		if a.id == b.id {
			return
		}
		if a.id > b.id {
			a, b = b, a
		}
		k := a.id + "\x00" + b.id + "\x00" + a.unit.key() + "\x00" + b.unit.key()
		if !seen[k] {
			seen[k] = true
			out = append(out, contest{a: a, b: b, constraint: constraint})
		}
	}
	byKey := map[string][]side{}
	dirs := map[string][]side{}
	prefixes := map[string][]side{}
	for _, s := range sides {
		byKey[s.unit.key()] = append(byKey[s.unit.key()], s)
		folded := FoldPath(s.unit.Path)
		if s.unit.Kind == UnitDirectory {
			dirs[folded] = append(dirs[folded], s)
		}
		// Each directory above the unit's path is a path that the unit's
		// output uses as a directory; an owned directory is one itself.
		segs := strings.Split(folded, "/")
		for i := 1; i < len(segs); i++ {
			p := strings.Join(segs[:i], "/")
			prefixes[p] = append(prefixes[p], s)
		}
		if s.unit.Kind == UnitDirectory {
			prefixes[folded] = append(prefixes[folded], s)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(byKey)) {
		group := byKey[k]
		for i := range group {
			for j := i + 1; j < len(group); j++ {
				add(group[i], group[j], constraintOf(group[i].unit.Kind))
			}
		}
	}
	for _, s := range sides {
		if s.unit.Kind != UnitFile {
			continue
		}
		folded := FoldPath(s.unit.Path)
		// A file belongs to the innermost owned directory that contains it.
		segs := strings.Split(folded, "/")
		for i := len(segs) - 1; i >= 1; i-- {
			owners := dirs[strings.Join(segs[:i], "/")]
			if len(owners) == 0 {
				continue
			}
			for _, o := range owners {
				if !ownsDir(owners, s.id) {
					add(s, o, attest.ConstraintDirectory)
				}
			}
			break
		}
		// A file at a path that another output uses as a directory.
		for _, o := range prefixes[folded] {
			add(s, o, attest.ConstraintDirectory)
		}
	}
	return out
}

// ownsDir reports whether id is among the owners of a directory.
func ownsDir(owners []side, id string) bool {
	for _, o := range owners {
		if o.id == id {
			return true
		}
	}
	return false
}

// constraintOf is the details.constraint of a contest over two units of
// one kind.
func constraintOf(k UnitKind) string {
	switch k {
	case UnitEntry:
		return attest.ConstraintEntry
	case UnitDirectory:
		return attest.ConstraintDirectory
	}
	return attest.ConstraintFile
}

// TouchesRecord applies the check of a consumer with no policy (§6.6.2 A
// consumer with no policy): it returns the first unit of units that would
// write a file, add a named entry, or write inside a directory that the
// record lists, under any ID, the ID of units included, because such a
// consumer runs no attestation check and would replace verified output
// with output it has not checked.
//
// Spec: §6.6.2 (A consumer with no policy)
func TouchesRecord(id string, units, record []Unit) (Conflict, bool) {
	keys := map[string]Unit{}
	dirs := map[string]Unit{}
	for _, r := range record {
		keys[r.key()] = r
		if r.Kind == UnitDirectory {
			dirs[FoldPath(r.Path)] = r
		}
	}
	for _, u := range units {
		if r, ok := keys[u.key()]; ok {
			return Conflict{ID: id, Other: r.ID, Constraint: constraintOf(u.Kind), Unit: u}, true
		}
		if u.Kind == UnitEntry {
			continue
		}
		segs := strings.Split(FoldPath(u.Path), "/")
		for i := len(segs) - 1; i >= 1; i-- {
			if r, ok := dirs[strings.Join(segs[:i], "/")]; ok {
				return Conflict{ID: id, Other: r.ID, Constraint: attest.ConstraintDirectory, Unit: u}, true
			}
		}
	}
	return Conflict{}, false
}
