package core

import (
	"context"

	"github.com/lennylabs/podium/pkg/layer/layerid"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/store"
)

// retiredKey keys the memo of the retired-row verdict.
type retiredKey struct {
	tenant      string
	contentHash string
}

// servableRows drops every retired row: a row whose type the §4.1
// removed-type rule names, or whose stored ARTIFACT.md declares extends:,
// which the §4.6 no-inheritance rule retires. It also drops every row of a
// layer whose ID breaks the §4.6 layer ID rule, which an earlier release
// stored; the empty layer has no ID and keeps its rows. Dropping them here
// rather than only from the layer list keeps them out of the bypass views and
// the admin diagnostic override, which read every row of the tenant. The core listing choke points
// (callerView and resolvedManifests) call
// it on the ListManifests result, so every read path that excludes a
// soft-deleted row also excludes a retired one, and no retired row reaches
// version resolution, admission, or the revalidation bypass. The verdict is
// memoized per (tenant, content hash), because the predicate decodes YAML and
// this runs on every row of every listing. The type column is written from the
// frontmatter type, so the content hash also fixes the type.
//
// Spec: §4.1, §4.6 (Stored layers whose ID breaks the rule)
func (r *Registry) servableRows(ctx context.Context, rows []store.ManifestRecord) []store.ManifestRecord {
	tenant := r.TenantFor(ctx)
	out := make([]store.ManifestRecord, 0, len(rows))
	for _, m := range rows {
		if !servableLayer(m.Layer) {
			continue
		}
		if !r.isRetired(tenant, m) {
			out = append(out, m)
		}
	}
	return out
}

// isRetired reports the manifest.RetiredRow verdict for m, reading and
// filling the memo. A row with no content hash is decided without the memo,
// because an empty hash does not name one set of bytes.
func (r *Registry) isRetired(tenant string, m store.ManifestRecord) bool {
	if m.ContentHash == "" {
		return manifest.RetiredRow(m.Frontmatter, m.Type)
	}
	key := retiredKey{tenant: tenant, contentHash: m.ContentHash}
	r.retiredMu.RLock()
	verdict, ok := r.retired[key]
	r.retiredMu.RUnlock()
	if ok {
		return verdict
	}
	verdict = manifest.RetiredRow(m.Frontmatter, m.Type)
	r.retiredMu.Lock()
	if r.retired == nil {
		r.retired = map[retiredKey]bool{}
	}
	r.retired[key] = verdict
	r.retiredMu.Unlock()
	return verdict
}

// servableLayer reports whether a row of layerID may be served: the empty
// layer, which has no ID, and every layer whose ID meets the §4.6 layer ID
// rule. A layer an earlier release stored under an ID the rule refuses
// serves nothing, its DOMAIN.md files and their embeddings included.
//
// Spec: §4.6 (Stored layers whose ID breaks the rule)
func servableLayer(layerID string) bool {
	return layerID == "" || layerid.Valid(layerID)
}

// servableDomains drops every DOMAIN.md record of a layer whose ID breaks
// the §4.6 layer ID rule. load_domain, search_domains, the domain
// embeddings, and a re-embed read the tenant's records through it, so a
// bypass view, which filters no layer, carries none of them either.
//
// Spec: §4.6 (Stored layers whose ID breaks the rule)
func servableDomains(recs []store.DomainRecord) []store.DomainRecord {
	out := recs[:0:0]
	for _, rec := range recs {
		if servableLayer(rec.Layer) {
			out = append(out, rec)
		}
	}
	return out
}

// servableManifests drops every row of a layer whose ID breaks the §4.6 layer
// ID rule and applies no other rule of servableRows, for a re-embed, which
// reads the tenant's rows as the store lists them.
//
// Spec: §4.6 (Stored layers whose ID breaks the rule)
func servableManifests(rows []store.ManifestRecord) []store.ManifestRecord {
	out := rows[:0:0]
	for _, m := range rows {
		if servableLayer(m.Layer) {
			out = append(out, m)
		}
	}
	return out
}
