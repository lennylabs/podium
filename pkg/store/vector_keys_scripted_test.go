package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// scriptedKeys is a collocated backend whose key parts hold no vector and
// report keyChanges from the begin numbered changesFrom on, so a run's check
// and its part can see different forms, as when another process changed the
// vector table between them. failBegin fails every begin.
type scriptedKeys struct {
	begins      int
	changesFrom int
	failBegin   bool
}

func (s *scriptedKeys) BeginKeyPart(context.Context) (vector.KeyPartTx, error) {
	if s.failBegin {
		return nil, errStatementFault
	}
	s.begins++
	return scriptedTx{changed: s.changesFrom > 0 && s.begins >= s.changesFrom}, nil
}

// scriptedTx is one part of scriptedKeys.
type scriptedTx struct{ changed bool }

func (scriptedTx) ExecContext(context.Context, string, ...any) (sql.Result, error) {
	return nil, errStatementFault
}

func (scriptedTx) QueryContext(context.Context, string, ...any) (*sql.Rows, error) {
	return nil, errStatementFault
}

func (scriptedTx) QueryRowContext(context.Context, string, ...any) *sql.Row { return nil }

func (scriptedTx) Tenants(context.Context) ([]string, error)             { return nil, nil }
func (scriptedTx) Rows(context.Context, string) ([]vector.RowKey, error) { return nil, nil }
func (scriptedTx) RebuildKey(context.Context, []string) error            { return nil }
func (scriptedTx) Commit() error                                         { return nil }
func (scriptedTx) Rollback() error                                       { return nil }
func (scriptedTx) Backfill(context.Context, string, []vector.LayerAssignment, []vector.RowKey) error {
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
		_, beginErr := open(t).MigrateKeys(ctx, false, VectorKeyTarget{Collocated: &scriptedKeys{failBegin: true}})
		_, runBeginErr := open(t).MigrateKeys(ctx, true, VectorKeyTarget{Collocated: &scriptedKeys{failBegin: true}})
		// A new store has one vector part to check, on SQLite the store's
		// one part and on Postgres the key part, so the second begin is the
		// part's own, which then finds the key in the old form.
		_, raceErr := open(t).MigrateKeys(ctx, false, VectorKeyTarget{Collocated: &scriptedKeys{changesFrom: 2}})
		got := fmt.Sprintf("begin=%v run begin=%v race=%v", beginErr != nil, runBeginErr != nil, errors.Is(raceErr, ErrLayerKeysMigrationRequired))
		if got != "begin=true run begin=true race=true" {
			t.Errorf("%s: %s (%v %v %v)", name, got, beginErr, runBeginErr, raceErr)
		}
	}
}
