package serverboot

import (
	"context"
	"fmt"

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

// registerAndReset writes cfg, the row of a declared layer a start writes,
// and runs reset after the write when the store did not hold the row live,
// before the start's ingest. Each attempt reads the row: over a live row it
// writes the declared fields with the revision it read and keeps the row's
// registration time and ingest record, and over an absent or soft-deleted
// row it registers the layer, only while the row is still the one it read,
// so a restore that commits first keeps its vectors. When an unregister, a
// registration, an update, a reorder, or another start lands between the read
// and the write, the attempt writes nothing and the next one reads the row
// again, at most startVisibilityRetries attempts in all.
//
// Spec: §8.4, §7.3.1 (Declared layers, Concurrent writes of a layer)
func registerAndReset(ctx context.Context, st store.Store, reset func(context.Context, string, string), cfg store.LayerConfig) error {
	rs := startRegistrationStore{Store: st, reset: reset}
	for range startVisibilityRetries {
		held, found, err := storedBootstrapRow(ctx, st, cfg.TenantID, cfg.ID)
		if err != nil {
			return err
		}
		switch err := writeDeclaredRow(ctx, rs, cfg, held, found); {
		case startWriteConflict(err):
			continue
		case err != nil:
			return err
		}
		return nil
	}
	return fmt.Errorf("the stored layer changed during each of %d attempts", startVisibilityRetries)
}

// writeDeclaredRow writes cfg over held, the row the start read when found.
func writeDeclaredRow(ctx context.Context, st store.Store, cfg, held store.LayerConfig, found bool) error {
	if found && held.DeletedAt == nil {
		cfg.Revision = held.Revision
		return st.PutDeclaredLayerConfig(ctx, cfg)
	}
	var read *store.LayerConfig
	if found {
		read = &held
	}
	_, err := st.RegisterLayerConfig(ctx, cfg, read, true)
	return err
}

// startRegistrationStore is the store a start writes its layer rows
// through: a registration over a row the store did not hold live resets the
// layer's vectors after its write. Every other method is the store's.
type startRegistrationStore struct {
	store.Store
	reset func(context.Context, string, string)
}

// RegisterLayerConfig writes the start's registration and resets the
// layer's vectors after it when the store did not hold the row live.
//
// Spec: §8.4
func (s startRegistrationStore) RegisterLayerConfig(ctx context.Context, cfg store.LayerConfig, read *store.LayerConfig, unlessLive bool) (bool, error) {
	live, err := s.Store.RegisterLayerConfig(ctx, cfg, read, unlessLive)
	if err == nil && !live && s.reset != nil {
		s.reset(ctx, cfg.TenantID, cfg.ID)
	}
	return live, err
}
