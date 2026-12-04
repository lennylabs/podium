package vector_test

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// keyPartView begins a part on km and reports its tenants, the rows of tenant
// t, and the key changes, then rolls it back.
func keyPartView(t *testing.T, km vector.KeyMigrator) string {
	t.Helper()
	ctx := context.Background()
	tx, err := km.BeginKeyPart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	tenants, terr := tx.Tenants(ctx)
	rows, rerr := tx.Rows(ctx, "t")
	changes, cerr := tx.KeyChanges(ctx)
	return fmt.Sprintf("tenants=%v rows=%v changes=%v errs=%v %v %v", tenants, rows, changes, terr, rerr, cerr)
}

// Spec: §13.4 (Key migrations) — a migration-only open of a sqlite-vec file
// creates no table, so a file without vec_index has nothing to change, and on
// a file whose vec_index an earlier release created it adds the layer column
// and the transitional index, so the key part finds the key alone to change.
func TestOpenSQLiteVecForKeys(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "podium.db")
	v, err := vector.OpenSQLiteVecForKeys(empty)
	if err != nil {
		t.Fatal(err)
	}
	gotEmpty := keyPartView(t, v)
	_ = v.Close()

	old := filepath.Join(t.TempDir(), "podium.db")
	db, err := sql.Open("sqlite3", old)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE vec_index (tenant_id TEXT NOT NULL, artifact_id TEXT NOT NULL, version TEXT NOT NULL,
		rowid INTEGER NOT NULL, PRIMARY KEY (tenant_id, artifact_id, version));
		INSERT INTO vec_index VALUES ('t', 'a', '1.0.0', 1);`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	v, err = vector.OpenSQLiteVecForKeys(old)
	if err != nil {
		t.Fatal(err)
	}
	gotOld := keyPartView(t, v)
	_ = v.Close()
	want := "tenants=[] rows=[] changes=[] errs=<nil> <nil> <nil>|tenants=[t] rows=[{ a 1.0.0}] changes=[vec_index key] errs=<nil> <nil> <nil>"
	if got := gotEmpty + "|" + gotOld; got != want {
		t.Errorf("migration-only opens:\n%s\nwant:\n%s", got, want)
	}
	if _, err := vector.OpenSQLiteVecForKeys(filepath.Join(t.TempDir(), "missing", "podium.db")); err == nil {
		t.Errorf("open in a missing directory succeeded")
	}
}

// Spec: §13.4 (Key migrations) — the pgvector form of
// TestOpenSQLiteVecForKeys, and an unreachable server fails the open.
func TestOpenPgVectorForKeys(t *testing.T) {
	if _, err := vector.OpenPgVectorForKeys(context.Background(), "postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"); err == nil {
		t.Errorf("open on an unreachable server succeeded")
	}
	dsn := newPgVectorDatabase(t)
	v, err := vector.OpenPgVectorForKeys(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	gotEmpty := keyPartView(t, v)
	if _, err := v.DB().Exec(`CREATE EXTENSION IF NOT EXISTS vector;
		CREATE TABLE vec_artifacts (tenant_id TEXT NOT NULL, artifact_id TEXT NOT NULL, version TEXT NOT NULL,
			embedding vector(2) NOT NULL, PRIMARY KEY (tenant_id, artifact_id, version));
		INSERT INTO vec_artifacts VALUES ('t', 'a', '1.0.0', '[1,0]');`); err != nil {
		t.Fatal(err)
	}
	_ = v.Close()
	v, err = vector.OpenPgVectorForKeys(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	gotOld := keyPartView(t, v)
	_ = v.Close()
	want := "tenants=[] rows=[] changes=[] errs=<nil> <nil> <nil>|tenants=[t] rows=[{ a 1.0.0}] changes=[vec_artifacts key] errs=<nil> <nil> <nil>"
	if got := gotEmpty + "|" + gotOld; got != want {
		t.Errorf("migration-only opens:\n%s\nwant:\n%s", got, want)
	}
}
