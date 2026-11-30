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

// deleteLayerlessKey deletes, after a re-embed wrote the row of (id,
// version) with its layer, the row an earlier release wrote without a layer
// under that key, where the write left it behind: on a backend whose
// layerless rows have keys of their own (Pinecone), or, when separate is
// set, on every backend that deletes such rows (a DOMAIN.md's legacy row,
// whose version differs from the one the write records). On Qdrant and
// Weaviate an artifact's write replaces its layerless row, so nothing is
// deleted there and a failed embedding leaves the current vector in place.
// The collocated backends lose such rows in the startup repair.
//
// Spec: §4.7
func (r *Registry) deleteLayerlessKey(ctx context.Context, tenantID, id, version string, separate bool) error {
	d, ok := r.vector.(vector.LayerlessDeleter)
	if !ok || (!separate && !d.LayerlessKeySeparate()) {
		return nil
	}
	if err := d.DeleteLayerless(ctx, tenantID, id, version); err != nil {
		return fmt.Errorf("vector delete: %w", err)
	}
	return nil
}
