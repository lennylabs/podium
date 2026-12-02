// Package vectortest is the conformance suite every vector.Provider
// implementation must pass. Backends call Suite from their own
// package tests so Memory, PgVector, SQLiteVec, Pinecone, Weaviate,
// and Qdrant share one contract.
package vectortest

import (
	"context"
	"errors"
	"fmt"
	"strings"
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
	t.Run("RowsAreKeyedByLayer", func(t *testing.T) { rowsAreKeyedByLayer(t, f(t), dim) })
	t.Run("WriteNeverReplacesAnotherLayersRow", func(t *testing.T) { writeNeverReplacesAnotherLayersRow(t, f(t), dim) })
	t.Run("DeleteLayerRemovesOnlyThatLayer", func(t *testing.T) { deleteLayerRemovesOnlyThatLayer(t, f(t), dim) })
}

// Spec: §8.4 — DeleteLayer removes every row of the tenant written for the
// layer, and no row of another layer or another tenant. An empty layer is
// rejected, so the rows that record no layer are never removed by it.
func deleteLayerRemovesOnlyThatLayer(t *testing.T, p vector.Provider, dim int) {
	t.Helper()
	ctx := context.Background()
	v := unit(dim, 0)
	var err error
	for _, r := range []struct{ tenant, layer, id string }{
		{"t1", "gone", "a"}, {"t1", "gone", "b"}, {"t1", "kept", "c"}, {"t2", "gone", "d"},
	} {
		err = errors.Join(err, p.Put(ctx, r.tenant, r.layer, r.id, "1.0.0", v))
	}
	err = errors.Join(err, p.DeleteLayer(ctx, "t1", "gone"))
	t1, e1 := p.Query(ctx, "t1", v, 10, vector.AnyLayer())
	t2, e2 := p.Query(ctx, "t2", v, 10, vector.AnyLayer())
	empty := p.DeleteLayer(ctx, "t1", "")
	got := fmt.Sprintf("%v|%s|%s|%v", errors.Join(err, e1, e2), describe(t1), describe(t2), errors.Is(empty, vector.ErrInvalidArgument))
	if want := "<nil>|c@kept|d@gone|true"; got != want {
		t.Errorf("errors|t1 rows|t2 rows|empty layer refused = %q, want %q", got, want)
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
	var err error
	for i := 0; i < 5; i++ {
		err = errors.Join(err, p.Put(ctx, "t1", "hidden", artifactID(i), "1.0.0", near))
	}
	err = errors.Join(err, p.Put(ctx, "t1", "visible", "v", "1.0.0", partial))
	visible, qerr := p.Query(ctx, "t1", near, 1, vector.Layers("visible"))
	both, qerr2 := p.Query(ctx, "t1", near, 1, vector.Layers("visible", "hidden"))
	got := fmt.Sprintf("%v|%s|%d:%s", errors.Join(err, qerr, qerr2), describe(visible), len(both), layersOf(both))
	if want := "<nil>|v@visible|1:hidden"; got != want {
		t.Errorf("errors|Layers(visible) top 1|Layers(visible, hidden) top 1 = %q, want %q", got, want)
	}
}

// Spec: §4.7 — the zero Filter, and Layers with no names, match no row.
func zeroFilterMatchesNoRow(t *testing.T, p vector.Provider, dim int) {
	t.Helper()
	ctx := context.Background()
	v := unit(dim, 0)
	err := p.Put(ctx, "t1", "L", "a", "1.0.0", v)
	zero, zerr := p.Query(ctx, "t1", v, 5, vector.Filter{})
	none, nerr := p.Query(ctx, "t1", v, 5, vector.Layers())
	got := fmt.Sprintf("%v|%d|%d", errors.Join(err, zerr, nerr), len(zero), len(none))
	if want := "<nil>|0|0"; got != want {
		t.Errorf("errors|rows of the zero Filter|rows of Layers() = %q, want %q", got, want)
	}
}

// Spec: §4.7 (Vector keys) — a row is keyed by its tenant, layer, artifact
// ID, and version: a delete or a read under another layer misses it, and a
// delete under its own layer removes it.
func rowsAreKeyedByLayer(t *testing.T, p vector.Provider, dim int) {
	t.Helper()
	ctx := context.Background()
	v := unit(dim, 0)
	err := errors.Join(p.Put(ctx, "t1", "L1", "a", "1.0.0", v), p.Put(ctx, "t1", "L2", "b", "1.0.0", v))
	err = errors.Join(err, p.Delete(ctx, "t1", "L2", "a", "1.0.0"))
	kept, kerr := p.Query(ctx, "t1", v, 5, vector.Layers("L1"))
	missed := true
	if r, ok := p.(vector.VectorReader); ok {
		_, _, rerr := r.StoredVector(ctx, "t1", "L2", "a", "1.0.0")
		missed = errors.Is(rerr, vector.ErrNotFound)
	}
	err = errors.Join(err, kerr, p.Delete(ctx, "t1", "L1", "a", "1.0.0"))
	gone, gerr := p.Query(ctx, "t1", v, 5, vector.Layers("L1"))
	got := fmt.Sprintf("%v|%s|%v|%s", errors.Join(err, gerr), describe(kept), missed, describe(gone))
	if want := "<nil>|a@L1|true|"; got != want {
		t.Errorf("errors|L1 after a delete under L2|a read under L2 missed|L1 after its delete = %q, want %q", got, want)
	}
}

// Spec: §4.7 (Vector keys) — the write of one layer's row never replaces
// another layer's row of the same artifact version. A backend whose key holds
// the layer alone stores both; a collocated backend whose transitional unique
// index still keeps one artifact version in one layer (§13.4) refuses the
// second write and keeps the first row.
func writeNeverReplacesAnotherLayersRow(t *testing.T, p vector.Provider, dim int) {
	t.Helper()
	ctx := context.Background()
	v := unit(dim, 0)
	first := p.Put(ctx, "t1", "L1", "a", "1.0.0", v)
	second := p.Put(ctx, "t1", "L2", "a", "1.0.0", unit(dim, 1))
	rows, qerr := p.Query(ctx, "t1", v, 5, vector.AnyLayer())
	layers := map[string]bool{}
	for _, m := range rows {
		layers[m.Layer] = true
	}
	switch {
	case first != nil || qerr != nil:
		t.Fatalf("first write = %v, query = %v", first, qerr)
	case !layers["L1"]:
		t.Errorf("rows = %s: the write under L2 replaced the row of L1", describe(rows))
	case second == nil && !layers["L2"]:
		t.Errorf("rows = %s: the write under L2 succeeded and stored no row", describe(rows))
	case second != nil && layers["L2"]:
		t.Errorf("rows = %s: the write under L2 failed (%v) and stored a row", describe(rows), second)
	}
}

// describe renders matches as id@layer, comma-separated, in rank order.
func describe(ms []vector.Match) string {
	parts := make([]string, len(ms))
	for i, m := range ms {
		parts[i] = m.ArtifactID + "@" + m.Layer
	}
	return strings.Join(parts, ",")
}

// layersOf renders the layers of matches, comma-separated, in rank order.
func layersOf(ms []vector.Match) string {
	parts := make([]string, len(ms))
	for i, m := range ms {
		parts[i] = m.Layer
	}
	return strings.Join(parts, ",")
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
	if err := p.Delete(ctx, "t1", "L", "a", "1.0.0"); err != nil {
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
