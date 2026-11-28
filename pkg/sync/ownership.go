package sync

import (
	"maps"
	"slices"
	"strings"

	"github.com/lennylabs/podium/pkg/adapter"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/materialize"
)

// resolveRule returns the mode and the rule key of id under the policy of
// att. A run with no policy resolves every ID to none under one default
// rule.
//
// Spec: §4.7.11 (Policy sources), §6.6 (Output ownership)
func (att *Attestation) resolveRule(id string) (attest.Mode, string) {
	if att == nil || att.Policy == nil {
		return attest.ModeNone, "default"
	}
	r := att.Policy.Resolve(id)
	return r.Mode, r.RuleKey()
}

// ownershipRun applies the output ownership rule of §6.6 to the records of a
// workspace run before anything is written: the records the run delivers,
// which claim units, and the records the attestation check refused under
// require, whose units stay blocked. Each skipped ID is added to refused and
// reported once with materialize.output_conflict, so its previous output and
// lock entries are kept, and each contest whose stricter mode is warn is a
// warning of the result. The output of a blocked record that cannot be
// adapted blocks nothing.
//
// Spec: §6.6 (Output ownership, Contested units), §7.5
func ownershipRun(a adapter.HarnessAdapter, target string, adapted []adaptedRecord, blocked []materialRecord, att *Attestation, refused map[string]bool, res *Result) {
	parties := make([]materialize.Party, 0, len(adapted)+len(blocked))
	for _, ar := range adapted {
		mode, rule := att.resolveRule(ar.rec.ID)
		parties = append(parties, materialize.Party{ID: ar.rec.ID, Mode: mode, Rule: rule, Units: ar.units})
	}
	for _, rec := range blocked {
		ar, skip, err := adaptRecord(a, target, rec)
		if err != nil || skip {
			continue
		}
		mode, rule := att.resolveRule(rec.ID)
		parties = append(parties, materialize.Party{ID: rec.ID, Mode: mode, Rule: rule, Units: ar.units, Blocked: true})
	}
	out := materialize.Compare(materialize.Comparison{Run: parties, Resolve: att.resolveRule})
	for _, id := range slices.Sorted(maps.Keys(out.Skipped)) {
		if refused[id] {
			continue
		}
		refused[id] = true
		res.Dropped = append(res.Dropped, refusalDrop(id, out.Skipped[id].Failure()))
	}
	for _, c := range out.Warnings {
		res.Warnings = append(res.Warnings, c.Failure().WarningText(c.ID))
	}
}

// reservedRefusal is the materialize.output_conflict refusal of a record
// whose output would write a unit at a reserved path (§6.6 Reserved paths):
// none of the files of that record is written.
func reservedRefusal(id string, u materialize.Unit, err error) error {
	return attest.NewFailure(attest.CodeOutputConflict, attest.ConstraintReservedPath,
		id+" would write "+attest.ReportString(u.String())+": "+err.Error())
}

// stripUnitPrefix applies stripHarnessConfigPrefix to the paths of the
// units an adapter states, so they name the paths the run writes.
func stripUnitPrefix(target string, u adapter.Units) adapter.Units {
	files := make([]adapter.File, 0, len(u.Dirs)+len(u.Entries))
	for _, d := range u.Dirs {
		// The trailing segment keeps a directory that is the target's own
		// name from losing its only segment.
		files = append(files, adapter.File{Path: d + "/x"})
	}
	for _, e := range u.Entries {
		files = append(files, adapter.File{Path: e.Path})
	}
	stripHarnessConfigPrefix(target, files)
	out := adapter.Units{}
	for i := range u.Dirs {
		out.Dirs = append(out.Dirs, strings.TrimSuffix(files[i].Path, "/x"))
	}
	for i, e := range u.Entries {
		out.Entries = append(out.Entries, adapter.Entry{Path: files[len(u.Dirs)+i].Path, Name: e.Name})
	}
	return out
}
