package store

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// vecFault fails the failAt-th call, counting from 1 with the statements
// that the store's keyTxFault counts, of a collocated backend's key part.
type vecFault struct {
	inner  vector.KeyMigrator
	calls  *int
	failAt int
}

func (f vecFault) fail() bool {
	*f.calls++
	return *f.calls == f.failAt
}

func (f vecFault) BeginKeyPart(ctx context.Context) (vector.KeyPartTx, error) {
	if f.fail() {
		return nil, errStatementFault
	}
	tx, err := f.inner.BeginKeyPart(ctx)
	if err != nil {
		return nil, err
	}
	return vecFaultTx{KeyPartTx: tx, f: f}, nil
}

// vecFaultTx fails the calls of one part as vecFault counts them.
type vecFaultTx struct {
	vector.KeyPartTx
	f vecFault
}

func (t vecFaultTx) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	if t.f.fail() {
		return nil, errStatementFault
	}
	return t.KeyPartTx.ExecContext(ctx, q, args...)
}

func (t vecFaultTx) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	if t.f.fail() {
		return nil, errStatementFault
	}
	return t.KeyPartTx.QueryContext(ctx, q, args...)
}

func (t vecFaultTx) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	if t.f.fail() {
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		return t.KeyPartTx.QueryRowContext(cancelled, q, args...)
	}
	return t.KeyPartTx.QueryRowContext(ctx, q, args...)
}

func (t vecFaultTx) Tenants(ctx context.Context) ([]string, error) {
	if t.f.fail() {
		return nil, errStatementFault
	}
	return t.KeyPartTx.Tenants(ctx)
}

func (t vecFaultTx) Rows(ctx context.Context, tenantID string) ([]vector.RowKey, error) {
	if t.f.fail() {
		return nil, errStatementFault
	}
	return t.KeyPartTx.Rows(ctx, tenantID)
}

func (t vecFaultTx) Backfill(ctx context.Context, tenantID string, assign []vector.LayerAssignment, drop []vector.RowKey) error {
	if t.f.fail() {
		return errStatementFault
	}
	return t.KeyPartTx.Backfill(ctx, tenantID, assign, drop)
}

func (t vecFaultTx) KeyChanges(ctx context.Context) ([]string, error) {
	if t.f.fail() {
		return nil, errStatementFault
	}
	return t.KeyPartTx.KeyChanges(ctx)
}

func (t vecFaultTx) TransitionalIndex(ctx context.Context) (bool, error) {
	if t.f.fail() {
		return false, errStatementFault
	}
	return t.KeyPartTx.TransitionalIndex(ctx)
}

func (t vecFaultTx) DropTransitionalIndex(ctx context.Context) error {
	if t.f.fail() {
		return errStatementFault
	}
	return t.KeyPartTx.DropTransitionalIndex(ctx)
}

func (t vecFaultTx) RebuildKey(ctx context.Context, changes []string) error {
	if t.f.fail() {
		return errStatementFault
	}
	return t.KeyPartTx.RebuildKey(ctx, changes)
}

func (t vecFaultTx) Commit() error {
	if t.f.fail() {
		_ = t.Rollback()
		return errStatementFault
	}
	return t.KeyPartTx.Commit()
}

// vkFaultCase is one store and vector backend that a vector-keys-1 run
// migrates, opened fresh for each faulted run.
type vkFaultCase struct {
	open     func(t *testing.T) (Store, vector.KeyMigrator, VectorKeyTarget)
	migrated func(t *testing.T, s Store, v vector.KeyMigrator) bool
}

// runVectorKeyFaults runs vector-keys-1 on a fresh store for each call of a
// clean run, failing that call, and reports each faulted run that returned
// no error and each store that a clean run afterwards did not migrate.
func runVectorKeyFaults(t *testing.T, c vkFaultCase) (int, []string) {
	t.Helper()
	ctx := context.Background()
	run := func(t *testing.T, failAt int, calls *int) error {
		s, v, target := c.open(t)
		defer func() {
			if cl, ok := s.(io.Closer); ok {
				_ = cl.Close()
			}
		}()
		setKeyTxFault(t, s, func(ex keyTx) keyTx { return keyFault{ex: ex, calls: calls, failAt: failAt} })
		if len(target.Tables) > 0 {
			target.Tables[0].Migrator = vecFault{inner: v, calls: calls, failAt: failAt}
		}
		_, err := s.MigrateKeys(ctx, true, target)
		setKeyTxFault(t, s, nil)
		if failAt == 0 {
			return err
		}
		if err == nil {
			return fmt.Errorf("no error")
		}
		if len(target.Tables) > 0 {
			target.Tables[0].Migrator = v
		}
		if _, err := s.MigrateKeys(ctx, true, target); err != nil || !c.migrated(t, s, v) {
			return fmt.Errorf("resume %v", err)
		}
		return nil
	}
	calls := 0
	if err := run(t, 0, &calls); err != nil {
		t.Fatalf("clean run: %v", err)
	}
	total := calls
	bad := sweepPositions(t, total, func(t *testing.T, at int) string {
		calls := 0
		if err := run(t, at, &calls); err != nil {
			return fmt.Sprintf("call %d: %v", at, err)
		}
		return ""
	})
	return total, bad
}

// Spec: §13.4 (Key migrations) — a vector-keys-1 run that fails at any call,
// a read of the records, a read of the vectors or the keys, a backfill, a key
// rebuild, a capture, or a commit, reports the failure and records no part
// it did not commit, and the next run finishes the migration: on SQLite with
// sqlite-vec in the store's file and with a managed backend.
func TestVectorKeys_EveryCallFailureIsReportedSQLite(t *testing.T) {
	const tenant = "c9339ace-3628-5d75-9fce-9131b6e93305"
	openPR4 := func(t *testing.T) (*SQLite, string) {
		path := loadSQLiteDump(t, "sqlite-0.7.0.sql")
		s, err := OpenSQLite(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.MigrateKeys(context.Background(), true, VectorKeyTarget{}); err != nil {
			t.Fatal(err)
		}
		// A store that a PR 4 build migrated records layer-keys-1 alone.
		for _, m := range []string{KeyMigrationVectorKeys, KeyMigrationLayerCopies} {
			if err := s.SetDataMigrationApplied(context.Background(), m, false); err != nil {
				t.Fatal(err)
			}
		}
		return s, path
	}
	recorded := func(t *testing.T, s Store) bool {
		return slicesContain(sqliteRecords(t, s.(*SQLite)), KeyMigrationVectorKeys)
	}
	for name, c := range map[string]vkFaultCase{
		"sqlite-vec": {
			open: func(t *testing.T) (Store, vector.KeyMigrator, VectorKeyTarget) {
				s, path := openPR4(t)
				v := sqliteOldVectors(t, path, vkSeeds(tenant))
				return s, v, VectorKeyTarget{Tables: []VectorTable{{Migrator: v, SharesDatabase: true}}}
			},
			migrated: func(t *testing.T, s Store, v vector.KeyMigrator) bool {
				db := v.(*vector.SQLiteVec).DB()
				return recorded(t, s) && vkRows(t, db, "vec_index") == vkWant(t, s.(*SQLite).db, `?`, "manifests", tenant)
			},
		},
		"sqlite-vec in its own file": {
			open: func(t *testing.T) (Store, vector.KeyMigrator, VectorKeyTarget) {
				s, _ := openPR4(t)
				v := sqliteOldVectors(t, filepath.Join(t.TempDir(), "vectors.db"), vkSeeds(tenant))
				return s, v, VectorKeyTarget{Tables: []VectorTable{{Migrator: v}}}
			},
			migrated: func(t *testing.T, s Store, v vector.KeyMigrator) bool {
				db := v.(*vector.SQLiteVec).DB()
				return recorded(t, s) && vkRows(t, db, "vec_index") == vkWant(t, s.(*SQLite).db, `?`, "manifests", tenant)
			},
		},
		"managed": {
			open: func(t *testing.T) (Store, vector.KeyMigrator, VectorKeyTarget) {
				s, _ := openPR4(t)
				return s, nil, VectorKeyTarget{}
			},
			migrated: func(t *testing.T, s Store, _ vector.KeyMigrator) bool {
				entries, err := s.ListVectorRekey(context.Background(), nil, 0)
				return recorded(t, s) && err == nil && len(entries) > 0
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			total, bad := runVectorKeyFaults(t, c)
			if total < 4 || len(bad) != 0 {
				t.Errorf("%d calls; failures not reported or not resumed: %v", total, bad)
			}
		})
	}
}

// Spec: §13.4 (Key migrations) — the Postgres form of
// TestVectorKeys_EveryCallFailureIsReportedSQLite, with pgvector in another
// database, whose parts commit there and then write their records, and with a
// managed backend.
func TestVectorKeys_EveryCallFailureIsReportedPostgres(t *testing.T) {
	if os.Getenv("PODIUM_POSTGRES_DSN") == "" {
		t.Skip("PODIUM_POSTGRES_DSN unset")
	}
	openPR4 := func(t *testing.T) *Postgres {
		p := openPG(t, pgDatabase(t, "postgres-main.sql"))
		if _, err := p.MigrateKeys(context.Background(), true, VectorKeyTarget{}); err != nil {
			t.Fatal(err)
		}
		if _, err := p.db.Exec(`DELETE FROM public.data_migrations WHERE name LIKE 'vector-keys-%' OR name LIKE 'layer-copies-%'`); err != nil {
			t.Fatal(err)
		}
		return p
	}
	complete := "transitional=[] records=[layer-copies-1/acme,layer-copies-1/globex,layer-copies-1/public,layer-keys-1/acme,layer-keys-1/globex," +
		"layer-keys-1/public,vector-keys-1/acme,vector-keys-1/globex,vector-keys-1/key]"
	seeds := []vkSeed{{"acme", "finance/ap/pay-invoice", "1.0.0"}, {"acme", "ghost", "1.0.0"}, {"globex", "x", "@domain"}}
	for name, c := range map[string]vkFaultCase{
		"pgvector": {
			open: func(t *testing.T) (Store, vector.KeyMigrator, VectorKeyTarget) {
				p := openPR4(t)
				v := pgOldVectors(t, pgDatabase(t, ""), seeds)
				return p, v, VectorKeyTarget{Tables: []VectorTable{{Migrator: v}}}
			},
			migrated: func(t *testing.T, s Store, v vector.KeyMigrator) bool {
				return vkRows(t, v.(*vector.PgVector).DB(), "vec_artifacts") == "acme org-defaults/finance/ap/pay-invoice@1.0.0" &&
					len(vkKeyChanges(t, v)) == 0 && pgFormHasSuffix(t, s.(*Postgres), complete)
			},
		},
		"managed": {
			open: func(t *testing.T) (Store, vector.KeyMigrator, VectorKeyTarget) {
				return openPR4(t), nil, VectorKeyTarget{}
			},
			migrated: func(t *testing.T, s Store, _ vector.KeyMigrator) bool {
				entries, err := s.ListVectorRekey(context.Background(), nil, 0)
				return err == nil && len(entries) == 3 && pgFormHasSuffix(t, s.(*Postgres), complete)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			total, bad := runVectorKeyFaults(t, c)
			if total < 4 || len(bad) != 0 {
				t.Errorf("%d calls; failures not reported or not resumed: %v", total, bad)
			}
		})
	}
}

// pgFormHasSuffix reports whether the store's form ends with suffix.
func pgFormHasSuffix(t *testing.T, p *Postgres, suffix string) bool {
	t.Helper()
	form := pgForm(t, p)
	return len(form) >= len(suffix) && form[len(form)-len(suffix):] == suffix
}
