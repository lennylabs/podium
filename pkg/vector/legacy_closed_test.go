package vector_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// Spec: §4.7 — a collocated store that cannot be read reports the failure to
// the startup repair as ErrUnreachable rather than as "no layerless rows".
func TestLayerBackfiller_ReportsUnreadableStore(t *testing.T) {
	ctx := context.Background()
	sqlite, err := vector.OpenSQLiteVec(vector.SQLiteVecConfig{Path: filepath.Join(t.TempDir(), "v.db"), Dimensions: 2})
	if err != nil {
		t.Fatal(err)
	}
	_ = sqlite.Close()
	backends := map[string]vector.LayerBackfiller{"sqlite-vec": sqlite}
	if _, ok := pgVectorDSN(); ok {
		scope := openPgSchema(t, 2)
		t.Cleanup(scope.close)
		pg := scope.pg
		_ = pg.DB().Close()
		backends["pgvector"] = pg
	}
	for name, b := range backends {
		if _, err := b.RowsWithoutLayer(ctx, "t"); !errors.Is(err, vector.ErrUnreachable) {
			t.Errorf("%s: RowsWithoutLayer on a closed store = %v, want ErrUnreachable", name, err)
		}
	}
}
