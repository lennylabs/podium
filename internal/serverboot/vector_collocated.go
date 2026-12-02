package serverboot

import (
	"context"

	"github.com/lennylabs/podium/pkg/embedding"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// collocatedVectorIngest carries the ingest-time embedding closures for a
// collocated vector backend (pgvector, sqlite-vec). The spec requires these
// backends to compute and store the embedding in the same transaction as the
// manifest commit (§4.7: "The collocated defaults (pgvector, sqlite-vec)
// sidestep the outbox entirely; embeddings and metadata commit in a single
// database transaction"). The bootstrap and reingest paths attach these to the
// ingest request so boot-ingested and reingested artifacts are actually
// embedded into the backend rather than left BM25-only.
//
// The zero value (all nil) is the no-vector or outbox case: the bootstrap paths
// pass it through unchanged and ingest writes no vector inline.
type collocatedVectorIngest struct {
	Embedder        ingest.EmbedderFunc
	VectorPut       ingest.VectorPutFunc
	DomainVectorPut ingest.DomainVectorPutFunc
	// VectorDelete removes the vectors of the versions a §4.6 takeover
	// deleted. Run sets it after buildCollocatedVectorIngest returns, for
	// every vector backend, collocated or managed, because the takeover's
	// deletion applies whichever path wrote the vector.
	VectorDelete ingest.VectorDeleteFunc
	// DomainVectorDelete deletes a layer's stale DOMAIN.md embedding on a
	// cycle that embeds no DOMAIN.md. Run sets it for every vector backend.
	DomainVectorDelete ingest.DomainVectorDeleteFunc
	// LayerReset deletes a layer ID's vectors before a start registers the
	// layer over a row the store does not hold live (§8.4). Run sets it for
	// every vector backend; nil deletes nothing.
	LayerReset func(ctx context.Context, tenantID, layerID string)
	// SemanticOverlap is the §7.3.1 overlap computation each reingest path
	// runs after its writes on a collocated backend. Run sets it after
	// buildCollocatedVectorIngest returns, from the check's configuration; it
	// rides here so the reingest paths receive every search-index hook
	// through one value. The bootstrap paths ignore it, because the startup
	// ingest computes no overlap and the startup pass computes its artifacts.
	// Nil when the check is off or the backend is managed.
	SemanticOverlap ingest.SemanticOverlapFunc
}

// buildCollocatedVectorIngest returns the ingest-time embedding closures for a
// collocated vector backend, or the zero value when embedding at ingest does
// not apply. It applies only when a vector backend and a local embedder are
// both present and the backend is not routed through the §4.7.2 outbox (the
// managed-backend path, which defers the write to the drain worker). A
// self-embedding backend has no local embedder, so it returns the zero value
// and ingest stores no vector inline; that backend's text projection is written
// through its own put path, not handled here.
//
// The VectorPut closure mirrors core.upsertVector: a model-versioned backend
// (pgvector, sqlite-vec) tags each row with the embedder's model id so a later
// query restricts to the current model and a re-embed can purge stale-model
// rows (§4.7 model versioning), and, like every write of a row's vector, it
// marks the row's §13.4 re-key entry in rekey before the write and deletes
// the entry after it; a nil rekey keeps no work list. The DomainVectorPut
// closure embeds DOMAIN.md projections the same way so search_domains has a
// current semantic index.
func buildCollocatedVectorIngest(vec vector.Provider, emb embedding.Provider, useVectorOutbox bool, rekey store.VectorRekey) collocatedVectorIngest {
	if vec == nil || emb == nil || useVectorOutbox {
		return collocatedVectorIngest{}
	}
	mv, modelVersioned := vector.ModelVersionedOf(vec)
	model := emb.Model()
	return collocatedVectorIngest{
		Embedder: func(ctx context.Context, text string) ([]float32, error) {
			vecs, err := emb.Embed(ctx, []string{text})
			if err != nil {
				return nil, err
			}
			return vecs[0], nil
		},
		VectorPut: func(ctx context.Context, tenantID, layerID, artifactID, version string, v []float32) error {
			if rekey != nil {
				if err := core.MarkVectorRekey(ctx, rekey, tenantID, layerID, artifactID, version); err != nil {
					return err
				}
			}
			var err error
			if modelVersioned {
				err = mv.PutModel(ctx, tenantID, layerID, artifactID, version, v, model)
			} else {
				err = vec.Put(ctx, tenantID, layerID, artifactID, version, v)
			}
			if err != nil || rekey == nil {
				return err
			}
			return core.ReleaseOldVectorID(ctx, rekey, vec, tenantID, layerID, artifactID, version)
		},
		DomainVectorPut: func(ctx context.Context, tenantID, layerID, path string, v []float32) error {
			// A nil vector deletes the layer's row for the path (§4.7).
			if v == nil {
				return vec.Delete(ctx, tenantID, layerID, path, core.DomainVectorVersion(layerID))
			}
			if modelVersioned {
				return mv.PutModel(ctx, tenantID, layerID, path, core.DomainVectorVersion(layerID), v, model)
			}
			return vec.Put(ctx, tenantID, layerID, path, core.DomainVectorVersion(layerID), v)
		},
	}
}

// buildDomainVectorDelete returns the deletion of one layer's DOMAIN.md
// embedding for vec, and nil when the registry has no vector backend.
//
// Spec: §4.7 (Domain embeddings)
func buildDomainVectorDelete(vec vector.Provider) ingest.DomainVectorDeleteFunc {
	if vec == nil {
		return nil
	}
	return func(ctx context.Context, tenantID, layerID, path string) error {
		return vec.Delete(ctx, tenantID, layerID, path, core.DomainVectorVersion(layerID))
	}
}

// buildVectorDelete returns the §4.6 takeover's vector deletion for vec, and
// nil when the registry has no vector backend.
//
// Spec: §4.6 (Collisions), §4.7
func buildVectorDelete(vec vector.Provider) ingest.VectorDeleteFunc {
	if vec == nil {
		return nil
	}
	return vec.Delete
}
