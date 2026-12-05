package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/ingest"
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

// updateWrite selects the store writes of an update beyond its visibility
// condition.
type updateWrite struct {
	// trustConditional makes every write apply only while the layer stores
	// the trust requirements the handler read.
	trustConditional bool
	// reset, when not nil, is the §4.7.11 mark reset the update carries,
	// which every write applies in the same store write as the layer.
	reset *ingest.MarkReset
	// replaced receives the attestation record that a write with the reset
	// replaced.
	replaced store.AttestationRecord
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
// With w.trustConditional the write applies only while the layer stores the
// trust requirements before holds, and a changed requirement returns
// store.ErrTrustRequirementsChanged. With w.reset the write applies the mark
// reset as well and records the replaced attestation record in w. A write
// that meets a changed row returns store.ErrLayerChanged or
// store.ErrVisibilityChanged and persists nothing; the handler reads the
// layer again and applies the update once more. A refused or failed write
// therefore persists nothing, and the caller records events only after a
// write that succeeded.
//
// Spec: §7.3.1 (Concurrent writes of a layer), §4.7.11 (Visibility of a path-bootstrapped layer: Writes that keep the visibility, Mark reset)
func (e *LayerEndpoint) writeUpdatedLayer(ctx context.Context, before, cfg store.LayerConfig, vis visibilityPatch, w *updateWrite) (store.LayerConfig, store.LayerConfig, error) {
	keep, putIf := e.updateWrites(before, w)
	if vis.carried() {
		if err := putIf(ctx, cfg, before.VisibilityState()); err != nil {
			return cfg, before, err
		}
		// Spec: §7.3.1 (Patch semantics on the update body, Removed
		// artifacts) — the write keeps the ingest record as stored, which a
		// cycle that ended after the read above has advanced, so the
		// response reads the layer back as the keeping write does. A read
		// back that fails after the write committed answers the layer
		// derived from before: a write that changed the ref of a git layer
		// emptied the last ingested reference.
		if stored, err := e.store.GetLayerConfig(ctx, cfg.TenantID, cfg.ID); err == nil {
			return stored, before, nil
		}
		if store.UpdateEmptiesIngestedRef(before, cfg) {
			cfg.LastIngestedRef = ""
		}
		return withReset(cfg, w), before, nil
	}
	if err := keep(ctx, cfg); err != nil {
		return cfg, before, err
	}
	stored, err := e.store.GetLayerConfig(ctx, cfg.TenantID, cfg.ID)
	if err != nil {
		return withReset(cfg, w), before, nil
	}
	return stored, withVisibilityOf(before, stored), nil
}

// updateWrites returns the keeping write and the write conditional on the
// visibility members that an update of the layer read as before uses under w.
//
// Spec: §7.3.1 (Patch semantics on the update body), §4.7.11 (Mark reset)
func (e *LayerEndpoint) updateWrites(before store.LayerConfig, w *updateWrite) (keep func(context.Context, store.LayerConfig) error, putIf func(context.Context, store.LayerConfig, store.VisibilityState) error) {
	if w.reset != nil {
		var cond store.LayerWriteConditions
		if w.trustConditional {
			expect := before.TrustRequirements
			cond.Trust = &expect
		}
		write := func(ctx context.Context, cfg store.LayerConfig, cond store.LayerWriteConditions) error {
			prior, err := e.store.PutLayerConfigWithReset(ctx, cfg, w.reset.ToCommit, cond)
			w.replaced = prior
			return err
		}
		keep = func(ctx context.Context, cfg store.LayerConfig) error { return write(ctx, cfg, cond) }
		putIf = func(ctx context.Context, cfg store.LayerConfig, s store.VisibilityState) error {
			c := cond
			c.Visibility = &s
			return write(ctx, cfg, c)
		}
		return keep, putIf
	}
	if w.trustConditional {
		// Spec: §7.3.1 (Patch semantics on the update body) — the write
		// applies only while the layer stores the requirements read.
		keep = func(ctx context.Context, cfg store.LayerConfig) error {
			return e.store.PutLayerConfigIfTrust(ctx, cfg, before.TrustRequirements, nil)
		}
		putIf = func(ctx context.Context, cfg store.LayerConfig, s store.VisibilityState) error {
			return e.store.PutLayerConfigIfTrust(ctx, cfg, before.TrustRequirements, &s)
		}
		return keep, putIf
	}
	return e.store.PutLayerConfigKeepingVisibility, e.store.PutLayerConfigIf
}

// withReset returns cfg with the mark and the recorded commit that the reset
// of w stored, for a layer the update wrote and did not read back.
func withReset(cfg store.LayerConfig, w *updateWrite) store.LayerConfig {
	if w.reset != nil {
		cfg.Mark, cfg.Commit = nil, w.reset.ToCommit
	}
	return cfg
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
