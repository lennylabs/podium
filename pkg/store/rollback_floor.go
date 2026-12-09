package store

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"

	"github.com/lennylabs/podium/pkg/version"
)

// RollbackFloor is this build's §13.4 rollback floor: the lowest release
// version that may run on a store after this build has written it. The
// build records it as FloorRecord in the store's table of completed data
// migrations.
//
// The value is fixed in source rather than derived from the version the
// build reports, because a source build reports the version of its checkout
// (main carries the next release's migrations while it still reports the
// previous release), and a comparison with that version would make the build
// refuse the store it recorded. The pull request that introduces a key
// migration or a stored-value rewrite sets RollbackFloor and FloorLevel to the
// version of the release that will ship it. A release that changes only a
// stored form sets RollbackFloor to the earliest version that reads the new
// form. RELEASING.md carries the same rule.
//
// Spec: §13.4 (Rollback floors)
const RollbackFloor = "0.8.0"

// FloorLevel is this build's §13.4 floor level: the highest floor the build
// meets. An open of a store that records a floor above it is refused. It
// differs from RollbackFloor only in a release that reads a stored form ahead
// of the release that first writes it, which sets FloorLevel to its own
// version and keeps RollbackFloor, so that it meets the later release's floor
// without becoming a rollback floor itself.
//
// Spec: §13.4 (Rollback floors)
const FloorLevel = "0.8.0"

// floorRecordPrefix begins the name of every rollback-floor record.
const floorRecordPrefix = "rollback-floor/"

// buildFloor holds the floor and the level the checks and the records use.
// It is a variable only so that a test of this package can stand in for a
// build of another release.
var buildFloor = struct{ floor, level string }{floor: RollbackFloor, level: FloorLevel}

// FloorRecord is the name of the record this build writes: the prefix
// followed by RollbackFloor.
//
// Spec: §13.4 (Rollback floors)
func FloorRecord() string { return floorRecordPrefix + buildFloor.floor }

// BuildFloorLevel returns the floor level the open check compares with.
func BuildFloorLevel() string { return buildFloor.level }

// FloorError is an open refused because the store records a rollback floor
// above this build's floor level, or a floor record whose version does not
// parse. The open wrote nothing, the schema setup included.
//
// Spec: §13.4 (Rollback floors), §6.10
type FloorError struct {
	// Highest is the highest recorded floor above Level, empty when only
	// unparsable records refused the open.
	Highest string
	// Unparsable lists the floor records whose version does not parse.
	Unparsable []string
	// Level is the build's floor level.
	Level string
}

// Error names the floor or the records and the build's floor level.
func (e *FloorError) Error() string {
	return fmt.Sprintf("%v: %s", ErrStoreFromNewerRelease, e.Subject())
}

// Subject names what refused the open: the highest floor and the build's
// floor level it exceeds, then any record whose version does not parse. A
// record that does not parse is compared with nothing, so the floor level
// follows it as a separate statement rather than as "above".
func (e *FloorError) Subject() string {
	var parts []string
	if e.Highest != "" {
		parts = append(parts, "the rollback floor "+e.Highest+", above this build's floor level "+e.Level)
	}
	if len(e.Unparsable) > 0 {
		parts = append(parts, "the floor record "+strings.Join(e.Unparsable, ", ")+", whose version does not parse as MAJOR.MINOR.PATCH")
	}
	subject := strings.Join(parts, ", and ")
	if e.Highest == "" {
		subject += "; this build's floor level is " + e.Level
	}
	return subject
}

// Floor is the version a release must reach to run on the store: Highest,
// or the record text when only unparsable records refused the open.
func (e *FloorError) Floor() string {
	if e.Highest != "" {
		return e.Highest
	}
	return strings.Join(e.Unparsable, ", ")
}

// Unwrap returns ErrStoreFromNewerRelease.
func (e *FloorError) Unwrap() error { return ErrStoreFromNewerRelease }

// parseFloor parses a floor written MAJOR.MINOR.PATCH, with no pre-release
// or build suffix. ParseSemver accepts both suffixes and drops build
// metadata, so they are refused before it runs.
func parseFloor(s string) (version.Semver, error) {
	if strings.ContainsAny(s, "-+") {
		return version.Semver{}, fmt.Errorf("%w: %q carries a suffix", version.ErrInvalidSemver, s)
	}
	return version.ParseSemver(s)
}

// checkFloorRecords refuses names, the store's data-migration records, when
// a rollback-floor record names a floor above level or a version that does
// not parse. Records without the prefix are ignored.
//
// Spec: §13.4 (Rollback floors)
func checkFloorRecords(names []string, level string) error {
	lv, err := parseFloor(level)
	if err != nil {
		return fmt.Errorf("store: the build's floor level %q: %w", level, err)
	}
	refusal := &FloorError{Level: level}
	var highest version.Semver
	for _, name := range names {
		text, ok := strings.CutPrefix(name, floorRecordPrefix)
		if !ok {
			continue
		}
		v, err := parseFloor(text)
		if err != nil {
			refusal.Unparsable = append(refusal.Unparsable, name)
			continue
		}
		if version.ComparePrecedence(v, lv) > 0 && (refusal.Highest == "" || version.ComparePrecedence(v, highest) > 0) {
			highest, refusal.Highest = v, text
		}
	}
	if refusal.Highest == "" && len(refusal.Unparsable) == 0 {
		return nil
	}
	sort.Strings(refusal.Unparsable)
	return refusal
}

// readFloorRecords returns the rollback-floor records of the store behind
// db, or none when its table of completed data migrations does not exist
// yet. exists is the query that reports whether that table exists, and
// table names it. It writes nothing, so it can run before the schema setup.
func readFloorRecords(ctx context.Context, db *sql.DB, exists, table string) ([]string, error) {
	var present bool
	if err := db.QueryRowContext(ctx, exists).Scan(&present); err != nil {
		return nil, fmt.Errorf("store: read the rollback floor: %w", err)
	}
	if !present {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT name FROM `+table+` WHERE name LIKE '`+floorRecordPrefix+`%'`)
	if err != nil {
		return nil, fmt.Errorf("store: read the rollback floor: %w", err)
	}
	defer func() { _ = rows.Close() }()
	// The scan and iteration failures below happen only when the driver fails
	// in the middle of the result set; no test reproduces that, and both
	// refuse the open as the read failures above do.
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("store: read the rollback floor: %w", err)
		}
		out = append(out, name)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read the rollback floor: %w", err)
	}
	return out, nil
}

// refuseFloorAtOpen runs the open check of a SQL store: it reads the floor
// records through db and refuses the open when one is above the build's floor
// level. The open calls it before the schema setup, which runs under the
// same background context.
//
// Spec: §13.4 (Rollback floors)
func refuseFloorAtOpen(db *sql.DB, exists, table string) error {
	names, err := readFloorRecords(context.Background(), db, exists, table)
	if err != nil {
		return err
	}
	return checkFloorRecords(names, buildFloor.level)
}

// recordFloorNow records the build's floor in the SQLite store outside any
// part transaction, for a part that commits in a vector database of its own.
// The floor record and the audit marker of a store that was new at open
// commit in one transaction of their own, so neither lands without the
// other.
//
// Spec: §8.6 (Audit schema version), §13.4 (Rollback floors)
func (s *SQLite) recordFloorNow(ctx context.Context) error {
	return s.RecordRollbackFloor(ctx, false)
}

// recordFloorNow records the build's floor in the Postgres store outside any
// part transaction, for a part that commits in a vector database of its own,
// in one transaction with the audit marker as the SQLite form does.
//
// Spec: §8.6 (Audit schema version), §13.4 (Rollback floors)
func (p *Postgres) recordFloorNow(ctx context.Context) error {
	return p.RecordRollbackFloor(ctx, false)
}

// recordFloor inserts this build's floor record through ex, leaving a
// present record as it is, and the §8.6 audit marker with it when
// auditMarker is set. dialect is `?` for SQLite and `$` for Postgres. A
// key-migration part calls it in its own transaction, so a part never
// commits without the floor of the build that ran it, and the first floor
// record of a store that was new at open carries the audit marker in its
// transaction.
//
// Spec: §8.6 (Audit schema version), §13.4 (Rollback floors)
func recordFloor(ctx context.Context, ex keyTx, dialect string, auditMarker bool) error {
	insert := `INSERT INTO public.data_migrations (name, applied_at) VALUES ($1, $2) ON CONFLICT (name) DO NOTHING`
	if dialect == `?` {
		insert = `INSERT OR IGNORE INTO data_migrations (name, applied_at) VALUES (?, ?)`
	}
	for _, name := range floorRecordNames(auditMarker) {
		if _, err := ex.ExecContext(ctx, insert, name, recordStampFor(dialect)); err != nil {
			return fmt.Errorf("store: record the rollback floor: %w", err)
		}
	}
	return nil
}
