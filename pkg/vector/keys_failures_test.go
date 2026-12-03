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

// Spec: §13.4 (Key migrations), §4.6 (Same-ID copies) — once layer-copies-1
// dropped the transitional index, a vector table holds the rows of two
// layers' copies of one artifact version, and both the registry's open and
// the migration-only open of such a table succeed, because neither creates
// the transitional index.
func TestOpenForKeys_OpensATableThatHoldsCopies(t *testing.T) {
	var refused []string
	for name, stmts := range map[string]string{
		"copies": `CREATE TABLE vec_index (tenant_id TEXT NOT NULL, artifact_id TEXT NOT NULL, version TEXT NOT NULL, rowid INTEGER NOT NULL,
			model_id TEXT NOT NULL DEFAULT '', layer TEXT NOT NULL DEFAULT '', PRIMARY KEY (tenant_id, layer, artifact_id, version));
			INSERT INTO vec_index (tenant_id, artifact_id, version, rowid, layer) VALUES ('t', 'a', '1', 1, 'A'), ('t', 'a', '1', 2, 'B')`,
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
		if v, err := vector.OpenSQLiteVecForKeys(path); err != nil {
			refused = append(refused, "sqlite for keys "+name+": "+err.Error())
		} else {
			_ = v.Close()
		}
		if v, err := vector.OpenSQLiteVec(vector.SQLiteVecConfig{Path: path, Dimensions: 2}); err != nil {
			refused = append(refused, "sqlite "+name+": "+err.Error())
		} else {
			_ = v.Close()
		}
	}
	if _, ok := pgVectorDSN(); ok {
		dsn := newPgVectorDatabase(t)
		db, err := sql.Open("postgres", dsn)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`CREATE EXTENSION IF NOT EXISTS vector;
			CREATE TABLE vec_artifacts (tenant_id TEXT NOT NULL, artifact_id TEXT NOT NULL, version TEXT NOT NULL,
				embedding vector(2) NOT NULL, model_id TEXT NOT NULL DEFAULT '', layer TEXT NOT NULL DEFAULT '',
				PRIMARY KEY (tenant_id, layer, artifact_id, version));
			INSERT INTO vec_artifacts (tenant_id, artifact_id, version, embedding, layer) VALUES ('t', 'a', '1', '[1,0]', 'A'), ('t', 'a', '1', '[0,1]', 'B')`); err != nil {
			t.Fatal(err)
		}
		_ = db.Close()
		if v, err := vector.OpenPgVectorForKeys(context.Background(), dsn); err != nil {
			refused = append(refused, "pgvector for keys: "+err.Error())
		} else {
			_ = v.Close()
		}
		if v, err := vector.OpenPgVector(vector.PgVectorConfig{DSN: dsn, Dimensions: 2}); err != nil {
			refused = append(refused, "pgvector: "+err.Error())
		} else {
			_ = v.Close()
		}
	}
	if len(refused) != 0 {
		t.Errorf("opens refused over copies: %v", refused)
	}
}
