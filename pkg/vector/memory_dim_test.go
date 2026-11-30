package vector_test

import (
	"context"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// Spec: §4.7 — during a model switch the in-memory backend can hold rows of
// two dimensions; a query scores only the rows of its own dimension.
func TestMemory_QuerySkipsRowsOfAnotherDimension(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := vector.NewMemory(2)
	if err := m.PutModel(ctx, "t", "L", "old", "1.0.0", []float32{1, 0, 0}, "m1"); err != nil {
		t.Fatal(err)
	}
	if err := m.PutModel(ctx, "t", "L", "new", "1.0.0", []float32{1, 0}, "m2"); err != nil {
		t.Fatal(err)
	}
	got, err := m.QueryModel(ctx, "t", []float32{1, 0}, 5, "", vector.AnyLayer())
	if err != nil || len(got) != 1 || got[0].ArtifactID != "new" {
		t.Fatalf("QueryModel = %+v, %v; want only the row of the query's dimension", got, err)
	}
}
