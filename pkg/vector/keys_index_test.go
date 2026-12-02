package vector_test

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// rebuildMissingIndex drops the transitional index through db, reads what the
// key part would change, rebuilds it, and reads again.
func rebuildMissingIndex(t *testing.T, km vector.KeyMigrator, drop func() error) string {
	t.Helper()
	ctx := context.Background()
	if err := drop(); err != nil {
		t.Fatal(err)
	}
	tx, err := km.BeginKeyPart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	before, berr := tx.KeyChanges(ctx)
	rerr := tx.RebuildKey(ctx, before)
	after, aerr := tx.KeyChanges(ctx)
	cerr := tx.Commit()
	return fmt.Sprintf("before=%v after=%v errs=%v %v %v %v", before, after, berr, rerr, aerr, cerr)
}

// Spec: §13.4 (Key migrations) — a vector table in the per-layer form whose
// transitional index is missing has the index alone to change, and the key
// part creates it.
func TestKeyPart_MissingTransitionalIndex(t *testing.T) {
	v, err := vector.OpenSQLiteVec(vector.SQLiteVecConfig{Path: filepath.Join(t.TempDir(), "podium.db"), Dimensions: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = v.Close() }()
	got := rebuildMissingIndex(t, v, func() error {
		_, err := v.DB().Exec(`DROP INDEX uq_vec_index_artifact_version`)
		return err
	})
	if want := "before=[uq_vec_index_artifact_version] after=[] errs=<nil> <nil> <nil> <nil>"; got != want {
		t.Errorf("sqlite-vec: %s, want %s", got, want)
	}
	if _, ok := pgVectorDSN(); !ok {
		return
	}
	p, err := vector.OpenPgVector(vector.PgVectorConfig{DSN: newPgVectorDatabase(t), Dimensions: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	got = rebuildMissingIndex(t, p, func() error {
		_, err := p.DB().Exec(`DROP INDEX uq_vec_artifacts_artifact_version`)
		return err
	})
	if want := "before=[uq_vec_artifacts_artifact_version] after=[] errs=<nil> <nil> <nil> <nil>"; got != want {
		t.Errorf("pgvector: %s, want %s", got, want)
	}
}
