package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// declareUpdatedVisibility records an update that changed the visibility of
// a layer that --layer-path bootstraps, which its visibility_source marks:
// the source becomes declared, so the updated visibility is the baseline the
// next start and cycle meet with the directory, and a pending visibility the
// update now applies is cleared. An update that leaves the visibility as it
// was changes neither member, so a client that returns the layer object it
// read stores nothing.
//
// Spec: §4.7.11 (Visibility of a path-bootstrapped layer: Updates), §7.3.1
func declareUpdatedVisibility(before, cfg store.LayerConfig) store.LayerConfig {
	vis := core.VisibilityOf(cfg)
	if cfg.VisibilitySource == "" || layer.SameVisibility(core.VisibilityOf(before), vis) {
		return cfg
	}
	cfg.VisibilitySource = store.VisibilitySourceDeclared
	if p := cfg.VisibilityPending; p != nil {
		pending := layer.Visibility{Public: p.Public, Organization: p.Organization, Groups: p.Groups, Users: p.Users}
		if layer.SameVisibility(pending, vis) {
			cfg.VisibilityPending = nil
		}
	}
	return cfg
}

// carried reports whether the update body carries a visibility member.
func (p visibilityPatch) carried() bool {
	return p.public != nil || p.organization != nil || p.groups != nil || p.users != nil
}

// layerWriteAttempts bounds the attempts of a register, an update, and a
// reorder whose write meets a layer another writer changed after the
// operation read it, the attempts of the visibility condition included.
//
// Spec: §7.3.1 (Concurrent writes of a layer, The layer object)
const layerWriteAttempts = 5

// errLayerContended reports a register, an update, or a reorder whose write
// met a changed layer on every attempt.
var errLayerContended = errors.New("the layer changed during each attempt to write it; retry the request")

// writeContended answers the attempt of a layer write that met a changed
// layer: it reports that the operation reads the layer again and applies
// itself once more, or, on the last attempt, answers 503 registry.unavailable
// having stored nothing.
//
// Spec: §7.3.1 (Concurrent writes of a layer)
func writeContended(w http.ResponseWriter, last bool) bool {
	if !last {
		return true
	}
	writeError(w, http.StatusServiceUnavailable, "registry.unavailable", errLayerContended.Error())
	return false
}

// layerChanged reports a write that met a layer another writer changed
// after the operation read it: a guarded write, or a cycle's visibility
// write under the visibility condition.
//
// Spec: §7.3.1 (Concurrent writes of a layer, The layer object)
func layerChanged(err error) bool {
	return errors.Is(err, store.ErrLayerChanged) || errors.Is(err, store.ErrVisibilityChanged)
}

// writeUpdatedLayer stores an updated layer and returns the row as stored and
// the row it replaced, both with the visibility members the store held.
//
// The write applies only to the revision of the row its handler read,
// before. An update that carries a visibility member writes the whole row in
// one write conditional also on the visibility members before holds. An
// update that carries none writes with the keeping write, so a cycle's
// narrowing of the visibility that landed after the read stays in force, and
// reads the row back so the response reports the members the store kept.
// With trustConditional the write applies only while the layer stores the
// trust requirements before holds, and a changed requirement returns
// store.ErrTrustRequirementsChanged. A write that meets a changed row returns
// store.ErrLayerChanged or store.ErrVisibilityChanged and persists nothing;
// the handler reads the layer again and applies the update once more.
//
// Spec: §7.3.1 (Concurrent writes of a layer), §4.7.11 (Visibility of a path-bootstrapped layer: Writes that keep the visibility)
func (e *LayerEndpoint) writeUpdatedLayer(ctx context.Context, before, cfg store.LayerConfig, vis visibilityPatch, trustConditional bool) (store.LayerConfig, store.LayerConfig, error) {
	keep := e.store.PutLayerConfigKeepingVisibility
	putIf := e.store.PutLayerConfigIf
	if trustConditional {
		// Spec: §7.3.1 (Patch semantics on the update body) — the write
		// applies only while the layer stores the requirements read.
		keep = func(ctx context.Context, cfg store.LayerConfig) error {
			return e.store.PutLayerConfigIfTrust(ctx, cfg, before.TrustRequirements, nil)
		}
		putIf = func(ctx context.Context, cfg store.LayerConfig, s store.VisibilityState) error {
			return e.store.PutLayerConfigIfTrust(ctx, cfg, before.TrustRequirements, &s)
		}
	}
	if vis.carried() {
		if err := putIf(ctx, cfg, before.VisibilityState()); err != nil {
			return cfg, before, err
		}
		// Spec: §7.3.1 (Patch semantics on the update body) — a write that
		// changed the ref of a git layer emptied the last ingested
		// reference. The write applied to the revision before carries, so
		// the response derives the effect from before with no read back,
		// which could fail after the write committed.
		if store.UpdateEmptiesIngestedRef(before, cfg) {
			cfg.LastIngestedRef = ""
		}
		return cfg, before, nil
	}
	if err := keep(ctx, cfg); err != nil {
		return cfg, before, err
	}
	stored, err := e.store.GetLayerConfig(ctx, cfg.TenantID, cfg.ID)
	if err != nil {
		return cfg, before, nil
	}
	return stored, withVisibilityOf(before, stored), nil
}

// withVisibilityOf returns cfg with the visibility members of from.
func withVisibilityOf(cfg, from store.LayerConfig) store.LayerConfig {
	s := from.VisibilityState()
	cfg.SetVisibility(s.Visibility)
	cfg.VisibilitySource, cfg.VisibilityPending = s.Source, s.Pending
	return cfg
}

// signedVisibilityWarning is the warning of an update that changed the
// visibility of a layer that --layer-path bootstraps whose trust mode
// resolves to warn or require: the next cycle that passes the layer step
// applies the signed .layer-config again, so a narrowing made through the
// update lasts until then.
//
// Spec: §7.3.1, §4.7.11 (Visibility of a path-bootstrapped layer: Updates)
//
// The mode reads the floor of the layer's tenant. A floor that cannot be
// read is read as the floor's mode require, so the warning is given rather
// than dropped; it changes nothing the update stored.
func (e *LayerEndpoint) signedVisibilityWarning(ctx context.Context, before, cfg store.LayerConfig) []string {
	if cfg.VisibilitySource == "" || layer.SameVisibility(core.VisibilityOf(before), core.VisibilityOf(cfg)) {
		return nil
	}
	floor, err := e.trustFloors.Floor(ctx, cfg.TenantID)
	if err != nil {
		floor.Mode = layer.TrustModeRequire
	}
	mode := layer.ResolveTrustMode(cfg.TrustMode, floor.Mode, e.trustDefault)
	if mode != layer.TrustModeWarn && mode != layer.TrustModeRequire {
		return nil
	}
	return []string{fmt.Sprintf("layer %q is loaded from --layer-path under trust mode %s: the next ingest cycle that passes the layer step applies the signed .layer-config again, so this visibility lasts until then; make a lasting narrowing in .layer-config", cfg.ID, mode)}
}
