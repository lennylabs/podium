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

// nearestKeys returns, in rank order and without repeats, the keys of the
// nearest rows that filter admits and key accepts. It asks the backend for
// vectorWindowFactor times want rows and widens the window by the same factor
// until want keys are found, the backend returns fewer rows than asked (it has
// no further rows), or the window reaches the backend's per-query row limit. A
// filter that matches no row returns no keys without a query.
//
// Spec: §4.6, §4.7
func (r *Registry) nearestKeys(ctx context.Context, query string, filter vector.Filter, want int, key func(vector.Match) (string, bool)) ([]string, error) {
	if filter.MatchesNone() {
		return nil, nil
	}
	ask, err := r.vectorQuery(ctx, query, filter)
	if err != nil {
		return nil, fmt.Errorf("vector: %w", err)
	}
	limit := vector.MaxQueryRowsOf(r.vector)
	for k := want * vectorWindowFactor; ; k *= vectorWindowFactor {
		if limit > 0 && k > limit {
			k = limit
		}
		matches, err := ask(k)
		if err != nil {
			return nil, fmt.Errorf("vector: %w", err)
		}
		out := make([]string, 0, len(matches))
		seen := map[string]bool{}
		for _, m := range matches {
			if kk, ok := key(m); ok && !seen[kk] {
				seen[kk] = true
				out = append(out, kk)
			}
		}
		if len(out) >= want || len(matches) < k || (limit > 0 && k >= limit) {
			return out, nil
		}
	}
}
