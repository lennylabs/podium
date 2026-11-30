package core

import (
	"context"
	"fmt"

	"github.com/lennylabs/podium/pkg/vector"
)

// vectorQuery prepares the §4.7 vector query for a search string and returns
// a function that asks the backend for the k nearest rows that filter admits.
// The query is embedded once, so a caller that widens its window does not
// embed it again. With a self-embedding backend (§13.12) the function sends
// the raw text via QueryText; on a model-versioned backend it restricts the
// rows to the configured model, so a transient mixed-model state during a
// re-embed never scores the stale model's vectors.
//
// Spec: §4.7
func (r *Registry) vectorQuery(ctx context.Context, query string, filter vector.Filter) (func(k int) ([]vector.Match, error), error) {
	tenant := r.TenantFor(ctx)
	if r.embedder == nil && vector.SelfEmbeds(r.vector) {
		tv := r.vector.(vector.TextVectorizer)
		return func(k int) ([]vector.Match, error) { return tv.QueryText(ctx, tenant, query, k, filter) }, nil
	}
	vecs, err := r.embedder.Embed(ctx, []string{query})
	if err != nil || len(vecs) == 0 {
		return nil, fmt.Errorf("embed: %w", err)
	}
	qv := vecs[0]
	if mv, ok := vector.ModelVersionedOf(r.vector); ok {
		model := r.embedder.Model()
		return func(k int) ([]vector.Match, error) { return mv.QueryModel(ctx, tenant, qv, k, model, filter) }, nil
	}
	return func(k int) ([]vector.Match, error) { return r.vector.Query(ctx, tenant, qv, k, filter) }, nil
}

// vectorWindowFactor is how many rows a search asks the backend for per
// result it needs. The backend filters by layer, so the surplus covers rows of
// visible layers that the caller's candidate set still drops: older versions,
// rows of the other index partition, and rows outside a read scope.
const vectorWindowFactor = 4

// DefaultVectorSearchMaxRows is the default of PODIUM_VECTOR_SEARCH_MAX_ROWS
// (§13.12): the most vector rows one search reads while it widens its window.
const DefaultVectorSearchMaxRows = 1000

// WithVectorSearchMaxRows sets the most vector rows one search_artifacts or
// search_domains call reads from the backend across the requests of its
// widening window (§13.12 PODIUM_VECTOR_SEARCH_MAX_ROWS). A value below 1
// selects DefaultVectorSearchMaxRows.
func (r *Registry) WithVectorSearchMaxRows(n int) *Registry {
	r.vectorSearchMaxRows = n
	return r
}

// vectorRowBudget returns the configured per-search row budget.
func (r *Registry) vectorRowBudget() int {
	if r.vectorSearchMaxRows < 1 {
		return DefaultVectorSearchMaxRows
	}
	return r.vectorSearchMaxRows
}

// nearestKeys returns, in rank order and without repeats, the keys of the
// nearest rows that filter admits and key accepts. want is the number of keys
// the search needs, which callers cap at their candidate count. It asks the
// backend for vectorWindowFactor times want rows and widens the window by the
// same factor until want keys are found, the backend returns fewer rows than
// asked (it has no further rows), the window reaches the backend's per-query
// row limit, or the rows read across the requests reach the search's row
// budget (§13.12 PODIUM_VECTOR_SEARCH_MAX_ROWS). Every request re-reads the
// rows of the one before it, so the budget bounds the backend work of one
// search whatever its scope. A filter that matches no row, and a search that
// needs no key, return no keys without a query.
//
// Spec: §4.6, §4.7
func (r *Registry) nearestKeys(ctx context.Context, query string, filter vector.Filter, want int, key func(vector.Match) (string, bool)) ([]string, error) {
	if filter.MatchesNone() || want < 1 {
		return nil, nil
	}
	ask, err := r.vectorQuery(ctx, query, filter)
	if err != nil {
		return nil, fmt.Errorf("vector: %w", err)
	}
	limit := vector.MaxQueryRowsOf(r.vector)
	budget := r.vectorRowBudget()
	var out []string
	read, prev := 0, 0
	for k := want * vectorWindowFactor; ; k *= vectorWindowFactor {
		k = min(k, budget-read)
		if limit > 0 {
			k = min(k, limit)
		}
		if k <= prev {
			return out, nil
		}
		matches, err := ask(k)
		if err != nil {
			return nil, fmt.Errorf("vector: %w", err)
		}
		read += len(matches)
		out = distinctKeys(matches, key)
		if len(out) >= want || len(matches) < k || k == limit {
			return out, nil
		}
		prev = k
	}
}

// distinctKeys returns the keys key accepts from matches, in order and
// without repeats.
func distinctKeys(matches []vector.Match, key func(vector.Match) (string, bool)) []string {
	out := make([]string, 0, len(matches))
	seen := map[string]bool{}
	for _, m := range matches {
		if kk, ok := key(m); ok && !seen[kk] {
			seen[kk] = true
			out = append(out, kk)
		}
	}
	return out
}
