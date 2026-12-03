package serverboot

import (
	"context"
	"errors"
	"fmt"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// directoryVisibility is the visibility a start reads from a bootstrap
// layer's directory: the visibility its .layer-config declares, or the
// deployment default with declared unset.
type directoryVisibility struct {
	vis      layer.Visibility
	declared bool
}

// storedBootstrapRow returns the row the store holds for the layer, live or
// soft-deleted, and whether it holds one.
func storedBootstrapRow(ctx context.Context, st store.Store, tenantID, id string) (store.LayerConfig, bool, error) {
	lc, err := st.GetLayerConfig(ctx, tenantID, id)
	if err == nil {
		return lc, true, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return store.LayerConfig{}, false, fmt.Errorf("read layer config %s: %w", id, err)
	}
	deleted, err := st.ListDeletedLayerConfigs(ctx, tenantID)
	if err != nil {
		return store.LayerConfig{}, false, fmt.Errorf("read the deleted layer configs of tenant %s: %w", tenantID, err)
	}
	for _, d := range deleted {
		if d.ID == id {
			return d, true, nil
		}
	}
	return store.LayerConfig{}, false, nil
}

// startVisibilityRetries bounds the rereads of a start write whose
// conditional visibility write meets members another writer changed.
const startVisibilityRetries = 5

// startVisibility writes the row of a layer that --layer-path bootstraps and
// reports whether the start creates it. Under the resolved mode none the
// start applies the directory visibility, as it did before ingest
// verification. Under warn and require it applies the meet of the stored
// row's baseline and the directory visibility, so an unsigned file narrows
// and never widens; a row the store does not hold is created with no
// visibility field set and the directory visibility pending, because no
// layer step has passed for it.
//
// A held row is written without its visibility members first, and the
// members follow in a write conditional on the values the start read, which
// it repeats from a fresh read when another writer changed them in between,
// such as a cycle of another replica that narrowed the row. A change records
// layer.config_changed with the cause start through emit. The returned
// config is the row as the start left it.
//
// Spec: §4.7.11 (Visibility of a path-bootstrapped layer: Start write, Mode none)
func startVisibility(ctx context.Context, st store.Store, cfg store.LayerConfig, mode string, dir directoryVisibility, def layer.Visibility, emit ingest.AuditEmitterFunc) (store.LayerConfig, bool, error) {
	return startVisibilityDerived(ctx, st, cfg, fixedStartRow(mode), dir, def, emit)
}

// startRowDerivation derives the row a --layer-path start writes, and the
// trust mode it resolves to, from cfg and prev, the live row an attempt of the
// start write read, or nil when the store holds the layer not live.
type startRowDerivation func(cfg store.LayerConfig, prev *store.LayerConfig) (store.LayerConfig, string, error)

// fixedStartRow is the derivation that writes cfg as given under mode.
func fixedStartRow(mode string) startRowDerivation {
	return func(cfg store.LayerConfig, _ *store.LayerConfig) (store.LayerConfig, string, error) {
		return cfg, mode, nil
	}
}

// startVisibilityDerived is startVisibility with the row and the mode
// derived from the row each attempt of the start write reads.
//
// Spec: §4.7.11 (Visibility of a path-bootstrapped layer: Start write), §7.3.1 (Concurrent writes of a layer)
func startVisibilityDerived(ctx context.Context, st store.Store, cfg store.LayerConfig, derive startRowDerivation, dir directoryVisibility, def layer.Visibility, emit ingest.AuditEmitterFunc) (store.LayerConfig, bool, error) {
	created, cfg, mode, err := writeStartRowDerived(ctx, st, cfg, derive, dir, def)
	if err != nil || created {
		if created {
			cfg = withVisibilityState(cfg, startMembers(nil, mode, dir, def))
		}
		return cfg, created, err
	}
	for range startVisibilityRetries {
		cur, err := st.GetLayerConfig(ctx, cfg.TenantID, cfg.ID)
		if err != nil {
			return cfg, false, fmt.Errorf("read layer config %s: %w", cfg.ID, err)
		}
		next := withVisibilityState(cur, startMembers(&cur, mode, dir, def))
		switch err := st.SetLayerVisibilityIf(ctx, cfg.TenantID, cfg.ID, cur.VisibilityState(), next.VisibilityState()); {
		case errors.Is(err, store.ErrVisibilityChanged):
			continue
		case err != nil:
			return cfg, false, fmt.Errorf("write the visibility of layer %s: %w", cfg.ID, err)
		}
		emitStartVisibility(emit, cur, next)
		return next, false, nil
	}
	return cfg, false, fmt.Errorf("write the visibility of layer %s: the stored visibility changed during each of %d attempts", cfg.ID, startVisibilityRetries)
}

// writeStartRowDerived writes the row of a layer that --layer-path
// bootstraps without its visibility members, and reports whether the start
// created it, with the row and the mode derive gave the attempt that wrote
// it. Each attempt reads the row the store holds, derives the row to write
// from it, and writes over it with putHeldBootstrapRow, a write that applies
// only to the row the attempt read. When an unregister, a registration, an
// update, a reorder, or another start lands in between, the attempt writes
// nothing, and the next one reads the row again and writes over what it
// finds, at most startVisibilityRetries attempts in all: a row unregistered
// in between is registered again.
//
// Spec: §4.7.11 (Visibility of a path-bootstrapped layer: Start write), §7.3.1 (Writes on an unregistered layer, Concurrent writes of a layer)
func writeStartRowDerived(ctx context.Context, st store.Store, base store.LayerConfig, derive startRowDerivation, dir directoryVisibility, def layer.Visibility) (bool, store.LayerConfig, string, error) {
	for range startVisibilityRetries {
		held, found, err := storedBootstrapRow(ctx, st, base.TenantID, base.ID)
		if err != nil {
			return false, base, "", err
		}
		var prev *store.LayerConfig
		if found && held.DeletedAt == nil {
			prev = &held
		}
		cfg, mode, err := derive(base, prev)
		if err != nil {
			return false, base, "", err
		}
		if !found {
			switch _, err := st.RegisterLayerConfig(ctx, withVisibilityState(cfg, startMembers(nil, mode, dir, def)), nil, true); {
			case startWriteConflict(err):
				continue
			case err != nil:
				return false, cfg, mode, fmt.Errorf("persist layer config %s: %w", cfg.ID, err)
			}
			return true, cfg, mode, nil
		}
		switch err := putHeldBootstrapRow(ctx, st, cfg, held); {
		case startWriteConflict(err):
			continue
		case err != nil:
			return false, cfg, mode, fmt.Errorf("persist layer config %s: %w", cfg.ID, err)
		}
		return false, cfg, mode, nil
	}
	return false, base, "", fmt.Errorf("persist layer config %s: the stored layer changed during each of %d attempts", base.ID, startVisibilityRetries)
}

// startWriteConflict reports a start write that met the layer unregistered,
// registered again, or written by another guarded write since the start read
// it, which the start answers by reading the layer again.
//
// Spec: §7.3.1 (Writes on an unregistered layer, Concurrent writes of a layer)
func startWriteConflict(err error) bool {
	return errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrLayerChanged) || errors.Is(err, store.ErrLayerLive)
}

// putHeldBootstrapRow writes cfg over held, the row the store holds for a
// layer that --layer-path bootstraps, and keeps the row's visibility members.
// A live row takes the keeping write, which carries the row's created_at and
// revision so it applies to the row the start read alone and keeps the
// registration time. A soft-deleted row takes the registration write with the
// visibility members it holds, applied only while the row is still the
// soft-deleted row the start read, because the start registers the layer
// again; no cycle can change the members of a soft-deleted row, which holds
// no ingest claim.
//
// Spec: §4.7.11 (Visibility of a path-bootstrapped layer: Start write), §7.3.1 (Writes on an unregistered layer, Concurrent writes of a layer)
func putHeldBootstrapRow(ctx context.Context, st store.Store, cfg, held store.LayerConfig) error {
	if held.DeletedAt == nil {
		cfg.CreatedAt, cfg.Revision = held.CreatedAt, held.Revision
		return st.PutLayerConfigKeepingVisibility(ctx, cfg)
	}
	cfg = withVisibilityState(cfg, held.VisibilityState())
	cfg.DeletedAt = nil
	_, err := st.RegisterLayerConfig(ctx, cfg, &held, true)
	return err
}

// startMembers returns the visibility members the start write applies over
// prev, the row the store holds, or nil for a row the start creates.
func startMembers(prev *store.LayerConfig, mode string, dir directoryVisibility, def layer.Visibility) store.VisibilityState {
	applied, source := dir.vis, ingest.SourceFor(dir.declared)
	switch {
	case mode == layer.TrustModeNone:
	case prev == nil:
		applied, source = layer.Visibility{}, store.VisibilitySourceDefault
	default:
		applied, source = layer.Meet(ingest.Baseline(*prev, def), dir.vis), prev.VisibilitySource
		// A row an earlier release stored carries no source, and its
		// baseline is its stored visibility, which declared keeps.
		if source == "" {
			source = store.VisibilitySourceDeclared
		}
	}
	s := store.VisibilityState{Visibility: ingest.ToStoreVisibility(applied), Source: source}
	if p := ingest.PendingFor(applied, dir.vis); p != nil {
		v := ingest.ToStoreVisibility(*p)
		s.Pending = &v
	}
	return s
}

// withVisibilityState returns cfg with the visibility members s.
func withVisibilityState(cfg store.LayerConfig, s store.VisibilityState) store.LayerConfig {
	cfg.SetVisibility(s.Visibility)
	cfg.VisibilitySource, cfg.VisibilityPending = s.Source, s.Pending
	return cfg
}

// emitStartVisibility records layer.config_changed with the cause start
// when the start write changes the visibility members of a stored row.
func emitStartVisibility(emit ingest.AuditEmitterFunc, prev, next store.LayerConfig) {
	if emit == nil {
		return
	}
	pv, nv := ingest.FromStoreVisibility(prev.Visibility()), ingest.FromStoreVisibility(next.Visibility())
	pp, np := pendingOf(prev), pendingOf(next)
	if layer.SameVisibility(pv, nv) && prev.VisibilitySource == next.VisibilitySource && samePending(pp, np) {
		return
	}
	emit(string(audit.EventLayerConfigChanged), next.ID, ingest.VisibilityEventFields(ingest.VisibilityCauseStart,
		pv, prev.VisibilitySource, pp, nv, next.VisibilitySource, np))
}

// pendingOf returns a row's visibility_pending in the evaluator's form.
func pendingOf(lc store.LayerConfig) *layer.Visibility {
	if lc.VisibilityPending == nil {
		return nil
	}
	v := ingest.FromStoreVisibility(*lc.VisibilityPending)
	return &v
}

// samePending reports whether two optional visibilities are equal.
func samePending(a, b *layer.Visibility) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return layer.SameVisibility(*a, *b)
}

// startupAuditEmitter returns the emitter of the visibility events of a
// start: the §8.3 stream, scrubbed, recording tenant and no caller. Nil when
// the start has no audit stream.
func startupAuditEmitter(ctx context.Context, sink audit.Sink, scrubber *audit.PIIScrubber, tenant string) ingest.AuditEmitterFunc {
	if sink == nil {
		return nil
	}
	return ingestAuditEmitter(ctx, sink, scrubber, "", tenant)
}
