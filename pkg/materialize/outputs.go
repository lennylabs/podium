package materialize

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/lennylabs/podium/pkg/attest"
)

// This file holds the output record of spec §6.6.2: the file
// .podium/outputs.json under a destination root, which lists the output
// units each ID wrote there, so a unit an ID wrote in an earlier run or by
// another consumer is held by that ID in the next comparison.

// OutputRecordPath is the output record below a destination root.
const OutputRecordPath = ".podium/outputs.json"

// outputRecordVersion is the record format this consumer reads and writes.
const outputRecordVersion = 1

// ErrRecordUnreadable reports an output record that does not parse or whose
// version this consumer does not know. The consumer leaves such a file as it
// is.
var ErrRecordUnreadable = errors.New("the output record cannot be read")

// OutputRecord is the content of .podium/outputs.json.
type OutputRecord struct {
	Version int    `json:"version"`
	Units   []Unit `json:"units"`
}

// ReadOutputRecord reads the output record of destination. A destination
// with no record returns nil and no error. A record that does not parse,
// or whose version is not 1, returns an error that wraps
// ErrRecordUnreadable. Each unit is checked when it is read: a unit of
// another kind or with no ID, and a unit whose path breaks the §7.5.3 rule
// for recorded paths, holds a segment that is not a portable name, or lies
// at a reserved path in folded form, is left out of the record and
// returned in invalid, so the consumer reports it with the constraint
// recorded_path and deletes and rewrites nothing at its path.
//
// Spec: §6.6.2 (Output record, Valid units)
func ReadOutputRecord(destination string) (rec *OutputRecord, invalid []Unit, err error) {
	raw, err := ReadStateFile(destination, OutputRecordPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", ErrRecordUnreadable, err)
	}
	var doc OutputRecord
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return nil, nil, fmt.Errorf("%w: %s: %v", ErrRecordUnreadable, OutputRecordPath, err)
	}
	if doc.Version != outputRecordVersion {
		return nil, nil, fmt.Errorf("%w: %s: version %d is not %d", ErrRecordUnreadable, OutputRecordPath, doc.Version, outputRecordVersion)
	}
	rec = &OutputRecord{Version: outputRecordVersion}
	for _, u := range doc.Units {
		if validUnit(u) == nil {
			rec.Units = append(rec.Units, u)
		} else {
			invalid = append(invalid, u)
		}
	}
	return rec, invalid, nil
}

// validUnit reports why a unit read from a record is not valid.
func validUnit(u Unit) error {
	switch {
	case u.Kind != UnitFile && u.Kind != UnitEntry && u.Kind != UnitDirectory:
		return fmt.Errorf("unit kind %q", u.Kind)
	case u.ID == "":
		return errors.New("unit with no id")
	case u.Kind == UnitEntry && u.Entry == "", u.Kind != UnitEntry && u.Entry != "":
		return errors.New("entry name")
	}
	if seg, bad := attest.NonPortableSegment(u.Path); bad {
		return fmt.Errorf("%w: segment %q is not a portable name", ErrUnsafeRecordedPath, seg)
	}
	return CheckReservedUnit(u)
}

// WriteOutputRecord replaces the output record of destination through a
// temporary file and a rename.
//
// Spec: §6.6.2 (Output record)
func WriteOutputRecord(destination string, rec *OutputRecord) error {
	out := OutputRecord{Version: outputRecordVersion, Units: rec.Units}
	if out.Units == nil {
		out.Units = []Unit{}
	}
	slices.SortStableFunc(out.Units, func(a, b Unit) int {
		return strings.Compare(a.ID+"\x00"+a.key(), b.ID+"\x00"+b.key())
	})
	// A record of strings and booleans always marshals; the guard keeps
	// the error of a future member type.
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	return WriteStateFile(destination, OutputRecordPath, append(data, '\n'), 0o644)
}

// RecordUpdate is what one write changes in the output record.
type RecordUpdate struct {
	// Written maps each ID written at the destination to its units now.
	Written map[string][]Unit
	// Dropped are the IDs whose units leave the record: a displaced ID, a
	// released ID, and an ID whose output left the destination and that
	// resolves below require.
	Dropped []string
	// Reserved are the IDs whose output left the destination and that
	// resolve to require: their units stay as reserved.
	Reserved []string
}

// Apply applies an update to the record. The units of a written ID replace
// its earlier units. A unit of another ID that a written unit equals in
// folded form passes to the written ID: the comparison let it be written
// there, so the other ID resolves to the same rule, which is how a reserved
// unit passes to an ID of the same rule, or both resolve to none or warn.
//
// Spec: §6.6.2 (Reservation, Release)
func (r *OutputRecord) Apply(up RecordUpdate) {
	taken := map[string]bool{}
	for _, units := range up.Written {
		for _, u := range units {
			taken[u.key()] = true
		}
	}
	drop := map[string]bool{}
	for _, id := range up.Dropped {
		drop[id] = true
	}
	for id := range up.Written {
		drop[id] = true
	}
	reserve := map[string]bool{}
	for _, id := range up.Reserved {
		reserve[id] = true
	}
	kept := r.Units[:0:0]
	for _, u := range r.Units {
		if drop[u.ID] || taken[u.key()] {
			continue
		}
		if reserve[u.ID] {
			u.Reserved = true
		}
		kept = append(kept, u)
	}
	for _, id := range slices.Sorted(maps.Keys(up.Written)) {
		for _, u := range up.Written[id] {
			u.ID, u.Reserved = id, false
			kept = append(kept, u)
		}
	}
	r.Units = kept
}

// UnitsOf returns the units the record lists under id.
func (r *OutputRecord) UnitsOf(id string) []Unit {
	if r == nil {
		return nil
	}
	var out []Unit
	for _, u := range r.Units {
		if u.ID == id {
			out = append(out, u)
		}
	}
	return out
}

// IDs returns the IDs the record lists, sorted.
func (r *OutputRecord) IDs() []string {
	set := map[string]bool{}
	if r != nil {
		for _, u := range r.Units {
			set[u.ID] = true
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// RemoveUnits deletes the output that units of one ID name at destination:
// each file unit through RemoveRecorded, each named entry by rewriting its
// shared file without the entries and blocks of that ID, and each
// directory unit by pruning it while it is empty. No directory is removed
// recursively, so a file inside an owned directory that the record does not
// list stays, with its directory. check runs before each removal; an error
// of check stops the removal. The returned errors name the units whose
// output could not be removed; those are left in place.
//
// Spec: §6.6.2 (Recorded paths and removal)
func RemoveUnits(destination string, units []Unit, check func() error) ([]error, error) {
	var failed []error
	order := slices.Clone(units)
	// Files first, then entries, then the directories, deepest first, so a
	// directory is pruned after the files the record lists in it.
	rank := map[UnitKind]int{UnitFile: 0, UnitEntry: 1, UnitDirectory: 2}
	slices.SortStableFunc(order, func(a, b Unit) int {
		if rank[a.Kind] != rank[b.Kind] {
			return rank[a.Kind] - rank[b.Kind]
		}
		return strings.Count(b.Path, "/") - strings.Count(a.Path, "/")
	})
	for _, u := range order {
		if check != nil {
			if err := check(); err != nil {
				return failed, err
			}
		}
		var err error
		switch u.Kind {
		case UnitFile:
			err = RemoveRecorded(destination, u.Path)
		case UnitEntry:
			id := u.ID
			err = RewriteStale(destination, u.Path, func(b []byte) []byte {
				keep := func(owner string) bool { return owner != id }
				if strings.HasSuffix(u.Path, ".json") {
					return StripPodiumOwnedBytes(b, keep)
				}
				return StripPodiumBlocks(b, u.Path, keep)
			})
		case UnitDirectory:
			err = pruneRecordedDir(destination, u.Path)
		}
		if err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", u, err))
		}
	}
	return failed, nil
}

// pruneRecordedDir removes the directory at rel while it is empty, and the
// empty directories above it, through the confined resolution. It resolves
// a name inside the directory that no adapter writes, which RemoveRecorded
// finds absent and prunes from.
func pruneRecordedDir(destination, rel string) error {
	return RemoveRecorded(destination, rel+"/.podium-prune")
}

// ReleaseOutput ends the hold of id at destination: under the lock of the
// output record it deletes the output that the record lists under id and
// that is still there, by the rules of RemoveUnits, and removes every unit
// of id from the record, reserved or present. It returns the units whose
// output could not be removed, the units of the record that break the rule
// for recorded paths, and whether the record listed id. A record that
// cannot be read is an error, and nothing is removed.
//
// Spec: §6.6.2 (Release)
func ReleaseOutput(ctx context.Context, destination, id string, staleAfter time.Duration) (failed []error, invalid []Unit, found bool, err error) {
	l, err := LockOutputRecord(ctx, destination, staleAfter)
	if err != nil {
		return nil, nil, false, err
	}
	defer l.Release()
	rec, invalid, err := ReadOutputRecord(destination)
	if err != nil || rec == nil {
		return nil, invalid, false, err
	}
	units := rec.UnitsOf(id)
	if len(units) == 0 {
		return nil, invalid, false, nil
	}
	// RemoveUnits and the check below fail only when another consumer took
	// the lock during the release, a race that no test arranges
	// deterministically; TestRecordLock_LostLock covers the check itself.
	failed, err = RemoveUnits(destination, units, l.Check)
	if err != nil {
		return failed, invalid, true, err
	}
	rec.Apply(RecordUpdate{Dropped: []string{id}})
	if err := l.Check(); err != nil {
		return failed, invalid, true, err
	}
	return failed, invalid, true, WriteOutputRecord(destination, rec)
}
