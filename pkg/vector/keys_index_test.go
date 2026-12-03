package vector_test

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// transitionalIndexLifecycle reads, on a table the schema setup created, the
// key changes and whether the transitional index stands; adds the index
// through RebuildKey; drops it; and reads again after each step.
func transitionalIndexLifecycle(t *testing.T, km vector.KeyMigrator) string {
	t.Helper()
	ctx := context.Background()
	tx, err := km.BeginKeyPart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	changes, cerr := tx.KeyChanges(ctx)
	before, berr := tx.TransitionalIndex(ctx)
	rerr := tx.RebuildKey(ctx, []string{vector.ChangeTransitionalIndex})
	added, aerr := tx.TransitionalIndex(ctx)
	derr := tx.DropTransitionalIndex(ctx)
	dropped, dperr := tx.TransitionalIndex(ctx)
	return fmt.Sprintf("changes=%v index=%v added=%v dropped=%v errs=%v %v %v %v %v %v", changes, before, added, dropped, cerr, berr, rerr, aerr, derr, dperr)
}

// Spec: §13.4 (Key migrations) — the schema setup creates a vector table in
// the per-layer form with no transitional index, and an absent index is no
// change of the key part. The key part adds the index only when the store
// asks for it, which it does beside a key change while layer-copies-1 is not
// recorded, and layer-copies-1 drops it. A database that holds no vector
// table holds no index, and a drop there changes nothing.
func TestKeyPart_TransitionalIndexLifecycle(t *testing.T) {
	ctx := context.Background()
	want := "changes=[] index=false added=true dropped=false errs=<nil> <nil> <nil> <nil> <nil> <nil>"
	v, err := vector.OpenSQLiteVec(vector.SQLiteVecConfig{Path: filepath.Join(t.TempDir(), "podium.db"), Dimensions: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = v.Close() }()
	if got := transitionalIndexLifecycle(t, v); got != want {
		t.Errorf("sqlite-vec: %s, want %s", got, want)
	}
	empty, err := vector.OpenSQLiteVecForKeys(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = empty.Close() }()
	tx, err := empty.BeginKeyPart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	held, herr := tx.TransitionalIndex(ctx)
	if derr := tx.DropTransitionalIndex(ctx); held || herr != nil || derr != nil {
		t.Errorf("sqlite-vec with no table: index=%v %v drop=%v", held, herr, derr)
	}
	_ = tx.Rollback()
	if _, ok := pgVectorDSN(); !ok {
		return
	}
	dsn := newPgVectorDatabase(t)
	p, err := vector.OpenPgVector(vector.PgVectorConfig{DSN: dsn, Dimensions: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	if got := transitionalIndexLifecycle(t, p); got != want {
		t.Errorf("pgvector: %s, want %s", got, want)
	}
	pEmpty, err := vector.OpenPgVectorForKeys(ctx, newPgVectorDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pEmpty.Close() }()
	ptx, err := pEmpty.BeginKeyPart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	held, herr = ptx.TransitionalIndex(ctx)
	if derr := ptx.DropTransitionalIndex(ctx); held || herr != nil || derr != nil {
		t.Errorf("pgvector with no table: index=%v %v drop=%v", held, herr, derr)
	}
	_ = ptx.Rollback()
}
