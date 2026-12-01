package serverboot

import (
	"context"
	"errors"
	"log"

	"github.com/lennylabs/podium/pkg/store"
)

// registrationVectorReset returns the §8.4 deletion of a layer ID's vectors
// that a registration over a row the store does not hold live runs first,
// so a layer registered again starts with no vector of an earlier
// registration. A deletion the vector store does not confirm, or a backend
// that did not open, is reported through r as a deferred purge with the
// purge field registration; the registration proceeds, and the earlier
// registration's soft-deleted rows lose their vectors at their own purge.
// Nil when no vector backend is configured.
//
// Spec: §8.4
func registrationVectorReset(r storeRetention) func(ctx context.Context, tenantID, layerID string) {
	if r.vec == nil && !r.vecOpenFailed {
		return nil
	}
	return func(ctx context.Context, tenantID, layerID string) {
		err := errVectorBackendUnavailable
		if r.vec != nil {
			err = r.vec.DeleteLayer(ctx, tenantID, layerID)
		}
		if err != nil {
			r.deferPurge(ctx, purgeOfRegistration, tenantID, layerID, err)
		}
	}
}

// resetUnheldLayerVectors runs reset for a layer a start is about to
// register, when the store does not hold the layer's row live. A store read
// that fails is logged and resets nothing; the start's own write reports the
// store.
//
// Spec: §8.4
func resetUnheldLayerVectors(ctx context.Context, st store.Store, reset func(context.Context, string, string), tenantID, layerID string) {
	if reset == nil {
		return
	}
	_, err := st.GetLayerConfig(ctx, tenantID, layerID)
	switch {
	case err == nil:
		return
	case !errors.Is(err, store.ErrNotFound):
		log.Printf("vector: read layer %s of tenant %s before its registration: %v", layerID, tenantID, err)
		return
	}
	reset(ctx, tenantID, layerID)
}
