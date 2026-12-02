package vector_test

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// Spec: §13.4 (Key migrations) — a backfill reports a layer write the
// database refuses.
func TestKeyPart_BackfillReportsRefusedStatements(t *testing.T) {
	ctx := context.Background()
	row := vector.RowKey{ArtifactID: "a", Version: "1.0.0"}
	var got []string
	for _, trigger := range []string{
		`CREATE TRIGGER refuse BEFORE UPDATE ON vec_index BEGIN SELECT RAISE(FAIL, 'refused'); END`,
	} {
		v, err := vector.OpenSQLiteVec(vector.SQLiteVecConfig{Path: filepath.Join(t.TempDir(), "podium.db"), Dimensions: 2})
		if err != nil {
			t.Fatal(err)
		}
		if err := v.Put(ctx, "t", "", "a", "1.0.0", []float32{1, 0}); err != nil {
			t.Fatal(err)
		}
		if _, err := v.DB().Exec(trigger); err != nil {
			t.Fatal(err)
		}
		tx, err := v.BeginKeyPart(ctx)
		if err != nil {
			t.Fatal(err)
		}
		assign := tx.Backfill(ctx, "t", []vector.LayerAssignment{{Row: row, Layer: "L"}}, nil)
		drop := tx.Backfill(ctx, "t", nil, []vector.RowKey{row})
		_ = tx.Rollback()
		_ = v.Close()
		got = append(got, fmt.Sprintf("%v,%v", assign != nil, drop != nil))
	}
	if want := "[true,false]"; fmt.Sprint(got) != want {
		t.Errorf("refused (assign, drop) = %v, want %s", got, want)
	}
}

// Spec: §13.4 (Key migrations) — a migration-only open reports a vector
// table it cannot bring to the form the migration reads: a sqlite-vec index
// or a pgvector table whose rows break the transitional unique index.
func TestOpenForKeys_ReportsTablesItCannotPrepare(t *testing.T) {
	var opened []string
	for name, stmts := range map[string]string{
		"duplicates": `CREATE TABLE vec_index (tenant_id TEXT, artifact_id TEXT, version TEXT, rowid INTEGER); INSERT INTO vec_index VALUES ('t', 'a', '1', 1), ('t', 'a', '1', 2)`,
	} {
		path := filepath.Join(t.TempDir(), "podium.db")
		db, err := sql.Open("sqlite3", path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(stmts); err != nil {
			t.Fatal(err)
		}
		_ = db.Close()
		if v, err := vector.OpenSQLiteVecForKeys(path); err == nil {
			_ = v.Close()
			opened = append(opened, "sqlite "+name)
		}
	}
	if _, ok := pgVectorDSN(); ok {
		dsn := newPgVectorDatabase(t)
		db, err := sql.Open("postgres", dsn)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`CREATE TABLE vec_artifacts (tenant_id TEXT, artifact_id TEXT, version TEXT);
			INSERT INTO vec_artifacts VALUES ('t', 'a', '1'), ('t', 'a', '1')`); err != nil {
			t.Fatal(err)
		}
		_ = db.Close()
		if v, err := vector.OpenPgVectorForKeys(context.Background(), dsn); err == nil {
			_ = v.Close()
			opened = append(opened, "pgvector duplicates")
		}
	}
	if len(opened) != 0 {
		t.Errorf("opens that reported no error: %v", opened)
	}
}
