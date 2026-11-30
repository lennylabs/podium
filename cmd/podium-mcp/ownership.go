package main

import (
	"context"

	"github.com/lennylabs/podium/pkg/adapter"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/materialize"
)

// policyOf returns the consumer trust policy of the server, nil when none
// was loaded, which resolves every ID to none.
func (s *mcpServer) policyOf() *attest.Policy {
	if s.cfg == nil || s.cfg.attestation == nil {
		return nil
	}
	return s.cfg.attestation.policy
}

// resolveRule returns the mode and the rule key of id under the policy.
func resolveRule(p *attest.Policy) materialize.Resolver {
	return func(id string) (attest.Mode, string) {
		if p == nil {
			return attest.ModeNone, "default"
		}
		r := p.Resolve(id)
		return r.Mode, r.RuleKey()
	}
}

// writeOwned applies the output ownership rule of §6.6.1 to the output of
// one load and writes it at root. The run is the one record. Under a
// policy that holds a rule or a default above none, the server takes the
// lock of the output record, compares the units of the load with the
// record, removes the recorded output of an ID under warn or none whose
// unit the loaded ID under require takes, writes with a read of the token
// before each file, and records the units of the load. A server whose every
// rule and default is none reads a record without a lock and refuses a load
// whose output would touch a recorded unit. A refused load writes nothing
// and returns a materialize.output_conflict failure; the returned warnings
// are the contests whose stricter mode is warn and the units of the record
// that break the rule for recorded paths.
//
// Spec: §6.6 step 5, §6.6.1, §6.6.2
func (s *mcpServer) writeOwned(ctx context.Context, root, id string, a adapter.UnitStater, src adapter.Source, out []adapter.File) ([]string, error) {
	units := materialize.OutputUnits(id, out, a.Units(ctx, src, out))
	for _, u := range units {
		if err := materialize.CheckReservedUnit(u); err != nil {
			return nil, attest.NewFailure(attest.CodeOutputConflict, attest.ConstraintReservedPath,
				id+" would write "+attest.ReportString(u.String())+": "+err.Error())
		}
	}
	policy := s.policyOf()
	resolve := resolveRule(policy)
	if policy == nil || !policy.AboveNone() {
		return s.writeUnpoliced(root, id, units, out)
	}
	staleAfter := s.cfg.lockStaleAfter
	lctx, cancel := context.WithTimeout(ctx, 3*max(staleAfter, materialize.DefaultLockStaleAfter))
	lock, err := materialize.LockOutputRecord(lctx, root, staleAfter)
	cancel()
	if err != nil {
		return nil, attest.NewFailure(attest.CodeOutputConflict, attest.ConstraintRecord, err.Error())
	}
	defer lock.Release()
	rec, invalid, err := materialize.ReadOutputRecord(root)
	warnings := recordedPathWarnings(invalid)
	if err != nil {
		if policy.HoldsRequire() {
			return nil, attest.NewFailure(attest.CodeOutputConflict, attest.ConstraintRecord, err.Error())
		}
		warnings = append(warnings, attest.NewFailure(attest.CodeOutputConflict, attest.ConstraintRecord, err.Error()).WarningText(id))
		rec = nil
	}
	// Spec: §6.6.2 (Unreadable record) — a record that could not be read is
	// left as it is, so its reservations survive.
	unreadable := err != nil
	mode, rule := resolve(id)
	var held []materialize.Unit
	if rec != nil {
		held = rec.Units
	}
	outcome := materialize.Compare(materialize.Comparison{
		Run:     []materialize.Party{{ID: id, Mode: mode, Rule: rule, Units: units}},
		Record:  held,
		Resolve: resolve,
	})
	if c, skipped := outcome.Skipped[id]; skipped {
		return warnings, c.Failure()
	}
	for _, c := range outcome.Warnings {
		warnings = append(warnings, c.Failure().WarningText(id))
	}
	// The check fails, and the removal, the write, and the record
	// replacement below return its error, only when another consumer takes
	// the lock during the load, a race that no test arranges
	// deterministically; the lock tests cover Check itself.
	check := func() error {
		if err := lock.Check(); err != nil {
			return attest.NewFailure(attest.CodeOutputConflict, attest.ConstraintRecord, err.Error())
		}
		return nil
	}
	var dropped []string
	for other := range outcome.Displaced {
		failed, err := materialize.RemoveUnits(root, rec.UnitsOf(other), check)
		if err != nil {
			return warnings, err
		}
		warnings = append(warnings, recordedPathFailures(other, failed)...)
		dropped = append(dropped, other)
	}
	if err := materialize.WriteChecked(root, out, func(owner string) bool { return owner != id }, check); err != nil {
		return warnings, err
	}
	if unreadable {
		return warnings, nil
	}
	if rec == nil {
		rec = &materialize.OutputRecord{}
	}
	rec.Apply(materialize.RecordUpdate{Written: map[string][]materialize.Unit{id: units}, Dropped: dropped})
	if err := check(); err != nil {
		return warnings, err
	}
	// The record write fails only on an I/O error of the destination.
	if err := materialize.WriteOutputRecord(root, rec); err != nil {
		return warnings, attest.NewFailure(attest.CodeOutputConflict, attest.ConstraintRecord, err.Error())
	}
	return warnings, nil
}

// writeUnpoliced is the write of a server with no policy (§6.6.2 A
// consumer with no policy): it reads the record without a lock, refuses a
// load whose output touches a recorded unit under any ID, the loaded ID
// included, and records nothing. An unreadable record is a warning.
func (s *mcpServer) writeUnpoliced(root, id string, units []materialize.Unit, out []adapter.File) ([]string, error) {
	rec, invalid, err := materialize.ReadOutputRecord(root)
	warnings := recordedPathWarnings(invalid)
	if err != nil {
		warnings = append(warnings, attest.NewFailure(attest.CodeOutputConflict, attest.ConstraintRecord, err.Error()).WarningText(id))
	}
	if rec != nil {
		if c, ok := materialize.TouchesRecord(id, units, rec.Units); ok {
			return warnings, c.Failure()
		}
	}
	return warnings, writeLoadedArtifact(root, id, out)
}

// recordedPathWarnings are the warnings of units of the record that break
// the rule for recorded paths.
func recordedPathWarnings(invalid []materialize.Unit) []string {
	var out []string
	for _, u := range invalid {
		out = append(out, attest.NewFailure(attest.CodeOutputConflict, attest.ConstraintRecordedPath,
			"the output record lists "+attest.ReportString(u.Path)+", which breaks the rule for recorded paths").WarningText(u.ID))
	}
	return out
}

// recordedPathFailures are the warnings of output a removal left in place.
func recordedPathFailures(id string, failed []error) []string {
	var out []string
	for _, f := range failed {
		out = append(out, attest.NewFailure(attest.CodeOutputConflict, attest.ConstraintRecordedPath, f.Error()).WarningText(id))
	}
	return out
}

// ownershipResult converts an error of writeOwned to the load result: a
// §6.10 failure becomes its envelope, and every other error a materialize
// failure.
func ownershipResult(err error, id string) map[string]any {
	if _, ok := attest.FailureOf(err); ok {
		return verifyFailureResult(err, id)
	}
	return materializeFailure(err)
}
