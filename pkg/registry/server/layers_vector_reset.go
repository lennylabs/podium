package server

import (
	"context"

	"github.com/lennylabs/podium/pkg/store"
)

// LayerVectorResetFunc deletes every vector the vector store holds for a
// layer ID, before a registration writes a layer row the store does not hold
// live, and reports a deletion it could not make itself; the registration
// proceeds either way.
type LayerVectorResetFunc func(ctx context.Context, tenantID, layerID string)

// WithLayerVectorReset sets the vector deletion a registration over a layer
// ID runs before it writes the layer row (§8.4), so a layer registered again
// starts with no vector of an earlier registration. Nil deletes nothing.
func (e *LayerEndpoint) WithLayerVectorReset(f LayerVectorResetFunc) *LayerEndpoint {
	e.vectorReset = f
	return e
}

// resetLayerVectors runs the vector reset for a registration whose layer row
// the store does not hold live: a new ID or an unregistered one.
//
// Spec: §8.4
func (e *LayerEndpoint) resetLayerVectors(ctx context.Context, tenantID, layerID string, stored store.LayerConfig, exists bool) {
	if e.vectorReset == nil || (exists && stored.DeletedAt == nil) {
		return
	}
	e.vectorReset(ctx, tenantID, layerID)
}
