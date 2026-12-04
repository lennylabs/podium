package core

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/version"
)

// DependentsEdge mirrors store.DependencyEdge for callers outside the
// store package.
type DependentsEdge struct {
	From string
	To   string
	Kind string
}

// DependentsOf walks the §4.7.3 reverse-dependency index for the
// artifact and returns every edge ending at it that the caller may see.
// An edge survives only when both endpoint IDs have a servable row the caller
// can see. Edges are recorded by artifact ID and carry no version, so an edge
// a retired version recorded under delegates_to or mcpServers stays visible
// while its ID has another servable row, as a superseded version's edges do;
// an ID whose every row the §4.1 removed-type rule or the §4.6
// no-inheritance rule retires admits none of its edges, because servableRows
// has already dropped those rows. The store
// returns no edge of a kind §4.7.3 does not define. The query is filtered
// rather than refused: an invisible target yields the same empty list as a
// target that does not exist, and no visibility.denied event is emitted. An
// edge survives only when the layer it names serves its From to the caller,
// and an edge that names no layer only when a version that names no layer
// does, so the edge of a removed artifact, or one an earlier release stored
// with no layer, is not attributed to another layer that later publishes the
// same ID.
//
// Spec: §4.7.3, §4.1, §4.6, §8.4
func (r *Registry) DependentsOf(ctx context.Context, id layer.Identity, artifactID string) ([]DependentsEdge, error) {
	r.emit(ctx, AuditEvent{
		Type:   "artifacts.dependents_of",
		Caller: callerOf(id),
		Target: artifactID,
	})
	edges, err := r.store.DependentsOf(ctx, r.TenantFor(ctx), artifactID)
	if err != nil {
		return nil, err
	}
	visible, err := r.visibleManifests(ctx, id)
	if err != nil {
		return nil, err
	}
	ids := make(map[string]bool, len(visible))
	for _, m := range visible {
		ids[m.ArtifactID] = true
	}
	serves := servedSources(visible)
	out := make([]DependentsEdge, 0, len(edges))
	for _, e := range edges {
		if !serves(e.Layer, e.From) {
			continue
		}
		if ids[e.From] && ids[e.To] {
			out = append(out, DependentsEdge{From: e.From, To: e.To, Kind: e.Kind})
		}
	}
	return out, nil
}

// servedSources returns the §4.7.3 edge filter of a caller's view: it reports
// whether the layer that recorded an edge serves the edge's source ID to the
// caller, that is, whether visible, the caller's resolved rows, holds a row
// of that ID in that layer. resolvedManifests puts only the serving layer's
// rows of each ID in visible, so the layer of an overridden copy serves
// nothing. DependentsOf and the dependency ranking signal apply the same
// filter.
//
// Spec: §4.7.3 (Visibility)
func servedSources(visible []store.ManifestRecord) func(layerID, from string) bool {
	type source struct{ layer, id string }
	servedBy := make(map[source]bool, len(visible))
	for _, m := range visible {
		servedBy[source{m.Layer, m.ArtifactID}] = true
	}
	return func(layerID, from string) bool { return servedBy[source{layerID, from}] }
}

// dependencyRanking returns the §4.7.3 "frequently-depended-on artifacts
// surface higher" signal over candidates, the IDs a search ranks: those IDs
// ordered by descending reverse-dependency in-degree, ties broken by ID for
// determinism. It reads only the edges that end at a candidate, so the read
// grows with the ranked IDs rather than with the tenant's edges. The
// in-degree of an ID counts the distinct source IDs of the
// edges that end at it and whose recording layer serves their source to the
// caller (servedSources over visible), so a dependent in a layer the caller
// cannot see, or in a copy that another of the caller's layers overrides,
// adds nothing to the rank. Artifacts with no counted dependents are omitted,
// so callers fuse this partial order with the lexical/vector/usage ranks.
// Returns nil (cheap skip) when no candidate has dependents or the store
// lookup fails; ranking is a best-effort signal and a store error must not
// fail the search.
//
// Spec: §4.7.3 (Visibility)
func (r *Registry) dependencyRanking(ctx context.Context, candidates []string, visible []store.ManifestRecord) []string {
	sources, err := r.store.DependencySources(ctx, r.TenantFor(ctx), candidates)
	if err != nil {
		return nil
	}
	// The store reads the candidates' edges alone; the membership check keeps
	// an ID the search does not rank out of the fused order whatever a store
	// returns.
	candidate := make(map[string]bool, len(candidates))
	for _, id := range candidates {
		candidate[id] = true
	}
	serves := servedSources(visible)
	counted := map[[2]string]bool{}
	inDegree := map[string]int{}
	for _, s := range sources {
		key := [2]string{s.Target, s.From}
		if !candidate[s.Target] || counted[key] || !serves(s.Layer, s.From) {
			continue
		}
		counted[key] = true
		inDegree[s.Target]++
	}
	ranked := make([]string, 0, len(inDegree))
	for id := range inDegree {
		ranked = append(ranked, id)
	}
	if len(ranked) == 0 {
		return nil
	}
	sort.Slice(ranked, func(i, j int) bool {
		di, dj := inDegree[ranked[i]], inDegree[ranked[j]]
		if di != dj {
			return di > dj
		}
		return ranked[i] < ranked[j]
	})
	return ranked
}

// ScopePreview is the §3.5 aggregated scope preview: counts only,
// no per-artifact metadata.
type ScopePreview struct {
	Layers        []string       `json:"layers"`
	ArtifactCount int            `json:"artifact_count"`
	ByType        map[string]int `json:"by_type"`
	BySensitivity map[string]int `json:"by_sensitivity"`
}

// PreviewScope returns aggregated metadata for the calling identity's
// effective view per §3.5. The §3.5 tenant gate expose_scope_preview is
// checked first: a disabled tenant yields ErrScopePreviewDisabled, which
// the HTTP layer maps to 403 config.scope_preview_disabled.
func (r *Registry) PreviewScope(ctx context.Context, id layer.Identity) (*ScopePreview, error) {
	enabled, err := r.scopePreviewEnabled(ctx)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return nil, ErrScopePreviewDisabled
	}

	visible, err := r.visibleManifests(ctx, id)
	if err != nil {
		return nil, err
	}

	// spec: §3.5 — counts are per distinct artifact, not per
	// (artifact, version) pair. Collapse each artifact ID to the version
	// `latest` would resolve to (§4.7.6) so a multi-version artifact is
	// counted once and its type and sensitivity reflect that version.
	latest := latestPerArtifact(visible)

	preview := &ScopePreview{
		Layers:        []string{},
		ArtifactCount: len(latest),
		ByType:        map[string]int{},
		BySensitivity: map[string]int{},
	}
	for _, m := range latest {
		preview.ByType[m.Type]++
		// spec: §3.5 — by_sensitivity keys are the documented buckets;
		// an artifact that omits the optional sensitivity field falls into
		// the `low` floor rather than an empty-string bucket.
		preview.BySensitivity[sensitivityBucket(m.Sensitivity)]++
	}

	// spec: §3.5 / §4.6 — `layers` is the ordered composition (lowest
	// precedence first) of every layer the identity is entitled to see,
	// including layers with zero visible artifacts. Derive it from the
	// per-request resolved layer list (admin + runtime-registered)
	// so the order is deterministic and an empty-but-visible layer is not
	// dropped. The order is the caller's resolution order read from its last
	// entry up, so a bypass caller, which owns no layer, lists every
	// user-defined layer below the admin-defined layers.
	resolved := r.resolveLayers(ctx)
	if !r.unfiltered(resolved) {
		preview.Layers = append(preview.Layers, lowestFirst(layer.EffectiveLayersWith(resolved, id, r.groupsFor(ctx)), id)...)
	} else {
		// No layer config (filesystem-source registry or a bare test core):
		// report the distinct layers present among visible records, sorted
		// for a stable response.
		set := map[string]bool{}
		for _, m := range latest {
			if m.Layer != "" {
				set[m.Layer] = true
			}
		}
		for l := range set {
			preview.Layers = append(preview.Layers, l)
		}
		sort.Strings(preview.Layers)
	}
	return preview, nil
}

// scopePreviewEnabled resolves the §3.5 expose_scope_preview tenant gate.
// A missing tenant (auto-bootstrap deployments may not create one) takes
// the documented default of true; a genuine store failure surfaces as
// ErrUnavailable so the endpoint reports unavailable rather than disabled.
func (r *Registry) scopePreviewEnabled(ctx context.Context) (bool, error) {
	t, err := r.store.GetTenant(ctx, r.TenantFor(ctx))
	if errors.Is(err, store.ErrTenantNotFound) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return t.ScopePreviewEnabled(), nil
}

// latestPerArtifact collapses visible (artifact, version) records to one
// record per artifact ID — the version §4.7.6 `latest` resolves to. It
// powers the §3.5 preview counts, which are per distinct artifact.
func latestPerArtifact(records []store.ManifestRecord) []store.ManifestRecord {
	byID := map[string][]store.ManifestRecord{}
	order := make([]string, 0, len(records))
	for _, m := range records {
		if _, ok := byID[m.ArtifactID]; !ok {
			order = append(order, m.ArtifactID)
		}
		byID[m.ArtifactID] = append(byID[m.ArtifactID], m)
	}
	out := make([]store.ManifestRecord, 0, len(order))
	for _, id := range order {
		out = append(out, pickLatest(byID[id]))
	}
	return out
}

// pickLatest selects the §4.7.6 `latest` record among the versions of one
// artifact: the most recently ingested non-deprecated version, ties broken
// by higher semver, falling back to the deprecated set when every version
// is deprecated and to the first record when versions are not semver. It
// applies the rule LoadArtifact applies, so search, load_domain, the catalog,
// and the effective view report the version a load of the same ID serves.
func pickLatest(recs []store.ManifestRecord) store.ManifestRecord {
	byVersion := make(map[string]store.ManifestRecord, len(recs))
	cands := make([]version.Candidate, 0, len(recs))
	for _, m := range recs {
		byVersion[m.Version] = m
		if !m.Deprecated {
			cands = append(cands, version.Candidate{Version: m.Version, IngestedAt: m.IngestedAt})
		}
	}
	if len(cands) == 0 {
		for _, m := range recs {
			cands = append(cands, version.Candidate{Version: m.Version, IngestedAt: m.IngestedAt})
		}
	}
	if v, err := version.ResolveLatest(cands); err == nil {
		if rec, ok := byVersion[v]; ok {
			return rec
		}
	}
	return recs[0]
}

// sensitivityBucket maps an artifact's optional §4.3 sensitivity field to a
// §3.5 by_sensitivity key. An unset value falls into the `low` floor so the
// response keys never include an empty-string bucket.
func sensitivityBucket(s string) string {
	if s == "" {
		return "low"
	}
	return s
}
