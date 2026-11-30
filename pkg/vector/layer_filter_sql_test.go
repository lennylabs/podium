package vector

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lib/pq"
)

// Spec: §4.7 — the sqlite-vec KNN selects its k rows among the rows the tenant
// and the layer filter admit. Rows of another tenant or of a filtered-out layer
// that sit nearer the query do not take the place of the caller's rows; before
// the filter moved into the KNN, a query fetched the nearest rows of the whole
// table and dropped the other tenants' rows afterwards.
func TestSQLiteVec_FilterAppliesBeforeTopK(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	v, err := OpenSQLiteVec(SQLiteVecConfig{Path: filepath.Join(t.TempDir(), "vec.db"), Dimensions: 4})
	if err != nil {
		t.Fatalf("OpenSQLiteVec: %v", err)
	}
	t.Cleanup(func() { _ = v.Close() })
	q := []float32{1, 0, 0, 0}
	for i := range 30 {
		if err := v.Put(ctx, "other", "pub", fmt.Sprintf("o%d", i), "1.0.0", q); err != nil {
			t.Fatal(err)
		}
		if err := v.Put(ctx, "t", "hidden", fmt.Sprintf("h%d", i), "1.0.0", q); err != nil {
			t.Fatal(err)
		}
	}
	if err := v.Put(ctx, "t", "pub", "mine", "1.0.0", []float32{1, 1, 0, 0}); err != nil {
		t.Fatal(err)
	}
	got, err := v.Query(ctx, "t", q, 1, Layers("pub"))
	if err != nil || len(got) != 1 || got[0].ArtifactID != "mine" || got[0].Layer != "pub" {
		t.Fatalf("Query(t, Layers(pub), topK 1) = %+v, %v; want mine", got, err)
	}
	got, err = v.QueryModel(ctx, "t", q, 1, "m", Layers("pub"))
	if err != nil || len(got) != 1 || got[0].ArtifactID != "mine" {
		t.Fatalf("QueryModel(t, Layers(pub), topK 1) = %+v, %v; want mine", got, err)
	}
	if got, err := v.Query(ctx, "t", q, 5, Filter{}); err != nil || got != nil {
		t.Fatalf("Query(zero Filter) = %+v, %v; want nil, nil", got, err)
	}
}

// Spec: §4.7 — opening a sqlite-vec database whose vec_index predates the
// layer column adds the column; the rows written before it keep the empty
// layer, which only AnyLayer matches.
func TestSQLiteVec_MigratesLayerColumn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "vec.db")
	registerDriver()
	db, err := sql.Open("sqlite3-with-vec", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		`CREATE VIRTUAL TABLE vec_artifacts USING vec0(embedding float[4])`,
		`CREATE TABLE vec_index (tenant_id TEXT NOT NULL, artifact_id TEXT NOT NULL, version TEXT NOT NULL,
			rowid INTEGER NOT NULL, model_id TEXT NOT NULL DEFAULT '', PRIMARY KEY (tenant_id, artifact_id, version))`,
	} {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	res, err := db.Exec(`INSERT INTO vec_artifacts (embedding) VALUES (?)`, serialize([]float32{1, 0, 0, 0}))
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if _, err := db.Exec(`INSERT INTO vec_index (tenant_id, artifact_id, version, rowid) VALUES ('t', 'legacy', '1.0.0', ?)`, id); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	v, err := OpenSQLiteVec(SQLiteVecConfig{Path: path, Dimensions: 4})
	if err != nil {
		t.Fatalf("OpenSQLiteVec over an earlier schema: %v", err)
	}
	t.Cleanup(func() { _ = v.Close() })
	q := []float32{1, 0, 0, 0}
	if got, err := v.Query(ctx, "t", q, 5, Layers("")); err != nil || len(got) != 1 {
		// Layers("") names the empty layer explicitly; a caller never does,
		// but the column holds the empty string for the legacy row.
		t.Fatalf("Query(Layers(\"\")) = %+v, %v; want the legacy row", got, err)
	}
	if got, err := v.Query(ctx, "t", q, 5, Layers("pub")); err != nil || len(got) != 0 {
		t.Fatalf("Query(Layers(pub)) = %+v, %v; want no rows", got, err)
	}
	if got, err := v.Query(ctx, "t", q, 5, AnyLayer()); err != nil || len(got) != 1 || got[0].Layer != "" {
		t.Fatalf("Query(AnyLayer) = %+v, %v; want the legacy row with no layer", got, err)
	}
}

// Spec: §4.7 — the pgvector statement restricts the tenant's rows to the
// filter's layers and, when set, to the model before the ORDER BY selects the
// top K. AnyLayer adds no layer condition.
func TestPgQuery_LayerAndModelConditions(t *testing.T) {
	t.Parallel()
	q, args := pgQuery("[1,0]", "t", 5, "m", Layers("a", "b"))
	if !strings.Contains(q, "AND layer = ANY($3)") || !strings.Contains(q, "AND (model_id = $4 OR model_id = '')") || !strings.HasSuffix(q, "LIMIT $5") {
		t.Errorf("statement:\n%s", q)
	}
	wantArgs := []any{"[1,0]", "t", pq.Array([]string{"a", "b"}), "m", 5}
	if !reflect.DeepEqual(args, wantArgs) {
		t.Errorf("args = %#v, want %#v", args, wantArgs)
	}
	q, args = pgQuery("[1,0]", "t", 5, "", AnyLayer())
	if strings.Contains(q, "layer =") || strings.Contains(q, "model_id =") || !strings.HasSuffix(q, "LIMIT $3") || len(args) != 3 {
		t.Errorf("AnyLayer statement:\n%s\nargs %v", q, args)
	}
}
