// Package vectortest is the conformance suite every vector.Provider
// implementation must pass. Backends call Suite from their own
// package tests so Memory, PgVector, SQLiteVec, Pinecone, Weaviate,
// and Qdrant share one contract.
package vectortest

import (
	"context"
	"errors"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// Factory returns a fresh, empty Provider for one sub-test.
type Factory func(t *testing.T) vector.Provider

// Suite runs the full conformance set against the backend the
// factory produces. Each sub-test calls factory(t) to get a clean
// store.
func Suite(t *testing.T, dim int, f Factory) {
	t.Helper()
	t.Run("PutQueryRoundTrip", func(t *testing.T) { putQueryRoundTrip(t, f(t), dim) })
	t.Run("QueryRespectsTenantBoundary", func(t *testing.T) { queryRespectsTenantBoundary(t, f(t), dim) })
	t.Run("UpsertReplacesPriorVector", func(t *testing.T) { upsertReplacesPriorVector(t, f(t), dim) })
	t.Run("DeleteRemovesVector", func(t *testing.T) { deleteRemovesVector(t, f(t), dim) })
	t.Run("DimensionMismatchRejected", func(t *testing.T) { dimensionMismatchRejected(t, f(t), dim) })
	t.Run("EmptyTenantRejected", func(t *testing.T) { emptyTenantRejected(t, f(t), dim) })
	t.Run("TopKBoundedByStoreSize", func(t *testing.T) { topKBoundedByStoreSize(t, f(t), dim) })
	t.Run("FilterSelectsTopKAmongItsLayers", func(t *testing.T) { filterSelectsTopKAmongItsLayers(t, f(t), dim) })
	t.Run("ZeroFilterMatchesNoRow", func(t *testing.T) { zeroFilterMatchesNoRow(t, f(t), dim) })
	t.Run("UpsertReplacesLayer", func(t *testing.T) { upsertReplacesLayer(t, f(t), dim) })
	t.Run("DeleteLayerRemovesOnlyThatLayer", func(t *testing.T) { deleteLayerRemovesOnlyThatLayer(t, f(t), dim) })
}

// Spec: §8.4 — DeleteLayer removes every row of the tenant written for the
// layer, and no row of another layer or another tenant. An empty layer is
// rejected, so the rows that record no layer are never removed by it.
func deleteLayerRemovesOnlyThatLayer(t *testing.T, p vector.Provider, dim int) {
	t.Helper()
	ctx := context.Background()
	v := unit(dim, 0)
	for _, r := range []struct{ tenant, layer, id string }{
		{"t1", "gone", "a"}, {"t1", "gone", "b"}, {"t1", "kept", "c"}, {"t2", "gone", "d"},
	} {
		if err := p.Put(ctx, r.tenant, r.layer, r.id, "1.0.0", v); err != nil {
			t.Fatalf("Put %+v: %v", r, err)
		}
	}
	if err := p.DeleteLayer(ctx, "t1", "gone"); err != nil {
		t.Fatalf("DeleteLayer: %v", err)
	}
	got, err := p.Query(ctx, "t1", v, 10, vector.AnyLayer())
	if err != nil || len(got) != 1 || got[0].ArtifactID != "c" {
		t.Errorf("t1 rows after DeleteLayer(gone) = %+v, %v; want only c", got, err)
	}
	got, err = p.Query(ctx, "t2", v, 10, vector.AnyLayer())
	if err != nil || len(got) != 1 || got[0].ArtifactID != "d" {
		t.Errorf("t2 rows after DeleteLayer(t1, gone) = %+v, %v; want d", got, err)
	}
	if err := p.DeleteLayer(ctx, "t1", ""); !errors.Is(err, vector.ErrInvalidArgument) {
		t.Errorf("DeleteLayer(empty layer) = %v, want ErrInvalidArgument", err)
	}
}

// Spec: §4.7 — a layer filter is applied before the top K are selected: rows
// of other layers nearer the query never take the place of a row of the
// filter's layers, and each match reports its layer.
func filterSelectsTopKAmongItsLayers(t *testing.T, p vector.Provider, dim int) {
	t.Helper()
	ctx := context.Background()
	near := unit(dim, 0)
	partial := make([]float32, dim)
	partial[0], partial[1] = 1, 1
	for i := 0; i < 5; i++ {
		if err := p.Put(ctx, "t1", "hidden", artifactID(i), "1.0.0", near); err != nil {
			t.Fatalf("Put hidden: %v", err)
		}
	}
	if err := p.Put(ctx, "t1", "visible", "v", "1.0.0", partial); err != nil {
		t.Fatalf("Put visible: %v", err)
	}
	got, err := p.Query(ctx, "t1", near, 1, vector.Layers("visible"))
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(got) != 1 || got[0].ArtifactID != "v" || got[0].Layer != "visible" {
		t.Fatalf("Query(Layers(visible), topK 1) = %+v, want the visible row v", got)
	}
	got, err = p.Query(ctx, "t1", near, 1, vector.Layers("visible", "hidden"))
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(got) != 1 || got[0].Layer != "hidden" {
		t.Fatalf("Query(Layers(visible, hidden), topK 1) = %+v, want a hidden row", got)
	}
}

// Spec: §4.7 — the zero Filter, and Layers with no names, match no row.
func zeroFilterMatchesNoRow(t *testing.T, p vector.Provider, dim int) {
	t.Helper()
	ctx := context.Background()
	v := unit(dim, 0)
	if err := p.Put(ctx, "t1", "L", "a", "1.0.0", v); err != nil {
		t.Fatalf("Put: %v", err)
	}
	for name, f := range map[string]vector.Filter{"zero": {}, "Layers()": vector.Layers()} {
		got, err := p.Query(ctx, "t1", v, 5, f)
		if err != nil || len(got) != 0 {
			t.Errorf("Query(%s) = %+v, %v; want no rows and no error", name, got, err)
		}
	}
}

// Spec: §4.7 — re-putting a row records the new layer, so the row leaves the
// old layer's results.
func upsertReplacesLayer(t *testing.T, p vector.Provider, dim int) {
	t.Helper()
	ctx := context.Background()
	v := unit(dim, 0)
	if err := p.Put(ctx, "t1", "old", "a", "1.0.0", v); err != nil {
		t.Fatalf("Put old: %v", err)
	}
	if err := p.Put(ctx, "t1", "new", "a", "1.0.0", v); err != nil {
		t.Fatalf("Put new: %v", err)
	}
	if got, err := p.Query(ctx, "t1", v, 5, vector.Layers("old")); err != nil || len(got) != 0 {
		t.Errorf("Query(Layers(old)) = %+v, %v; want no rows", got, err)
	}
	got, err := p.Query(ctx, "t1", v, 5, vector.Layers("new"))
	if err != nil || len(got) != 1 || got[0].Layer != "new" {
		t.Errorf("Query(Layers(new)) = %+v, %v; want row a in layer new", got, err)
	}
}

func putQueryRoundTrip(t *testing.T, p vector.Provider, dim int) {
	t.Helper()
	ctx := context.Background()
	v1 := unit(dim, 0)
	if err := p.Put(ctx, "t1", "L", "a", "1.0.0", v1); err != nil {
		t.Fatalf("Put: %v", err)
	}
	matches, err := p.Query(ctx, "t1", v1, 5, vector.AnyLayer())
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(matches) != 1 || matches[0].ArtifactID != "a" {
		t.Errorf("got %v, want one match for a", matches)
	}
	if matches[0].Distance > 0.001 {
		t.Errorf("self-cosine distance = %v, want ~0", matches[0].Distance)
	}
}

func queryRespectsTenantBoundary(t *testing.T, p vector.Provider, dim int) {
	t.Helper()
	ctx := context.Background()
	v := unit(dim, 0)
	_ = p.Put(ctx, "t1", "L", "a", "1.0.0", v)
	_ = p.Put(ctx, "t2", "L", "b", "1.0.0", v)
	got, err := p.Query(ctx, "t1", v, 5, vector.AnyLayer())
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	for _, m := range got {
		if m.ArtifactID != "a" {
			t.Errorf("tenant leak: %v", m)
		}
	}
}

func upsertReplacesPriorVector(t *testing.T, p vector.Provider, dim int) {
	t.Helper()
	ctx := context.Background()
	v1, v2 := unit(dim, 0), unit(dim, 1)
	if err := p.Put(ctx, "t1", "L", "a", "1.0.0", v1); err != nil {
		t.Fatalf("Put #1: %v", err)
	}
	if err := p.Put(ctx, "t1", "L", "a", "1.0.0", v2); err != nil {
		t.Fatalf("Put #2 (upsert): %v", err)
	}
	matches, err := p.Query(ctx, "t1", v2, 5, vector.AnyLayer())
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	// After upsert, querying with v2 should return the same artifact
	// at near-zero distance.
	if len(matches) == 0 || matches[0].ArtifactID != "a" {
		t.Fatalf("upsert not visible: %v", matches)
	}
	if matches[0].Distance > 0.001 {
		t.Errorf("post-upsert distance = %v, want ~0", matches[0].Distance)
	}
}

func deleteRemovesVector(t *testing.T, p vector.Provider, dim int) {
	t.Helper()
	ctx := context.Background()
	v := unit(dim, 0)
	_ = p.Put(ctx, "t1", "L", "a", "1.0.0", v)
	if err := p.Delete(ctx, "t1", "a", "1.0.0"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	matches, _ := p.Query(ctx, "t1", v, 5, vector.AnyLayer())
	for _, m := range matches {
		if m.ArtifactID == "a" && m.Version == "1.0.0" {
			t.Errorf("Delete did not remove vector: %v", m)
		}
	}
}

func dimensionMismatchRejected(t *testing.T, p vector.Provider, dim int) {
	t.Helper()
	wrong := make([]float32, dim+1)
	err := p.Put(context.Background(), "t1", "L", "a", "1.0.0", wrong)
	if !errors.Is(err, vector.ErrDimensionMismatch) {
		t.Errorf("Put got %v, want ErrDimensionMismatch", err)
	}
	_, err = p.Query(context.Background(), "t1", wrong, 5, vector.AnyLayer())
	if !errors.Is(err, vector.ErrDimensionMismatch) {
		t.Errorf("Query got %v, want ErrDimensionMismatch", err)
	}
}

func emptyTenantRejected(t *testing.T, p vector.Provider, dim int) {
	t.Helper()
	v := unit(dim, 0)
	if err := p.Put(context.Background(), "", "L", "a", "1.0.0", v); !errors.Is(err, vector.ErrInvalidArgument) {
		t.Errorf("Put got %v, want ErrInvalidArgument", err)
	}
}

func topKBoundedByStoreSize(t *testing.T, p vector.Provider, dim int) {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		_ = p.Put(ctx, "t1", "L", artifactID(i), "1.0.0", unit(dim, i))
	}
	matches, err := p.Query(ctx, "t1", unit(dim, 0), 100, vector.AnyLayer())
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(matches) != 3 {
		t.Errorf("got %d matches, want 3", len(matches))
	}
}

// unit returns a unit vector aligned with axis i.
func unit(dim, axis int) []float32 {
	v := make([]float32, dim)
	if axis < dim {
		v[axis] = 1
	} else {
		v[0] = 1
	}
	return v
}

func artifactID(i int) string {
	return string(rune('a' + i))
}
