package serverboot

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// legacyDomainVersion is the version under which a release that did not key
// domain embeddings by layer stored them. No search reads such a row (§4.7).
const legacyDomainVersion = core.LegacyDomainVectorVersion

// legacyCheckTimeout bounds each startup call to a managed vector backend
// that prepares its schema or looks for vectors without a layer.
const legacyCheckTimeout = 30 * time.Second

// defaultVectorLayerCheckSeconds is the default of
// PODIUM_VECTOR_LAYER_CHECK_INTERVAL_SECONDS (§13.12).
const defaultVectorLayerCheckSeconds = 300

// layerIDs returns the identifiers of layers.
func layerIDs(layers []layer.Layer) []string {
	out := make([]string, len(layers))
	for i, l := range layers {
		out[i] = l.ID
	}
	return out
}

// prepareVectorBackend lets a backend create or check its schema before the
// registry serves: the Qdrant payload indexes and the field-tokenized
// Weaviate properties, which a first write would otherwise create with the
// wrong tokenization. A failure is logged; search keeps running.
//
// Spec: §13.12
func prepareVectorBackend(ctx context.Context, vec vector.Provider) {
	p, ok := vec.(vector.Preparer)
	if !ok {
		return
	}
	pctx, cancel := context.WithTimeout(ctx, legacyCheckTimeout)
	defer cancel()
	if err := p.Prepare(pctx); err != nil {
		log.Printf("vector: prepare %s: %v", vec.ID(), err)
	}
}

// legacyRepair is the §4.7 repair or detection of the vectors that record no
// layer, per tenant.
type legacyRepair struct {
	st  store.Store
	vec vector.Provider
	reg *core.Registry
	// staticLayers are the layers the registry configuration declares.
	staticLayers []string
	// retry is the interval at which a check that could not answer runs
	// again (PODIUM_VECTOR_LAYER_CHECK_INTERVAL_SECONDS). Zero selects the
	// default.
	retry time.Duration
	// writers counts the retry goroutines so the registry's shutdown waits
	// for them; nil counts none.
	writers *backgroundWriters
}

// repairLegacyVectors runs the §4.7 repair of the vectors that record no
// layer, in every tenant. It first marks each tenant whose repair has never
// completed, so search reports degraded from the first moment of the first
// start after an upgrade, while a later start leaves a repaired tenant
// unmarked during its check. Each tenant's repair or check clears the mark
// and records the completed repair once it finds no such vector. On a backend that can enumerate such rows (LayerBackfiller) it
// backfills each tenant's rows from the manifests in batches and re-embeds
// the tenant's DOMAIN.md files when it deleted a layerless domain embedding.
// On a backend that can only detect them (LayerlessDetector) it checks every
// tenant concurrently. A repair or a check that cannot complete keeps the
// mark and runs again every retry interval until it does. The mark lives in
// the metadata store, so every replica reports it. The registry calls it in
// the background once it serves; it returns when the first pass is done, and
// the retries run until ctx ends.
//
// Spec: §4.7
func repairLegacyVectors(ctx context.Context, r legacyRepair) {
	bf, canBackfill := r.vec.(vector.LayerBackfiller)
	det, canDetect := r.vec.(vector.LayerlessDetector)
	if !canBackfill && !canDetect {
		return
	}
	tenants, err := r.st.ListTenants(ctx)
	if err != nil {
		log.Printf("vector: layer repair: list tenants: %v", err)
		return
	}
	for _, t := range tenants {
		r.premark(ctx, t.ID)
	}
	if canBackfill {
		for _, t := range tenants {
			pass := func() bool { return r.backfillTenant(ctx, bf, t.ID) }
			if !pass() {
				r.spawn(func() { r.retryUntil(ctx, pass) })
			}
		}
		return
	}
	var wg sync.WaitGroup
	for _, t := range tenants {
		wg.Add(1)
		go func(tenant string) {
			defer wg.Done()
			pass := func() bool { return r.checkTenant(ctx, det, tenant) }
			if !pass() {
				r.spawn(func() { r.retryUntil(ctx, pass) })
			}
		}(t.ID)
	}
	wg.Wait()
}

// backfillTenant repairs one tenant on a collocated backend, which the
// caller has marked. It clears the mark when the repair completes, and
// reports whether it did; a scan or a write that fails keeps the mark.
func (r legacyRepair) backfillTenant(ctx context.Context, bf vector.LayerBackfiller, tenant string) bool {
	rows, err := bf.RowsWithoutLayer(ctx, tenant)
	if err != nil {
		log.Printf("vector: layer repair of tenant %s: %v; search reports degraded until the repair completes", tenant, err)
		return false
	}
	if len(rows) == 0 {
		r.repaired(ctx, tenant)
		return true
	}
	stats, err := backfillVectorLayers(ctx, r.st, bf, tenant, rows, r.staticLayers)
	if err != nil {
		log.Printf("vector: layer repair of tenant %s: %v; search reports degraded until the repair completes", tenant, err)
		return false
	}
	log.Printf("vector: layer repair of tenant %s: %d vector(s) given their manifest's layer, %d deleted with no manifest or layer, %d layerless domain embedding(s) deleted",
		tenant, stats.backfilled, stats.orphans, stats.domains)
	if stats.domains > 0 {
		reembedDomainsAfterRepair(core.ContextWithTenant(ctx, tenant), r.reg, tenant)
	}
	r.repaired(ctx, tenant)
	return true
}

// checkTenant runs one layerless check of a managed backend and records its
// answer in the tenant's mark. It reports whether the check answered.
func (r legacyRepair) checkTenant(ctx context.Context, det vector.LayerlessDetector, tenant string) bool {
	dctx, cancel := context.WithTimeout(ctx, legacyCheckTimeout)
	has, err := det.HasRowsWithoutLayer(dctx, tenant)
	cancel()
	switch {
	case err != nil && ctx.Err() != nil:
		// The registry is shutting down: no answer, and no mark either way.
		return false
	case err != nil:
		r.setMark(ctx, tenant, true)
		log.Printf("vector: WARNING could not check %s for vectors written without a layer in tenant %s: %v; search reports degraded until the check answers or `podium admin reembed` with no flags completes in that tenant", r.vec.ID(), tenant, err)
		return false
	case has:
		r.setMark(ctx, tenant, true)
		r.setRepaired(ctx, tenant, false)
		log.Printf("vector: WARNING %s holds vectors of tenant %s written without a layer, which no search matches; search reports degraded until `podium admin reembed` with no flags completes in that tenant", r.vec.ID(), tenant)
	default:
		r.repaired(ctx, tenant)
	}
	return true
}

// premark marks the tenant before its repair or check, unless the store
// records that its repair completed. A record that cannot be read counts as
// absent.
func (r legacyRepair) premark(ctx context.Context, tenant string) {
	if done, err := r.st.VectorLayerRepaired(ctx, tenant); err == nil && done {
		return
	}
	r.setMark(ctx, tenant, true)
}

// repaired clears the tenant's mark and records that its repair completed.
func (r legacyRepair) repaired(ctx context.Context, tenant string) {
	r.setMark(ctx, tenant, false)
	r.setRepaired(ctx, tenant, true)
}

// setRepaired records or drops the tenant's completed repair, logging a
// failure.
func (r legacyRepair) setRepaired(ctx context.Context, tenant string, done bool) {
	if err := r.st.SetVectorLayerRepaired(ctx, tenant, done); err != nil {
		log.Printf("vector: record the layer repair of tenant %s: %v", tenant, err)
	}
}

// retryUntil runs pass every retry interval until it reports done or ctx
// ends.
func (r legacyRepair) retryUntil(ctx context.Context, pass func() bool) {
	every := r.retry
	if every <= 0 {
		every = defaultVectorLayerCheckSeconds * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if pass() {
				return
			}
		}
	}
}

// spawn runs fn in a goroutine that writers counts, when set.
func (r legacyRepair) spawn(fn func()) {
	if r.writers == nil {
		go fn()
		return
	}
	r.writers.Go("vector layer repair retry", fn)
}

// setMark records the tenant's layerless-vector mark, logging a failure.
func (r legacyRepair) setMark(ctx context.Context, tenant string, marked bool) {
	if err := r.st.SetVectorLayerMark(ctx, tenant, marked); err != nil {
		log.Printf("vector: record the layerless-vector mark of tenant %s: %v", tenant, err)
	}
}

// backfillStats counts what one tenant's backfill did.
type backfillStats struct {
	backfilled, orphans, domains int
}

// backfillVectorLayers gives every layerless row of the tenant the layer of
// the manifest it embeds, deletes one whose manifest no longer exists or
// whose layer is neither configured, registered, nor within its recovery
// window, and deletes every layerless domain embedding, in batches.
//
// Spec: §4.7
func backfillVectorLayers(ctx context.Context, st store.Store, bf vector.LayerBackfiller, tenant string, rows []vector.RowKey, staticLayers []string) (backfillStats, error) {
	var stats backfillStats
	known, err := knownLayers(ctx, st, tenant, staticLayers)
	if err != nil {
		return stats, err
	}
	manifests, err := st.ListManifestsIncludingDeleted(ctx, tenant)
	if err != nil {
		return stats, fmt.Errorf("list manifests: %w", err)
	}
	layerOf := make(map[vector.RowKey]string, len(manifests))
	for _, m := range manifests {
		layerOf[vector.RowKey{ArtifactID: m.ArtifactID, Version: m.Version}] = m.Layer
	}
	var assign []vector.LayerAssignment
	var drop []vector.RowKey
	for _, row := range rows {
		l, ok := layerOf[row]
		switch {
		case row.Version == legacyDomainVersion || core.IsDomainVectorVersion(row.Version):
			stats.domains++
			drop = append(drop, row)
		case !ok || !known[l]:
			stats.orphans++
			drop = append(drop, row)
		default:
			stats.backfilled++
			assign = append(assign, vector.LayerAssignment{Row: row, Layer: l})
		}
	}
	if err := bf.SetLayers(ctx, tenant, assign); err != nil {
		return stats, fmt.Errorf("set layers: %w", err)
	}
	if err := bf.DeleteRows(ctx, tenant, drop); err != nil {
		return stats, fmt.Errorf("delete rows: %w", err)
	}
	return stats, nil
}

// knownLayers returns the tenant's layers that still exist: the configured
// ones, the registered ones, and the unregistered ones within their recovery
// window.
func knownLayers(ctx context.Context, st store.Store, tenant string, staticLayers []string) (map[string]bool, error) {
	known := map[string]bool{}
	for _, id := range staticLayers {
		known[id] = true
	}
	live, err := st.ListLayerConfigs(ctx, tenant)
	if err != nil {
		return nil, fmt.Errorf("list layers: %w", err)
	}
	deleted, err := st.ListDeletedLayerConfigs(ctx, tenant)
	if err != nil {
		return nil, fmt.Errorf("list unregistered layers: %w", err)
	}
	for _, cfg := range append(live, deleted...) {
		known[cfg.ID] = true
	}
	return known, nil
}

// reembedDomainsAfterRepair re-embeds the tenant's DOMAIN.md files after the
// repair deleted its layerless domain embeddings.
func reembedDomainsAfterRepair(ctx context.Context, reg *core.Registry, tenant string) {
	res, err := reg.ReembedDomains(ctx)
	if err != nil {
		log.Printf("vector: re-embed domains of tenant %s after the layer repair: %v", tenant, err)
		return
	}
	log.Printf("vector: re-embedded %d of %d DOMAIN.md file(s) of tenant %s after the layer repair (%d failed)",
		res.Succeeded, res.Total, tenant, len(res.Failed))
}
