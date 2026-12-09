package audit

import (
	"encoding/json"
	"fmt"
)

// Report is what a verification of a file destination found besides its
// broken links: the version regressions, and the regressions the file
// already records.
//
// Spec: §8.6 (Link lengths and version regressions)
type Report struct {
	// Regressions lists, in file order, the hash of every v1 record whose
	// prev_hash has 96 digits and that otherwise passes verification.
	Regressions []string
	// recorded holds the target of every audit.version_regressed event the
	// file holds.
	recorded map[string]bool
}

// Unrecorded returns the regressions no audit.version_regressed event of the
// file names, in file order, so a later pass or a restart appends no second
// event for one record.
//
// Spec: §8.6 (Link lengths and version regressions)
func (r Report) Unrecorded() []string {
	var out []string
	for _, h := range r.Regressions {
		if !r.recorded[h] {
			out = append(out, h)
		}
	}
	return out
}

// checkChain verifies the JSON Lines in data. Each record's hash is checked
// under its version, a record without schema_version reading as v1, and a
// non-empty prev_hash must name an earlier record that passed its own
// check, which bounds its length to what the version allows: 64 digits for
// v1, and 96, or 64 naming a v1 record, for v2. A v1 record whose prev_hash
// has 96 digits is a version regression: verification reports it in the
// Report and continues past it, so a broken link later in the file still
// decides the result. A record whose
// schema_version is above 2 is a broken link. The returned error is the
// first broken link, wrapping ErrChainBroken.
//
// Spec: §8.6
func checkChain(data []byte) (Report, error) {
	report := Report{recorded: map[string]bool{}}
	// seen holds the hash of every record that passed its own check.
	seen := map[string]bool{}
	var broken error
	fail := func(idx int, msg string) {
		if broken == nil {
			broken = errChainAt(ErrChainBroken, idx, msg)
		}
	}
	idx := 0
	for _, line := range splitLines(data) {
		if len(line) == 0 {
			continue
		}
		var je jsonEvent
		if err := json.Unmarshal(line, &je); err != nil {
			fail(idx, "unparseable event")
			idx++
			continue
		}
		e := eventFromJSON(je)
		if e.Type == EventAuditVersionRegressed && e.Target != "" {
			report.recorded[e.Target] = true
		}
		if msg, regressed := checkRecord(e, seen); msg != "" {
			fail(idx, msg)
		} else {
			seen[e.Hash] = true
			if regressed {
				report.Regressions = append(report.Regressions, e.Hash)
			}
		}
		idx++
	}
	return report, broken
}

// checkRecord checks one record against the records seen before it. It
// returns the reason the record is a broken link, or "" with regressed
// reporting a version regression.
//
// Spec: §8.6 (Link lengths and version regressions)
func checkRecord(e Event, seen map[string]bool) (msg string, regressed bool) {
	version := recordVersion(e.SchemaVersion)
	if version > SchemaVersion2 {
		return fmt.Sprintf("schema_version %d is not a version this build verifies", version), false
	}
	if eventHash(e, e.PrevHash) != e.Hash {
		return "Hash mismatch", false
	}
	if e.PrevHash == "" {
		return "", false
	}
	if !seen[e.PrevHash] {
		return "PrevHash references no earlier event", false
	}
	// A link that resolves names a record that passed its own check, so it
	// has 64 digits when it names a v1 record and 96 when it names a v2
	// record: a v2 record's 64-digit link names a v1 record, which §8.6
	// allows, and every length other than 64 and 96 already failed to
	// resolve. The one pairing left to report is a v1 record that chains
	// from a v2 record.
	return "", version == SchemaVersion && len(e.PrevHash) == v2Digits
}
