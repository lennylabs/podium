package vector_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// keyPartErrors runs every statement of a key part on a transaction that has
// already ended and reports each one that returned no error.
func keyPartErrors(t *testing.T, km vector.KeyMigrator) []string {
	t.Helper()
	ctx := context.Background()
	tx, err := km.BeginKeyPart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	row := vector.RowKey{ArtifactID: "a", Version: "1.0.0"}
	var silent []string
	check := func(name string, err error) {
		if err == nil {
			silent = append(silent, name)
		}
	}
	_, err = tx.Tenants(ctx)
	check("Tenants", err)
	_, err = tx.Rows(ctx, "t")
	check("Rows", err)
	check("Backfill assign", tx.Backfill(ctx, "t", []vector.LayerAssignment{{Row: row, Layer: "L"}}, nil))
	check("Backfill drop", tx.Backfill(ctx, "t", nil, []vector.RowKey{row}))
	_, err = tx.KeyChanges(ctx)
	check("KeyChanges", err)
	for _, change := range []string{"vec_artifacts key", "vec_index key", "uq_vec_artifacts_artifact_version", "uq_vec_index_artifact_version", "unknown"} {
		if err := tx.RebuildKey(ctx, []string{change}); err == nil {
			silent = append(silent, "RebuildKey "+change)
		}
	}
	return silent
}

// Spec: §13.4 (Key migrations) — every statement of a key part reports its
// failure rather than reading as a part with nothing to change, and a part
// cannot begin on a backend whose database is closed.
func TestKeyPart_StatementFailuresAreReported(t *testing.T) {
	v, err := vector.OpenSQLiteVec(vector.SQLiteVecConfig{Path: filepath.Join(t.TempDir(), "podium.db"), Dimensions: 2})
	if err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprint(keyPartErrors(t, v))
	_ = v.Close()
	_, closed := v.BeginKeyPart(context.Background())
	if got != "[]" || closed == nil {
		t.Errorf("sqlite-vec: statements that returned no error on an ended transaction %s; begin on a closed database %v", got, closed)
	}
	if _, ok := pgVectorDSN(); ok {
		p, err := vector.OpenPgVector(vector.PgVectorConfig{DSN: newPgVectorDatabase(t), Dimensions: 2})
		if err != nil {
			t.Fatal(err)
		}
		got := fmt.Sprint(keyPartErrors(t, p))
		_ = p.Close()
		_, closed := p.BeginKeyPart(context.Background())
		if got != "[]" || closed == nil {
			t.Errorf("pgvector: statements that returned no error on an ended transaction %s; begin on a closed database %v", got, closed)
		}
	}
}

// fixedServer answers every request with status and body.
func fixedServer(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Spec: §13.4 (Key migrations) — the old-ID operations of the managed backends
// report a backend error, and an old vector the backend does not hold reads
// as vector.ErrNotFound.
func TestOldIDs_BackendErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	down := fixedServer(t, 503, "down")
	q, _ := vector.NewQdrant(vector.QdrantConfig{URL: down.URL, Collection: "c", Dimensions: 2})
	w, _ := vector.NewWeaviate(vector.WeaviateConfig{URL: down.URL, Collection: "C", Dimensions: 2})
	p, _ := vector.NewPinecone(vector.PineconeConfig{APIKey: "k", Host: down.URL, Dimensions: 2})
	var silent []string
	for name, o := range map[string]vector.OldIDs{"qdrant": q, "weaviate": w, "pinecone": p} {
		if _, err := o.OldVector(ctx, "t", "L", "a", "1.0.0"); err == nil {
			silent = append(silent, name+" OldVector")
		}
		if err := o.MoveVector(ctx, "t", "L", "a", "1.0.0", []float32{1}); err == nil {
			silent = append(silent, name+" MoveVector")
		}
		if err := o.DeleteOldID(ctx, "t", "L", "a", "1.0.0"); err == nil {
			silent = append(silent, name+" DeleteOldID")
		}
	}
	empty := fixedServer(t, 200, `{"result":[],"vectors":{}}`)
	q2, _ := vector.NewQdrant(vector.QdrantConfig{URL: empty.URL, Collection: "c", Dimensions: 2})
	p2, _ := vector.NewPinecone(vector.PineconeConfig{APIKey: "k", Host: empty.URL, Dimensions: 2})
	bad := fixedServer(t, 200, `{`)
	q3, _ := vector.NewQdrant(vector.QdrantConfig{URL: bad.URL, Collection: "c", Dimensions: 2})
	p3, _ := vector.NewPinecone(vector.PineconeConfig{APIKey: "k", Host: bad.URL, Dimensions: 2})
	w3, _ := vector.NewWeaviate(vector.WeaviateConfig{URL: bad.URL, Collection: "C", Dimensions: 2})
	_, qMissing := q2.OldVector(ctx, "t", "L", "a", "1.0.0")
	_, pMissing := p2.OldVector(ctx, "t", "L", "a", "1.0.0")
	_, qBad := q3.OldVector(ctx, "t", "L", "a", "1.0.0")
	_, pBad := p3.OldVector(ctx, "t", "L", "a", "1.0.0")
	_, wBad := w3.OldVector(ctx, "t", "L", "a", "1.0.0")
	if len(silent) != 0 || !errors.Is(qMissing, vector.ErrNotFound) || !errors.Is(pMissing, vector.ErrNotFound) ||
		qBad == nil || pBad == nil || wBad == nil {
		t.Errorf("silent=%v missing=%v %v undecodable=%v %v %v", silent, qMissing, pMissing, qBad, pBad, wBad)
	}
}
