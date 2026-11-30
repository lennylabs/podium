package serverboot

import (
	"context"
	"fmt"
	"log"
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

// layerIDs returns the identifiers of layers.
func layerIDs(layers []layer.Layer) []string {
	out := make([]string, len(layers))
	for i, l := range layers {
		out[i] = l.ID
	}
	return out
}

// repairLegacyVectors runs the §4.7 startup repair of the vectors that record
// no layer. It prepares the backend's schema when the backend needs it. On a
// backend that can enumerate such rows (LayerBackfiller) it backfills each
// tenant's rows from the manifests and, when it deleted a tenant's domain
// embeddings, re-embeds that tenant's DOMAIN.md files in the background. On
// a backend that can only detect them (LayerlessDetector) it logs a warning
// and marks the tenant so its searches report degraded until a full
// re-embed. staticLayers are the layers the registry configuration declares.
// Failures are logged; the registry keeps serving.
//
// Spec: §4.7
func repairLegacyVectors(ctx context.Context, st store.Store, vec vector.Provider, reg *core.Registry, staticLayers []string) {
	if p, ok := vec.(vector.Preparer); ok {
		pctx, cancel := context.WithTimeout(ctx, legacyCheckTimeout)
		if err := p.Prepare(pctx); err != nil {
			log.Printf("vector: prepare %s: %v", vec.ID(), err)
		}
		cancel()
	}
	bf, canBackfill := vec.(vector.LayerBackfiller)
	det, canDetect := vec.(vector.LayerlessDetector)
	if !canBackfill && !canDetect {
		return
	}
	tenants, err := st.ListTenants(ctx)
	if err != nil {
		log.Printf("vector: layer repair: list tenants: %v", err)
		return
	}
	for _, t := range tenants {
		if canBackfill {
			stats, err := backfillVectorLayers(ctx, st, bf, vec, t.ID, staticLayers)
			if err != nil {
				log.Printf("vector: layer repair of tenant %s: %v", t.ID, err)
				continue
			}
			if stats.any() {
				log.Printf("vector: layer repair of tenant %s: %d vector(s) given their manifest's layer, %d deleted with no manifest or layer, %d layerless domain embedding(s) deleted",
					t.ID, stats.backfilled, stats.orphans, stats.domains)
			}
			if stats.domains > 0 {
				go reembedDomainsAfterRepair(core.ContextWithTenant(ctx, t.ID), reg, t.ID)
			}
			continue
		}
		dctx, cancel := context.WithTimeout(ctx, legacyCheckTimeout)
		has, err := det.HasRowsWithoutLayer(dctx, t.ID)
		cancel()
		switch {
		case err != nil:
			log.Printf("vector: could not check %s for vectors written without a layer in tenant %s: %v; run `podium admin reembed` with no flags in that tenant if it holds vectors from an earlier release", vec.ID(), t.ID, err)
		case has:
			reg.MarkLegacyVectors(t.ID)
			log.Printf("vector: WARNING %s holds vectors of tenant %s written without a layer, which no search matches; search reports degraded until `podium admin reembed` with no flags completes in that tenant", vec.ID(), t.ID)
		}
	}
}

// backfillStats counts what one tenant's backfill did.
type backfillStats struct {
	backfilled, orphans, domains int
}

func (s backfillStats) any() bool { return s.backfilled+s.orphans+s.domains > 0 }

// backfillVectorLayers gives every layerless vector of the tenant the layer
// of the manifest it embeds, deletes one whose manifest no longer exists or
// whose layer is neither configured, registered, nor within its recovery
// window, and deletes every layerless domain embedding.
//
// Spec: §4.7
func backfillVectorLayers(ctx context.Context, st store.Store, bf vector.LayerBackfiller, vec vector.Provider, tenant string, staticLayers []string) (backfillStats, error) {
	var stats backfillStats
	rows, err := bf.RowsWithoutLayer(ctx, tenant)
	if err != nil || len(rows) == 0 {
		return stats, err
	}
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
	for _, row := range rows {
		l, ok := layerOf[row]
		switch {
		case row.Version == legacyDomainVersion || core.IsDomainVectorVersion(row.Version):
			stats.domains++
		case !ok || !known[l]:
			stats.orphans++
		default:
			if err := bf.SetLayer(ctx, tenant, row, l); err != nil {
				return stats, fmt.Errorf("set layer of %s@%s: %w", row.ArtifactID, row.Version, err)
			}
			stats.backfilled++
			continue
		}
		if err := vec.Delete(ctx, tenant, "", row.ArtifactID, row.Version); err != nil {
			return stats, fmt.Errorf("delete %s@%s: %w", row.ArtifactID, row.Version, err)
		}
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
