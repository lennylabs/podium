package store

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/lennylabs/podium/pkg/spi"
)

// KeyMigrationLayerKeys names the §13.4 key migration that adds the layer to
// the keys of the manifest rows, the vector outbox, the attestation links, and
// the overlap records and computations. Its parts record themselves in the
// store's table of completed data migrations: the record is the name itself on
// SQLite, and the name followed by "/<tenant-id>" or "/public" on Postgres.
//
// Spec: §13.4 (Key migrations)
const KeyMigrationLayerKeys = "layer-keys-1"

// keyMigrationPrefixes are the name prefixes of the §13.4 key migrations. A
// record under one of them that names a migration this build does not know was
// written by a newer release.
var keyMigrationPrefixes = []string{"layer-keys-", "vector-keys-", "layer-copies-"}

// knownKeyMigrations are the key migrations this build runs, in order.
var knownKeyMigrations = []string{KeyMigrationLayerKeys, KeyMigrationVectorKeys, KeyMigrationLayerCopies}

// ErrLayerKeysMigrationRequired is a refused key migration: a part that must
// change a key, an index, or rows was found while the caller allowed no
// change. The run wrote nothing. A KeyMigrationRequiredError wraps it with the
// parts.
//
// Spec: §13.4 (Key migrations), §6.10
var ErrLayerKeysMigrationRequired = &spi.Error{Code: "config.layer_keys_migration_required",
	Message: "store: a key migration must change the store"}

// ErrStoreFromNewerRelease is a store that records a key migration this build
// does not know, or a rollback floor above its floor level. The check wrote
// nothing. A NewerReleaseError wraps it with the records, and a FloorError
// with the floor.
//
// Spec: §13.4 (Key migrations), §13.4 (Rollback floors), §6.10
var ErrStoreFromNewerRelease = &spi.Error{Code: "config.store_from_newer_release",
	Message: "store: the store records a key migration or a rollback floor this build does not know"}

// KeyPart is one part of a key migration: Record is the name its record
// takes, and Changes names what the part changes, empty for a part whose
// tables are already in the new form and that writes only its record.
type KeyPart struct {
	Record  string
	Changes []string
}

// KeyMigrationReport lists the parts a run committed, in the order it ran
// them.
type KeyMigrationReport struct {
	Parts []KeyPart
}

// KeyMigrationRequiredError reports the parts that must change the store.
type KeyMigrationRequiredError struct {
	Parts []KeyPart
}

// Error names each part and what it changes.
func (e *KeyMigrationRequiredError) Error() string {
	return fmt.Sprintf("%v: %s", ErrLayerKeysMigrationRequired, e.PartList())
}

// PartList names each part and what it changes, separated by semicolons, for
// the callers that render the refusal with its §6.10 code.
func (e *KeyMigrationRequiredError) PartList() string {
	var names []string
	for _, p := range e.Parts {
		names = append(names, p.Record+" ("+strings.Join(p.Changes, ", ")+")")
	}
	return strings.Join(names, "; ")
}

// Unwrap returns ErrLayerKeysMigrationRequired.
func (e *KeyMigrationRequiredError) Unwrap() error { return ErrLayerKeysMigrationRequired }

// NewerReleaseError reports the records of key migrations this build does
// not know.
type NewerReleaseError struct {
	Records []string
}

// Error names the records.
func (e *NewerReleaseError) Error() string {
	return fmt.Sprintf("%v: %s", ErrStoreFromNewerRelease, strings.Join(e.Records, ", "))
}

// Unwrap returns ErrStoreFromNewerRelease.
func (e *NewerReleaseError) Unwrap() error { return ErrStoreFromNewerRelease }

// KeyMigrations is the store side of the §13.4 key migrations.
type KeyMigrations interface {
	// MigrateKeys runs, in order, every part of every key migration this
	// build knows that lacks its record. It first refuses a store that
	// records a key migration the build does not know, with a
	// NewerReleaseError, and then, when allowChanges is false and a missing
	// part must change a key, an index, or rows, with a
	// KeyMigrationRequiredError; either refusal writes nothing. Each part
	// runs in one transaction that first claims the part by inserting its
	// record, then checks the current form of each key and index, changes
	// what is still in the old form, and commits. A part another run
	// committed is skipped. A run that stops leaves its committed parts,
	// which the next run skips. vec is the vector store the vector-keys-1
	// parts change.
	MigrateKeys(ctx context.Context, allowChanges bool, vec VectorKeyTarget) (KeyMigrationReport, error)
}

// unknownKeyMigrations returns the names among records that carry a key
// migration prefix and name a migration this build does not know, sorted.
func unknownKeyMigrations(records []string) []string {
	var out []string
	for _, r := range records {
		migration, _, _ := strings.Cut(r, "/")
		if !hasKeyMigrationPrefix(migration) || isKnownKeyMigration(migration) {
			continue
		}
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}

func hasKeyMigrationPrefix(name string) bool {
	for _, p := range keyMigrationPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func isKnownKeyMigration(name string) bool {
	for _, k := range knownKeyMigrations {
		if name == k {
			return true
		}
	}
	return false
}

// refuseChanges returns a KeyMigrationRequiredError for the parts in pending
// that must change something, or nil when none must.
func refuseChanges(pending []KeyPart) error {
	var must []KeyPart
	for _, p := range pending {
		if len(p.Changes) > 0 {
			must = append(must, p)
		}
	}
	if len(must) == 0 {
		return nil
	}
	return &KeyMigrationRequiredError{Parts: must}
}

// keyTx is the subset of *sql.DB and *sql.Tx through which a key-migration
// run issues every statement, its reads before the parts included.
type keyTx interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// keyFaultHook is embedded in each SQL store. Its keyTxFault, when a test
// sets it, wraps every handle a key-migration run of that store issues
// statements through, so a test can fail any one of them. The hook belongs to
// one store rather than to the package so that fault sweeps over many stores
// can run in parallel. It is nil outside tests.
type keyFaultHook struct {
	keyTxFault func(keyTx) keyTx
}

// faultable returns ex, wrapped by keyTxFault when a test set it.
func (h keyFaultHook) faultable(ex keyTx) keyTx {
	if h.keyTxFault != nil {
		return h.keyTxFault(ex)
	}
	return ex
}

// keyPartHook, when a test sets it, runs before each part commits; an error
// rolls the part back and stops the run, as a run killed in that part stops.
var keyPartHook func(record string) error

// beforeKeyPartCommit runs keyPartHook for record.
func beforeKeyPartCommit(record string) error {
	if keyPartHook == nil {
		return nil
	}
	return keyPartHook(record)
}

// recordStamp is the applied_at value a part's record carries.
func recordStamp() time.Time { return time.Now().UTC() }

// MigrateKeys refuses a store that records a key migration this build does
// not know, and records the build's rollback floor with each part it
// commits (§13.4 Rollback floors). The in-memory store keeps no state across processes, so every
// table starts in the form of the running build: layer-keys-1 has no work,
// and layer-copies-1 finds no transitional index and writes only its record.
// Its one vector-keys-1 part captures one re-key entry per manifest row the
// store holds, which a store that starts empty has none of, and records the
// part.
//
// Spec: §13.4 (Key migrations)
func (s *Memory) MigrateKeys(_ context.Context, allowChanges bool, _ VectorKeyTarget) (KeyMigrationReport, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var names []string
	for name, set := range s.migrations {
		if set {
			names = append(names, name)
		}
	}
	if unknown := unknownKeyMigrations(names); len(unknown) > 0 {
		return KeyMigrationReport{}, &NewerReleaseError{Records: unknown}
	}
	var report KeyMigrationReport
	if !s.migrations[KeyMigrationVectorKeys] {
		part := KeyPart{Record: KeyMigrationVectorKeys}
		if len(s.manifests) > 0 {
			part.Changes = []string{changeVectorRekey}
		}
		if !allowChanges {
			if err := refuseChanges([]KeyPart{part}); err != nil {
				return KeyMigrationReport{}, err
			}
		}
		if part.Changes != nil {
			tenants := map[string]bool{}
			for _, m := range s.manifests {
				tenants[m.TenantID] = true
			}
			for t := range tenants {
				s.captureVectorRekeyLocked(t)
			}
		}
		s.migrations[FloorRecord()] = true
		s.migrations[KeyMigrationVectorKeys] = true
		report.Parts = append(report.Parts, part)
	}
	if !s.migrations[KeyMigrationLayerCopies] {
		s.migrations[FloorRecord()] = true
		s.migrations[KeyMigrationLayerCopies] = true
		report.Parts = append(report.Parts, KeyPart{Record: KeyMigrationLayerCopies})
	}
	return report, nil
}
