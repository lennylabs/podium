package serverboot

import (
	"context"
	"errors"

	"github.com/lennylabs/podium/pkg/store"
)

// registrationVectorReset returns the §8.4 deletion of a layer ID's vectors
// that a registration over a row the store did not hold live runs after its
// write,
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

// registerAndReset writes cfg, the row of a layer a start registers, and
// runs reset after the write when the store did not hold the row live: the
// write applies only while the row is not live, so a restore that commits
// first keeps its vectors, and the reset runs before the start's ingest.
//
// Spec: §8.4
func registerAndReset(ctx context.Context, st store.Store, reset func(context.Context, string, string), cfg store.LayerConfig) error {
	switch err := st.PutLayerConfigUnlessLive(ctx, cfg); {
	case errors.Is(err, store.ErrLayerLive):
		return st.PutLayerConfig(ctx, cfg)
	case err != nil:
		return err
	}
	if reset != nil {
		reset(ctx, cfg.TenantID, cfg.ID)
	}
	return nil
}

// startRegistrationStore is the store a --layer-path start writes its layer
// rows through: the start writes a row with PutLayerConfig only when the store
// does not hold it live, so that write takes registerAndReset's conditional
// write and vector reset. Every other method is the store's.
type startRegistrationStore struct {
	store.Store
	reset func(context.Context, string, string)
}

// PutLayerConfig writes the start's registration of a row that is not live
// and resets the layer's vectors after it.
//
// Spec: §8.4
func (s startRegistrationStore) PutLayerConfig(ctx context.Context, cfg store.LayerConfig) error {
	return registerAndReset(ctx, s.Store, s.reset, cfg)
}
