package sync

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/lennylabs/podium/pkg/manifest"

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
func ownershipRun(a adapter.HarnessAdapter, target string, adapted []adaptedRecord, blocked []materialRecord, att *Attestation, tr *targetRecord, refused map[string]bool, res *Result) map[string]materialize.Conflict {
	if tr != nil && !tr.keep {
		// Spec: §6.6.2 (A consumer with no policy) — a run with no
		// policy skips a record whose output touches a recorded unit.
		for _, ar := range adapted {
			if c, ok := materialize.TouchesRecord(ar.rec.ID, ar.units, tr.units()); ok && !refused[ar.rec.ID] {
				refused[ar.rec.ID] = true
				res.Dropped = append(res.Dropped, refusalDrop(ar.rec.ID, c.Failure()))
			}
		}
	}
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
	cmp := materialize.Comparison{Run: parties, Resolve: att.resolveRule}
	if tr != nil && tr.keep {
		cmp.Record = tr.units()
	}
	out := materialize.Compare(cmp)
	for _, id := range slices.Sorted(maps.Keys(out.Skipped)) {
		// Compare skips only parties of the run, and refused records are
		// not parties, so an ID is never both; the guard keeps each ID
		// reported once should that change.
		if refused[id] {
			continue
		}
		refused[id] = true
		res.Dropped = append(res.Dropped, refusalDrop(id, out.Skipped[id].Failure()))
	}
	for _, c := range out.Warnings {
		res.Warnings = append(res.Warnings, c.Failure().WarningText(manifest.QuoteForLine(c.ID)))
	}
	return out.Displaced
}

// replaceSameRule applies the replacement of §6.6.1 to the records a run
// writes: IDs that resolve to one rule and write one unit are written in
// ascending byte order of the ID, so the greatest ID's output takes the
// unit. A contest whose stricter mode is warn or none is written as without
// the rule, so it is replaced the same way, and a warn contest keeps the
// contest warning that ownershipRun reported beside the replacement
// warning. Each other ID loses the units and the files that the greatest ID
// replaces, so its output neither joins the unit nor is recorded there, in
// the output record or the sync lock. Each such unit is one warning with
// materialize.output_conflict, which changes no exit status. adapted is
// updated in place; a refused record is not written and takes no part. The
// returned set names the replaced IDs, whose lock entries keep their
// attestation members even when they lose every unit.
//
// Spec: §6.6.1 (Contested units), §6.6.2, §7.5
func replaceSameRule(adapted []adaptedRecord, att *Attestation, refused map[string]bool, res *Result) map[string]bool {
	parties := make([]materialize.Party, 0, len(adapted))
	at := map[string]int{}
	for i, ar := range adapted {
		if refused[ar.rec.ID] {
			continue
		}
		mode, rule := att.resolveRule(ar.rec.ID)
		parties = append(parties, materialize.Party{ID: ar.rec.ID, Mode: mode, Rule: rule, Units: ar.units})
		at[ar.rec.ID] = i
	}
	out := materialize.Replace(parties)
	for _, r := range out.Units {
		res.Warnings = append(res.Warnings, r.Failure().Error())
	}
	replaced := map[string]bool{}
	// Sorted, so the whole-block warnings come in one order on every run.
	for _, id := range slices.Sorted(maps.Keys(out.Lost)) {
		lost := out.Lost[id]
		ar := &adapted[at[id]]
		var whole []string
		ar.files, ar.units, whole = materialize.WithoutUnits(ar.files, ar.units, lost)
		for _, p := range whole {
			res.Warnings = append(res.Warnings, materialize.WholeBlockFailure(id, p).Error())
		}
		replaced[id] = true
	}
	return replaced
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

// targetRecord is the output record of a workspace target during one run
// (§6.6.2): read under its lock when the policy keeps a record, and read
// without one for the narrower check of a run with no policy.
type targetRecord struct {
	// keep reports a policy that holds a rule or a default above none,
	// which keeps the record and records every ID it writes.
	keep bool
	lock *materialize.RecordLock
	rec  *materialize.OutputRecord
	// unreadable reports a record that could not be read, which no
	// consumer replaces (§6.6.2 Unreadable record).
	unreadable bool
}

// recordWait bounds the wait for the lock of the output record. podium sync
// has no deadline of its own, so a lock that outlasts three staleness
// limits, which a living holder never does, fails the run.
func recordWait(staleAfter time.Duration) time.Duration {
	if staleAfter < materialize.DefaultLockStaleAfter {
		staleAfter = materialize.DefaultLockStaleAfter
	}
	return 3 * staleAfter
}

// recordFailure is the materialize.output_conflict failure with the
// constraint record: an output record that cannot be read or locked, or a
// lock that the run lost.
func recordFailure(err error) error {
	return attest.NewFailure(attest.CodeOutputConflict, attest.ConstraintRecord, err.Error())
}

// openTargetRecord takes the lock of the output record of target when the
// policy keeps a record and the run writes, and reads the record. An
// unreadable record fails the run under a policy that holds a require rule
// or default, and is a warning otherwise, and the run then compares no
// record. Each unit that breaks the rule for recorded paths is a warning.
//
// Spec: §6.6.2 (When it is kept, Locking, Unreadable record, Valid units)
func openTargetRecord(target string, att *Attestation, staleAfter time.Duration, dryRun bool, res *Result) (*targetRecord, error) {
	tr := &targetRecord{keep: att != nil && att.Policy != nil && att.Policy.AboveNone()}
	if tr.keep && !dryRun {
		ctx, cancel := context.WithTimeout(context.Background(), recordWait(staleAfter))
		l, err := materialize.LockOutputRecord(ctx, target, staleAfter)
		cancel()
		if err != nil {
			return nil, recordFailure(err)
		}
		tr.lock = l
	}
	rec, invalid, err := materialize.ReadOutputRecord(target)
	if err != nil {
		if tr.keep && att.Policy.HoldsRequire() {
			tr.release()
			return nil, recordFailure(err)
		}
		res.Warnings = append(res.Warnings, recordFailure(err).(*attest.Failure).WarningText(materialize.OutputRecordPath))
		tr.unreadable = true
	}
	for _, u := range invalid {
		res.Warnings = append(res.Warnings, attest.NewFailure(attest.CodeOutputConflict, attest.ConstraintRecordedPath,
			"the output record lists "+attest.ReportString(u.Path)+" under "+attest.ReportString(u.ID)+", which breaks the rule for recorded paths").WarningText(manifest.QuoteForLine(u.ID)))
	}
	tr.rec = rec
	return tr, nil
}

// units returns the units of the record, nil without one.
func (tr *targetRecord) units() []materialize.Unit {
	if tr == nil || tr.rec == nil {
		return nil
	}
	return tr.rec.Units
}

// check reads the token of a held lock; a run that holds none checks
// nothing.
func (tr *targetRecord) check() error {
	if tr == nil || tr.lock == nil {
		return nil
	}
	if err := tr.lock.Check(); err != nil {
		return recordFailure(err)
	}
	return nil
}

// release releases a held lock.
func (tr *targetRecord) release() {
	if tr != nil && tr.lock != nil {
		tr.lock.Release()
		tr.lock = nil
	}
}

// removeDisplaced deletes the recorded output of each ID that an ID under
// require took a unit from, before the run writes, and reports the units
// whose output could not be removed.
//
// Spec: §6.6.1 (Contested units), §6.6.2 (Recorded paths and removal)
func (tr *targetRecord) removeDisplaced(target string, displaced map[string]materialize.Conflict, res *Result) error {
	for _, id := range slices.Sorted(maps.Keys(displaced)) {
		failed, err := materialize.RemoveUnits(target, tr.rec.UnitsOf(id), tr.check)
		if err != nil {
			return err
		}
		for _, f := range failed {
			res.Warnings = append(res.Warnings, attest.NewFailure(attest.CodeOutputConflict, attest.ConstraintRecordedPath, f.Error()).WarningText(manifest.QuoteForLine(id)))
		}
	}
	return nil
}

// update replaces the record after the run wrote: the units of every ID it
// wrote, the displaced IDs dropped, and each ID that the prior lock records
// and that left the run reserved while it resolves to require and dropped
// otherwise. A refused or skipped ID keeps its units as they are.
//
// Spec: §6.6.2 (Reservation)
func (tr *targetRecord) update(target string, adapted []adaptedRecord, written map[string]bool, displaced map[string]materialize.Conflict, prior *LockFile, refused map[string]bool, att *Attestation) error {
	if !tr.keep || tr.lock == nil || tr.unreadable {
		return nil
	}
	rec := tr.rec
	if rec == nil {
		rec = &materialize.OutputRecord{}
	}
	up := materialize.RecordUpdate{Written: map[string][]materialize.Unit{}}
	for _, ar := range adapted {
		if written[ar.rec.ID] {
			up.Written[ar.rec.ID] = ar.units
		}
	}
	up.Dropped = slices.Sorted(maps.Keys(displaced))
	gone := map[string]bool{}
	if prior != nil {
		for _, la := range prior.Artifacts {
			if !written[la.ID] && !refused[la.ID] {
				gone[la.ID] = true
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(gone)) {
		if mode, _ := att.resolveRule(id); mode == attest.ModeRequire {
			up.Reserved = append(up.Reserved, id)
		} else {
			up.Dropped = append(up.Dropped, id)
		}
	}
	rec.Apply(up)
	if err := tr.check(); err != nil {
		return err
	}
	// The write goes through the state-file writer under a held lock, and
	// fails only on an I/O error of the destination, which no test arranges.
	if err := materialize.WriteOutputRecord(target, rec); err != nil {
		return recordFailure(err)
	}
	return nil
}
