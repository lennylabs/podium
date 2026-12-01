package core

import (
	"context"
	"fmt"
	"sort"
	"strings"

	domainpkg "github.com/lennylabs/podium/pkg/domain"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/vector"
)

// domainVectorVersionPrefix starts every reserved version under which a
// domain's §4.7 projection embedding is stored in the shared vector index.
// Artifact versions are semver, so a version with this prefix cannot collide
// with one: search_artifacts skips these rows (vectorRanks) and
// search_domains keeps only them (domainVectorRanks), partitioning the two
// indexes within one vector.Provider per §4.7 ("The same EmbeddingProvider
// and storage backend serve both artifact and domain indexes").
const domainVectorVersionPrefix = "@domain:"

// DomainVectorVersion returns the reserved version under which the
// projection embedding of layerID's DOMAIN.md at a path is stored; the
// path is the row's artifact identifier. The layer is part of the row key,
// so two layers that both contribute a DOMAIN.md at one path hold two rows,
// and search_domains ranks a path only by the rows of layers the caller can
// see.
//
// Spec: §4.7
func DomainVectorVersion(layerID string) string {
	return domainVectorVersionPrefix + layerID
}

// IsDomainVectorVersion reports whether version names a domain-index row.
//
// Spec: §4.7
func IsDomainVectorVersion(version string) bool {
	return strings.HasPrefix(version, domainVectorVersionPrefix)
}

// domainVectorLayer returns the layer a domain-index row was embedded for,
// and false for a version that names no domain-index row.
func domainVectorLayer(version string) (string, bool) {
	return strings.CutPrefix(version, domainVectorVersionPrefix)
}

// SearchDomainsOptions captures the §5 search_domains arguments.
type SearchDomainsOptions struct {
	Query string
	Scope string
	TopK  int
}

// domainCandidate is one searchable domain: a path with a merged
// DOMAIN.md, so it has a §4.7 projection to rank over. description and
// keywords are returned in the descriptor; projection is the text the
// lexical and vector rankers score.
type domainCandidate struct {
	path        string
	description string
	keywords    []string
	projection  string
}

// SearchDomains runs §3.2 Layer 1 hybrid retrieval over domain
// projections. Per §4.7 "Domain embeddings", a domain's projection is its
// DOMAIN.md frontmatter description, keywords, and truncated prose body;
// search runs BM25 over that text and, when a vector store and embedder
// are configured (WithVectorSearch) and the query is non-empty, fuses the
// lexical ranks with the domain vector ranks via RRF, mirroring
// SearchArtifacts. Without the vector path it degrades to BM25-only and
// sets SearchResult.Degraded=true.
//
// Only domains with a DOMAIN.md surface: a domain without one has no
// projection to embed and is reachable by load_domain enumeration only
// (§4.5.1). Visibility filtering applies through mergedDomains: a domain
// whose DOMAIN.md was ingested only under a layer the caller cannot see
// does not appear (§4.7). Unlisted domains are excluded so they stay
// undetectable through discovery probing (§4.5.3), consistent with
// load_domain returning domain.not_found for them.
func (r *Registry) SearchDomains(ctx context.Context, id layer.Identity, opts SearchDomainsOptions) (*SearchResult, error) {
	// spec: §4.7.5 — log the read with resolved layer composition and
	// result size; deferred so the size lands on the success path.
	ev := AuditEvent{
		Type:           "domains.searched",
		Caller:         callerOf(id),
		Context:        map[string]string{"query": opts.Query, "scope": opts.Scope},
		ResolvedLayers: r.effectiveLayerComposition(ctx, id),
	}
	defer func() { r.emit(ctx, ev) }()
	if opts.TopK > 50 {
		return nil, fmt.Errorf("%w: top_k > 50", ErrInvalidArgument)
	}
	if opts.TopK <= 0 {
		opts.TopK = 10
	}

	merged, sources, err := r.mergedDomainsWithSources(ctx, id)
	if err != nil {
		return nil, err
	}

	cands := make([]domainCandidate, 0, len(merged))
	for path, dom := range merged {
		if dom == nil {
			continue
		}
		if opts.Scope != "" && !inPrefix(path, opts.Scope) {
			continue
		}
		if unlistedAt(path, merged) {
			continue
		}
		proj := domainpkg.EmbeddingProjection(dom)
		if strings.TrimSpace(proj) == "" {
			continue
		}
		var keywords []string
		if dom.Discovery != nil {
			keywords = dom.Discovery.Keywords
		}
		cands = append(cands, domainCandidate{
			path:        path,
			description: childDescription(path, merged),
			keywords:    keywords,
			projection:  proj,
		})
	}
	byPath := make(map[string]domainCandidate, len(cands))
	for _, c := range cands {
		byPath[c.path] = c
	}

	// Lexical: BM25 over the domain projections. Empty query returns every
	// candidate (alphabetical), the §3.2 "browse all domains" move. The
	// lexical score feeds the descriptor's score field (consistent with
	// search_artifacts); a vector-only match keeps score 0.
	var ordered []string
	scoreByPath := map[string]float64{}
	if opts.Query == "" {
		ordered = make([]string, 0, len(cands))
		for _, c := range cands {
			ordered = append(ordered, c.path)
		}
		sort.Strings(ordered)
	} else {
		docs := make([][]string, len(cands))
		tiebreak := make([]string, len(cands))
		for i, c := range cands {
			docs[i] = tokenize(strings.ToLower(c.projection))
			tiebreak[i] = c.path
		}
		for _, ri := range bm25Rank(docs, tiebreak, opts.Query) {
			p := cands[ri.idx].path
			ordered = append(ordered, p)
			scoreByPath[p] = ri.score
		}
	}

	// Vector: when configured and the query is non-empty, fuse the domain
	// vector ranks with the lexical ranks via RRF. RRFFuse unions both
	// lists, so a vector-only domain (semantically related, no lexical
	// overlap) surfaces — every fused path maps back through byPath.
	// Spec: §4.7 — a tenant whose backend holds vectors without a layer
	// reports degraded until a full re-embed completes.
	active := r.vectorSearchActive()
	degraded := !active || r.hasLegacyVectors(ctx, r.TenantFor(ctx))
	if active && opts.Query != "" {
		vecRanks, vecErr := r.domainVectorRanks(ctx, opts.Query, byPath, sources, opts.TopK)
		if vecErr != nil {
			degraded = true
		} else if len(vecRanks) > 0 {
			ordered = RRFFuse(ordered, vecRanks)
		}
	}

	res := &SearchResult{Query: opts.Query, TotalMatched: len(ordered), Degraded: degraded}
	if len(ordered) > opts.TopK {
		ordered = ordered[:opts.TopK]
	}
	for _, path := range ordered {
		c, ok := byPath[path]
		if !ok {
			continue
		}
		res.Domains = append(res.Domains, DomainDescriptor{
			Path:        c.path,
			Name:        lastSegment(c.path),
			Description: c.description,
			Keywords:    c.keywords,
			Score:       scoreByPath[path],
		})
	}
	ev.ResultSize = len(res.Domains)
	return res, nil
}

// domainVectorRanks embeds the query and returns the nearest domain paths
// from the shared vector index, restricted to the domain partition and to
// the rows of visible sources: a row counts only when the caller can see the
// layer it was embedded for and that layer's DOMAIN.md at the path is still
// merged into a candidate (byPath). The embedding of a DOMAIN.md the caller
// cannot see therefore neither surfaces a path nor ranks one. A path whose
// DOMAIN.md several visible layers contribute ranks by its nearest row.
// The query itself is restricted to the layers of the visible sources, so a
// hidden layer's rows do not take the place of a visible match in the window.
// Mirrors vectorRanks for §3.2 Layer 1.
//
// Spec: §4.7
func (r *Registry) domainVectorRanks(ctx context.Context, query string, byPath map[string]domainCandidate, sources map[domainSource]bool, topK int) ([]string, error) {
	// Spec: §4.7 (Domain embeddings) — an embedding whose deletion is
	// pending may hold an earlier registration's or an earlier source's
	// text, so no source ranks by it; a mark that cannot be read leaves the
	// search on text alone and degraded.
	pending, err := r.store.ListDomainEmbeddingsPending(ctx, r.TenantFor(ctx))
	if err != nil {
		return nil, fmt.Errorf("list pending DOMAIN.md embedding deletions: %w", err)
	}
	if len(pending) > 0 {
		kept := make(map[domainSource]bool, len(sources))
		for s := range sources {
			kept[s] = true
		}
		for _, k := range pending {
			delete(kept, domainSource{layer: k.Layer, path: k.Path})
		}
		sources = kept
	}
	var layers []string
	seenLayer := map[string]bool{}
	for s := range sources {
		if !seenLayer[s.layer] {
			seenLayer[s.layer] = true
			layers = append(layers, s.layer)
		}
	}
	sort.Strings(layers)
	return r.nearestKeys(ctx, query, vector.Layers(layers...), min(topK, len(byPath)), func(m vector.Match) (string, bool) {
		layerID, ok := domainVectorLayer(m.Version)
		if !ok {
			return "", false
		}
		// The domain projection is stored with the path as the key, so a
		// match's ArtifactID is the domain path.
		path := m.ArtifactID
		if !sources[domainSource{layer: layerID, path: path}] {
			return "", false
		}
		_, ok = byPath[path]
		return path, ok
	})
}
