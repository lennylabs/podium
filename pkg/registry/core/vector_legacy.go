package core

import (
	"context"
	"fmt"

	"github.com/lennylabs/podium/pkg/store"
)

// hasLegacyVectors reports whether the tenant may hold vectors written without
// a layer, which no search matches (§4.7). The mark lives in the metadata
// store, so every replica reads the same answer. A mark that cannot be read
// counts as set: search then reports degraded rather than a result it cannot
// vouch for.
//
// Spec: §4.7
func (r *Registry) hasLegacyVectors(ctx context.Context, tenant string) bool {
	marked, err := r.store.VectorLayerMark(ctx, tenant)
	return marked || err != nil
}

// ReembedDomains re-embeds every DOMAIN.md of the tenant in ctx into the
// domain index, as the domain part of a full re-embed does. The startup
// repair runs it after deleting a tenant's domain embeddings that recorded no
// layer (§4.7). It returns the number of records and the failures.
//
// Spec: §4.7
func (r *Registry) ReembedDomains(ctx context.Context) (*ReembedResult, error) {
	if !r.vectorSearchActive() {
		return nil, ErrReembedUnavailable
	}
	recs, err := r.store.ListDomains(ctx, r.TenantFor(ctx))
	if err != nil {
		return nil, fmt.Errorf("reembed: list domains: %w", err)
	}
	res := &ReembedResult{}
	r.reembedDomainRecords(ctx, recs, res)
	return res, nil
}

// reembedDomainRecords re-embeds each DOMAIN.md record into the domain index
// and counts it in res.
func (r *Registry) reembedDomainRecords(ctx context.Context, recs []store.DomainRecord, res *ReembedResult) {
	for _, dr := range recs {
		res.Total++
		err := r.embedAndUpsertDomain(ctx, dr)
		if err == nil {
			err = r.deleteLayerlessKey(ctx, dr.TenantID, dr.Path, LegacyDomainVectorVersion, true)
		}
		if err == nil {
			// Spec: §4.7 (Domain embeddings) — the embedding now holds the
			// record's text, so its pending deletion is cleared.
			err = r.store.SetDomainEmbeddingPending(ctx, dr.TenantID, store.DomainKey{Layer: dr.Layer, Path: dr.Path}, false)
		}
		if err != nil {
			res.Failed = append(res.Failed, ReembedFailure{ArtifactID: dr.Path, Version: DomainVectorVersion(dr.Layer), Reason: err.Error()})
			continue
		}
		res.Succeeded++
	}
}
