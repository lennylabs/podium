package core

import (
	"context"
	"fmt"

	"github.com/lennylabs/podium/pkg/vector"
)

// LegacyDomainVectorVersion is the version under which a release that did not
// key domain embeddings by layer stored them. No search reads such a row
// (§4.7).
const LegacyDomainVectorVersion = "@domain"

// deleteLayerlessKey deletes, on a backend that reports vectors without a
// layer (the managed backends), the vector an earlier release wrote without a
// layer under the (id, version) key, before a re-embed writes the row again.
// On Pinecone that row has an ID of its own, which the rewrite would leave
// behind. Other backends are left alone: the collocated ones lose such rows
// in the startup repair.
//
// Spec: §4.7
func (r *Registry) deleteLayerlessKey(ctx context.Context, tenantID, id, version string) error {
	if _, ok := r.vector.(vector.LayerlessDetector); !ok {
		return nil
	}
	if err := r.vector.Delete(ctx, tenantID, "", id, version); err != nil {
		return fmt.Errorf("vector delete: %w", err)
	}
	return nil
}
