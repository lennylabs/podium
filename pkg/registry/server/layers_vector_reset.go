package server

import (
	"context"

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

// writeRegistration writes the registration's layer row over the row the
// handler read, stored when exists, and only while the store holds that row
// with the revision read, or holds none when the handler read none; it
// returns store.ErrLayerChanged otherwise. When the write lands on a row the
// store did not hold live, the vector reset runs after it, before the
// registration's first ingest. A restore that committed after the read makes
// the row live: the registration then writes over the live row, as one under
// a live ID does, and deletes no vector.
//
// Spec: §8.4, §7.3.1 (Concurrent writes of a layer)
func (e *LayerEndpoint) writeRegistration(ctx context.Context, cfg store.LayerConfig, stored store.LayerConfig, exists bool) error {
	var read *store.LayerConfig
	if exists {
		read = &stored
	}
	live, err := e.store.RegisterLayerConfig(ctx, cfg, read, false)
	if err != nil {
		return err
	}
	if !live && e.vectorReset != nil {
		e.vectorReset(ctx, cfg.TenantID, cfg.ID)
	}
	return nil
}
