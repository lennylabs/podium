package storetest

import (
	"context"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// MarkPendingDone completes the outbox row of the key as a drain attempt
// that read it would: it reads the row's enqueue identity and passes it to
// MarkVectorPendingDone. A key with no row is a no-op.
func MarkPendingDone(ctx context.Context, ob store.VectorOutbox, tenantID, layerID, artifactID, version string) error {
	rows, err := ob.ListVectorPending(ctx, 1<<20, time.Now().Add(100*365*24*time.Hour))
	if err != nil {
		return err
	}
	for _, p := range rows {
		if p.TenantID == tenantID && p.Layer == layerID && p.ArtifactID == artifactID && p.Version == version {
			return ob.MarkVectorPendingDone(ctx, tenantID, layerID, artifactID, version, p.EnqueueID)
		}
	}
	return nil
}
