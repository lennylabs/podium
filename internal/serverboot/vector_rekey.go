package serverboot

import (
	"context"
	"log"
	"time"

	"github.com/lennylabs/podium/pkg/registry/core"
)

// rekeyDrain returns one pass of the §13.4 re-key drain, which the vector
// outbox worker runs before each of its passes, so the drain runs after the
// registry serves, at the outbox interval, and stops with the worker. Each
// pass takes up to batch entries; an entry whose step fails stays for a later
// pass, and each entry runs under entryTimeout
// (PODIUM_VECTOR_REKEY_TIMEOUT_SECONDS). A backend whose IDs the per-layer keys did not change has no work
// list, and the pass returns at once.
//
// Spec: §4.7 (Vectors written before per-layer keys), §13.4 (Key migrations)
func rekeyDrain(reg *core.Registry, batch int, entryTimeout time.Duration) func(context.Context) {
	return func(ctx context.Context) {
		res, err := reg.DrainVectorRekey(ctx, batch, entryTimeout)
		if err != nil {
			log.Printf("%v", err)
			return
		}
		if res != (core.RekeyResult{}) {
			log.Printf("vector re-key: %d moved to the per-layer IDs, %d queued for an embedding, %d without a row removed, %d left for a later pass",
				res.Moved, res.Queued, res.Dropped, res.Failed)
		}
	}
}
