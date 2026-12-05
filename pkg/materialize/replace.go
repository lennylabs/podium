package materialize

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/lennylabs/podium/pkg/adapter"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/manifest"
)

// This file holds the replacement of spec §6.6.1 between IDs that resolve
// to one consumer trust policy rule. Such IDs contest nothing outside a
// §7.8 render, and a sync writes them at a unit in ascending byte order of
// the ID, so the greatest ID's output replaces the others: a file or an
// owned directory holds only its output, and a named entry of a shared file
// holds only its entry, never a merge of two. A contest whose stricter mode
// is warn, and one whose modes are both none, is written "as without the
// rule", where the two IDs resolve to the one default rule, so the same
// replacement applies to it.

// Replacement is one unit that IDs of one rule write, which the output of
// the greatest of them takes.
type Replacement struct {
	// ID is the greatest ID, whose output the unit holds.
	ID string
	// Replaced are the IDs whose output ID replaced at the unit, sorted.
	Replaced []string
	// Unit is the unit of ID.
	Unit Unit
}

// Failure returns the materialize.output_conflict warning of the
// replacement, which names the unit and the replaced IDs. Each ID is
// written under the §4.2 rule for IDs in command output, so an ID that
// holds a line feed or a control character cannot split or forge the
// warning line.
//
// Spec: §6.6.1 (Contested units), §4.2 (Artifact IDs in command output)
func (r Replacement) Failure() *attest.Failure {
	replaced := make([]string, len(r.Replaced))
	for i, id := range r.Replaced {
		replaced[i] = manifest.QuoteForLine(id)
	}
	return attest.NewFailure(attest.CodeOutputConflict, constraintOf(r.Unit.Kind),
		fmt.Sprintf("%s replaces the output of %s at %s", manifest.QuoteForLine(r.ID), strings.Join(replaced, ", "), attest.ReportString(r.Unit.String())))
}

// Replacements is the result of Replace.
type Replacements struct {
	// Units are the replaced units in a deterministic order, one per unit.
	Units []Replacement
	// Lost maps each replaced ID to the units of its output that the
	// greatest ID takes.
	Lost map[string][]Unit
}

// Replace decides the units that parties write together. The parties are
// the records a sync writes: a record that a check refused, a skipped
// record, and a blocked record are not among them. Two parties share a unit
// when they would contest it under different rules (Compare) and they
// resolve to one rule or neither resolves to require; a party under require
// that shares a unit with another written party contests it, and Compare
// decides that contest. Parties that share a unit through a chain form one
// group, whose greatest ID keeps its output and whose other IDs lose the
// units they bring to the group. A file inside a directory its own ID owns
// belongs to that directory, so a skill directory is one unit rather than
// one per file.
//
// Spec: §6.6.1 (Contested units)
func Replace(parties []Party) Replacements {
	byID := map[string]Party{}
	var sides []side
	for _, p := range parties {
		byID[p.ID] = p
		for _, u := range ownUnits(p.Units) {
			u.ID = p.ID
			sides = append(sides, side{id: p.ID, unit: u})
		}
	}
	node := func(s side) string { return s.id + "\x00" + s.unit.key() }
	parent := map[string]string{}
	var find func(string) string
	find = func(n string) string {
		if p, ok := parent[n]; ok && p != n {
			r := find(p)
			parent[n] = r
			return r
		}
		return n
	}
	units := map[string]side{}
	for _, ct := range contests(sides) {
		if !replaces(byID[ct.a.id], byID[ct.b.id]) {
			continue
		}
		na, nb := node(ct.a), node(ct.b)
		units[na], units[nb] = ct.a, ct.b
		if ra, rb := find(na), find(nb); ra != rb {
			parent[ra] = rb
		}
	}
	groups := map[string][]side{}
	for _, n := range slices.Sorted(maps.Keys(units)) {
		r := find(n)
		groups[r] = append(groups[r], units[n])
	}
	out := Replacements{Lost: map[string][]Unit{}}
	for _, r := range slices.Sorted(maps.Keys(groups)) {
		out.Units = append(out.Units, replaceGroup(groups[r], out.Lost))
	}
	slices.SortFunc(out.Units, func(a, b Replacement) int { return strings.Compare(a.Unit.key()+a.ID, b.Unit.key()+b.ID) })
	return out
}

// replaces reports whether a and b, which share a unit, are written as IDs
// of one rule: they resolve to one rule, or the stricter of their modes is
// warn or none, which §6.6.1 writes as without the rule.
//
// Spec: §6.6.1 (Contested units)
func replaces(a, b Party) bool {
	return a.Rule == b.Rule || (a.Mode != attest.ModeRequire && b.Mode != attest.ModeRequire)
}

// replaceGroup returns the replacement of one group of sides and adds the
// units each replaced ID loses to lost. The unit the warning names is the
// greatest ID's directory when it owns one in the group, so the warning of a
// skill names its directory.
func replaceGroup(group []side, lost map[string][]Unit) Replacement {
	winner := ""
	for _, s := range group {
		winner = max(winner, s.id)
	}
	rep := Replacement{ID: winner}
	replaced := map[string]bool{}
	for _, s := range group {
		if s.id != winner {
			replaced[s.id] = true
			lost[s.id] = append(lost[s.id], s.unit)
			continue
		}
		if rep.Unit.Path == "" || (s.unit.Kind == UnitDirectory && rep.Unit.Kind != UnitDirectory) {
			rep.Unit = s.unit
		}
	}
	rep.Replaced = slices.Sorted(maps.Keys(replaced))
	return rep
}

// ownUnits returns units without the file units that lie inside a
// directory of the same list, which the directory unit covers.
func ownUnits(units []Unit) []Unit {
	var dirs []string
	for _, u := range units {
		if u.Kind == UnitDirectory {
			dirs = append(dirs, FoldPath(u.Path)+"/")
		}
	}
	out := make([]Unit, 0, len(units))
	for _, u := range units {
		if u.Kind == UnitFile && underAny(FoldPath(u.Path), dirs) {
			continue
		}
		out = append(out, u)
	}
	return out
}

// underAny reports whether the folded path p lies inside one of the folded
// directory prefixes dirs, each of which ends in "/".
func underAny(p string, dirs []string) bool {
	for _, d := range dirs {
		if strings.HasPrefix(p, d) {
			return true
		}
	}
	return false
}

// WithoutUnits removes from the output of one ID the units it lost to the
// greatest ID of its rule, and the output that writes them: the file of a
// lost file unit, every file inside a lost directory, and each lost named
// entry of a merge or inject fragment, which leaves out a fragment whose
// named entries are all lost. The greatest ID's fragment then adds the
// entry alone, never merged with the lost one. The unit list
// loses the lost units and the file units inside a lost directory, so the
// output record lists those units under the greatest ID alone.
//
// Spec: §6.6.1 (Contested units), §6.6.2
//
// whole lists the paths of the TOML blocks left out although they kept a
// table, because the lost tables could not be cut from their text. The
// kept entries of such a block leave the unit list as well, so the output
// record matches the file, and the caller warns (WholeBlockFailure).
func WithoutUnits(files []adapter.File, units, lost []Unit) (keptFiles []adapter.File, keptUnits []Unit, whole []string) {
	gone := map[string]bool{}
	var dirs []string
	for _, u := range lost {
		gone[u.key()] = true
		if u.Kind == UnitDirectory {
			dirs = append(dirs, FoldPath(u.Path)+"/")
		}
	}
	lostFile := func(p string) bool {
		return gone[Unit{Kind: UnitFile, Path: p}.key()] || underAny(FoldPath(p), dirs)
	}
	keptFiles = make([]adapter.File, 0, len(files))
	wholeAt := map[string]bool{}
	for _, f := range files {
		if f.Op == adapter.OpWrite && lostFile(f.Path) {
			continue
		}
		if f.Op != adapter.OpWrite {
			var keep, w bool
			if f, keep, w = withoutEntries(f, gone); w {
				whole = append(whole, f.Path)
				wholeAt[FoldPath(f.Path)] = true
			}
			if !keep {
				continue
			}
		}
		keptFiles = append(keptFiles, f)
	}
	keptUnits = make([]Unit, 0, len(units))
	for _, u := range units {
		switch {
		case gone[u.key()], u.Kind == UnitFile && underAny(FoldPath(u.Path), dirs):
			continue
		case u.Kind == UnitEntry && wholeAt[FoldPath(u.Path)]:
			continue
		}
		keptUnits = append(keptUnits, u)
	}
	return keptFiles, keptUnits, whole
}

// WholeBlockFailure returns the materialize.output_conflict warning of a
// replaced ID whose TOML block at path a sync left out whole, because the
// tables the greatest ID takes could not be cut from its text, so the
// tables the ID kept are not written either.
//
// Spec: §6.6.1 (Contested units), §4.2 (Artifact IDs in command output)
func WholeBlockFailure(id, path string) *attest.Failure {
	return attest.NewFailure(attest.CodeOutputConflict, attest.ConstraintEntry,
		fmt.Sprintf("%s loses its whole block in %s, because the tables another ID replaces could not be cut from it", manifest.QuoteForLine(id), attest.ReportString(path)))
}
