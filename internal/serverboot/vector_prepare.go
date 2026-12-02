package serverboot

import (
	"context"
	"log"
	"time"

	"github.com/lennylabs/podium/pkg/vector"
)

// vectorCallTimeout bounds the startup call to a managed vector backend that
// prepares its schema, and each entry of a re-key drain pass, so a hung
// backend holds neither the start nor the outbox worker.
const vectorCallTimeout = 30 * time.Second

// prepareVectorBackend lets a backend create or check its schema before the
// registry serves: the Qdrant payload indexes and the field-tokenized
// Weaviate properties, which a first write would otherwise create with the
// wrong tokenization. A failure is logged; search keeps running.
//
// Spec: §13.12
func prepareVectorBackend(ctx context.Context, vec vector.Provider) {
	p, ok := vec.(vector.Preparer)
	if !ok {
		return
	}
	pctx, cancel := context.WithTimeout(ctx, vectorCallTimeout)
	defer cancel()
	if err := p.Prepare(pctx); err != nil {
		log.Printf("vector: prepare %s: %v", vec.ID(), err)
	}
}
