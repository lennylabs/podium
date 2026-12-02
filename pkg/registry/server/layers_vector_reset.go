package server

import (
	"context"
	"errors"

	"github.com/lennylabs/podium/pkg/store"
)

// LayerVectorResetFunc deletes every vector the vector store holds for a
// layer ID, after a registration wrote a layer row the store did not hold
// live, and reports a deletion it could not make itself; the registration
// stands either way.
type LayerVectorResetFunc func(ctx context.Context, tenantID, layerID string)

// WithLayerVectorReset sets the vector deletion a registration over a layer
// ID that is not live runs after its write (§8.4), so a layer registered again
// starts with no vector of an earlier registration. Nil deletes nothing.
func (e *LayerEndpoint) WithLayerVectorReset(f LayerVectorResetFunc) *LayerEndpoint {
	e.vectorReset = f
	return e
}

// writeRegistration writes the registration's layer row. When the handler
// read the row as not live, the write applies only while the row is still
// not live, and the vector reset runs after it, before the registration's
// first ingest. A restore that committed after the read makes the row live:
// the registration then writes over the live row, as one under a live ID
// does, and deletes no vector.
//
// Spec: §8.4
func (e *LayerEndpoint) writeRegistration(ctx context.Context, cfg store.LayerConfig, stored store.LayerConfig, exists bool) error {
	if exists && stored.DeletedAt == nil {
		return e.store.PutLayerConfig(ctx, cfg)
	}
	switch err := e.store.PutLayerConfigUnlessLive(ctx, cfg); {
	case errors.Is(err, store.ErrLayerLive):
		return e.store.PutLayerConfig(ctx, cfg)
	case err != nil:
		return err
	}
	if e.vectorReset != nil {
		e.vectorReset(ctx, cfg.TenantID, cfg.ID)
	}
	return nil
}
