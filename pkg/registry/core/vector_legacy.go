package core

import (
	"context"
	"fmt"

	"github.com/lennylabs/podium/pkg/store"
)

// MarkLegacyVectors records that the vector backend holds vectors of tenant
// that record no layer, which no search query matches (§4.7). Every search of
// the tenant then reports Degraded until a full re-embed completes.
//
// Spec: §4.7
func (r *Registry) MarkLegacyVectors(tenant string) {
	r.legacyMu.Lock()
	defer r.legacyMu.Unlock()
	if r.legacyVectors == nil {
		r.legacyVectors = map[string]bool{}
	}
	r.legacyVectors[tenant] = true
}

// clearLegacyVectors drops the tenant's layerless-vector mark.
func (r *Registry) clearLegacyVectors(tenant string) {
	r.legacyMu.Lock()
	defer r.legacyMu.Unlock()
	delete(r.legacyVectors, tenant)
}

// hasLegacyVectors reports whether the tenant is marked by MarkLegacyVectors.
func (r *Registry) hasLegacyVectors(tenant string) bool {
	r.legacyMu.Lock()
	defer r.legacyMu.Unlock()
	return r.legacyVectors[tenant]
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
		err := r.deleteLayerlessKey(ctx, dr.TenantID, dr.Path, LegacyDomainVectorVersion)
		if err == nil {
			err = r.embedAndUpsertDomain(ctx, dr)
		}
		if err != nil {
			res.Failed = append(res.Failed, ReembedFailure{ArtifactID: dr.Path, Version: DomainVectorVersion(dr.Layer), Reason: err.Error()})
			continue
		}
		res.Succeeded++
	}
}
