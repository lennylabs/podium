package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/vector"
)

// scriptedKeys is a collocated backend whose key parts hold no vector and
// report keyChanges from the begin numbered changesFrom on, so a run's check
// and its part can see different forms, as when another process changed the
// vector table between them. failBegin fails every begin; tenants are the
// tenants its parts report, whose rows fail to read with failRows, and
// failCommit fails every commit. index is whether the table holds the
// transitional index, which a drop clears and whose check fails with
// failIndex, and dropped counts the drops.
type scriptedKeys struct {
	begins      int
	changesFrom int
	failBegin   bool
	tenants     []string
	failRows    bool
	failCommit  bool
	index       bool
	failIndex   bool
	dropped     int
}

func (s *scriptedKeys) BeginKeyPart(context.Context) (vector.KeyPartTx, error) {
	if s.failBegin {
		return nil, errStatementFault
	}
	s.begins++
	return scriptedTx{changed: s.changesFrom > 0 && s.begins >= s.changesFrom, keys: s}, nil
}

// scriptedTx is one part of scriptedKeys.
type scriptedTx struct {
	changed bool
	keys    *scriptedKeys
}

func (scriptedTx) ExecContext(context.Context, string, ...any) (sql.Result, error) {
	return nil, errStatementFault
}

func (scriptedTx) QueryContext(context.Context, string, ...any) (*sql.Rows, error) {
	return nil, errStatementFault
}

func (scriptedTx) QueryRowContext(context.Context, string, ...any) *sql.Row { return nil }

func (t scriptedTx) Tenants(context.Context) ([]string, error) { return t.keys.tenants, nil }
func (scriptedTx) RebuildKey(context.Context, []string) error  { return nil }

func (t scriptedTx) Rows(context.Context, string) ([]vector.RowKey, error) {
	if t.keys.failRows {
		return nil, errStatementFault
	}
	return nil, nil
}

func (t scriptedTx) Commit() error {
	if t.keys.failCommit {
		return errStatementFault
	}
	return nil
}
func (scriptedTx) Rollback() error { return nil }
func (scriptedTx) Backfill(context.Context, string, []vector.LayerAssignment, []vector.RowKey) error {
	return nil
}

func (t scriptedTx) TransitionalIndex(context.Context) (bool, error) {
	if t.keys.failIndex {
		return false, errStatementFault
	}
	return t.keys.index, nil
}

func (t scriptedTx) DropTransitionalIndex(context.Context) error {
	t.keys.index = false
	t.keys.dropped++
	return nil
}

func (t scriptedTx) KeyChanges(context.Context) ([]string, error) {
	if t.changed {
		return []string{"vec_index key"}, nil
	}
	return nil, nil
}

// Spec: §13.4 (Key migrations) — a run that may not change the store fails,
// writing nothing, when it cannot begin a part on the vector backend to
// check it, and refuses a part whose check found nothing to change and whose
// vector table another process changed before the part ran.
func TestVectorKeys_CheckAndRunSeeTheVectorTable(t *testing.T) {
	ctx := context.Background()
	type opener func(t *testing.T) Store
	stores := map[string]opener{"sqlite": func(t *testing.T) Store { return openTestSQLite(t) }}
	if os.Getenv("PODIUM_POSTGRES_DSN") != "" {
		stores["postgres"] = func(t *testing.T) Store { return openPG(t, pgDatabase(t, "")) }
	}
	for name, open := range stores {
		_, beginErr := open(t).MigrateKeys(ctx, false, VectorKeyTarget{Tables: []VectorTable{{Migrator: &scriptedKeys{failBegin: true}}}})
		_, runBeginErr := open(t).MigrateKeys(ctx, true, VectorKeyTarget{Tables: []VectorTable{{Migrator: &scriptedKeys{failBegin: true}}}})
		// A new store has one vector part to check, on SQLite the store's
		// one part and on Postgres the key part, so the second begin is the
		// part's own, which then finds the key in the old form.
		_, raceErr := open(t).MigrateKeys(ctx, false, VectorKeyTarget{Tables: []VectorTable{{Migrator: &scriptedKeys{changesFrom: 2}}}})
		got := fmt.Sprintf("begin=%v run begin=%v race=%v", beginErr != nil, runBeginErr != nil, errors.Is(raceErr, ErrLayerKeysMigrationRequired))
		if got != "begin=true run begin=true race=true" {
			t.Errorf("%s: %s (%v %v %v)", name, got, beginErr, runBeginErr, raceErr)
		}
	}
}

// Spec: §13.4 (Key migrations) — a run that may not change the store reports
// a layer-keys-1 check that cannot read the store, writing nothing; the
// memory store refuses a capture it may not write; and the purge of a removed
// version reports a re-key entry it cannot remove, keeping the version.
func TestVectorKeys_CheckAndPurgeFailures(t *testing.T) {
	ctx := context.Background()
	s := openTestSQLite(t)
	if _, err := s.db.Exec(`DROP TABLE vector_pending`); err != nil {
		t.Fatal(err)
	}
	_, sqliteErr := s.MigrateKeys(ctx, false, VectorKeyTarget{})
	m := NewMemory()
	if err := m.PutManifest(ctx, ManifestRecord{TenantID: "t", Layer: "L", ArtifactID: "a", Version: "1", ContentHash: "h", Type: "agent"}); err != nil {
		t.Fatal(err)
	}
	_, memErr := m.MigrateKeys(ctx, false, VectorKeyTarget{})

	purge := openTestSQLite(t)
	if err := purge.PutManifest(ctx, ManifestRecord{TenantID: "t", Layer: "L", ArtifactID: "a", Version: "1", ContentHash: "h", Type: "agent"}); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO vector_rekey (tenant_id, layer, artifact_id, version, content_hash) VALUES ('t', 'L', 'a', '1', 'h')`,
		`CREATE TRIGGER refuse BEFORE DELETE ON vector_rekey BEGIN SELECT RAISE(FAIL, 'refused'); END`,
		`UPDATE manifests SET deleted_at = '2020-01-01T00:00:00Z'`,
	} {
		if _, err := purge.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	due, err := SelectExpiredRemovals(ctx, purge, "t", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, purgeErr := purge.PurgeExpiredArtifactRemovals(ctx, "t", due)
	kept, _ := purge.ListManifestsIncludingDeleted(ctx, "t")
	got := fmt.Sprintf("sqlite check=%v memory=%v purge=%v kept=%d", sqliteErr != nil && strings.Contains(sqliteErr.Error(), "check layer-keys-1"),
		errors.Is(memErr, ErrLayerKeysMigrationRequired), purgeErr != nil, len(kept))
	if got != "sqlite check=true memory=true purge=true kept=1" {
		t.Errorf("%s (%v %v %v)", got, sqliteErr, memErr, purgeErr)
	}
	if os.Getenv("PODIUM_POSTGRES_DSN") == "" {
		return
	}
	// On Postgres every statement of a run that may not change the store
	// fails in turn, the checks of both migrations among them. open migrates
	// a fresh store and deletes its records; the hook is set after it, so the
	// clean count and each faulted run count the statements of the check
	// alone.
	open := func(t *testing.T) *Postgres {
		p := openPG(t, pgDatabase(t, "postgres-main.sql"))
		if _, err := p.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
			t.Fatal(err)
		}
		if _, err := p.db.Exec(`DELETE FROM public.data_migrations`); err != nil {
			t.Fatal(err)
		}
		return p
	}
	calls := 0
	clean := open(t)
	clean.keyTxFault = func(ex keyTx) keyTx { return keyFault{ex: ex, calls: &calls} }
	if _, err := clean.MigrateKeys(ctx, false, VectorKeyTarget{}); !errors.Is(err, ErrLayerKeysMigrationRequired) {
		t.Fatalf("clean check = %v, want the refusal of the capture", err)
	}
	total := calls
	silent := sweepPositions(t, total, func(t *testing.T, at int) string {
		p := open(t)
		calls := 0
		p.keyTxFault = func(ex keyTx) keyTx { return keyFault{ex: ex, calls: &calls, failAt: at} }
		_, err := p.MigrateKeys(ctx, false, VectorKeyTarget{})
		_ = p.Close()
		// A position past the check's last statement fails nothing and only
		// repeats the clean check, as when the clean count also counted the
		// statements of the setup migration.
		if calls < at {
			t.Errorf("statement %d: the check issued %d statements, so the fault never fired", at, calls)
		}
		if err == nil {
			return strconv.Itoa(at)
		}
		return ""
	})
	if total < 10 || len(silent) != 0 {
		t.Errorf("%d statements; faulted checks that returned no error: %v", total, silent)
	}
}
