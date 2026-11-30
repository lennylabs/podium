package server

import (
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// recoveryWindow is the §8.4 window within which an unregistered layer can be
// restored. The store retention sweep can delete the layer's vectors once the
// window has ended, so a restore past it is refused rather than returning a
// layer whose vectors are gone.
type recoveryWindow struct {
	d   time.Duration
	now func() time.Time
}

// WithRecoveryWindow bounds restore, and the listing of unregistered layers,
// to layers unregistered less than d ago (§8.4 PODIUM_LAYER_RECOVERY_DAYS).
// now is the clock; nil uses the wall clock. A d of zero or less leaves the
// window unbounded, as a sweep that purges nothing does.
//
// Spec: §8.4
func (e *LayerEndpoint) WithRecoveryWindow(d time.Duration, now func() time.Time) *LayerEndpoint {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	e.recovery = recoveryWindow{d: d, now: now}
	return e
}

// recoverable reports whether the unregistered layer is still within the
// recovery window.
//
// Spec: §8.4
func (w recoveryWindow) recoverable(cfg store.LayerConfig) bool {
	if w.d <= 0 || cfg.DeletedAt == nil {
		return true
	}
	return cfg.DeletedAt.After(w.now().Add(-w.d))
}

// withinWindow returns the unregistered layers still within the window.
func (w recoveryWindow) withinWindow(layers []store.LayerConfig) []store.LayerConfig {
	out := make([]store.LayerConfig, 0, len(layers))
	for _, cfg := range layers {
		if w.recoverable(cfg) {
			out = append(out, cfg)
		}
	}
	return out
}
