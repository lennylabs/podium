package store

import (
	"context"
	"time"
)

// storedEdge is a dependency edge with its §8.4 tombstone.
type storedEdge struct {
	edge      DependencyEdge
	deletedAt *time.Time
}

// tombstoneLayerRowsLocked stamps every live row the layer contributed with
// at: its manifest rows, its DOMAIN.md records, and its dependency edges. The
// caller holds s.mu.
//
// Spec: §8.4
func (s *Memory) tombstoneLayerRowsLocked(tenantID, layerID string, at time.Time) {
	for key, rec := range s.manifests {
		if rec.TenantID == tenantID && rec.Layer == layerID && rec.DeletedAt == nil {
			stamp := at
			rec.DeletedAt = &stamp
			s.manifests[key] = rec
		}
	}
	for key, d := range s.domains {
		if key.tenantID == tenantID && key.layer == layerID && d.deletedAt == nil {
			stamp := at
			d.deletedAt = &stamp
			s.domains[key] = d
		}
	}
	for i, e := range s.deps[tenantID] {
		if e.edge.Layer == layerID && e.deletedAt == nil {
			stamp := at
			s.deps[tenantID][i].deletedAt = &stamp
		}
	}
}

// restoreLayerRowsLocked clears the tombstone at on the layer's rows: the
// rows its unregister stamped. A row a removal stamped earlier keeps its own.
// The caller holds s.mu.
//
// Spec: §7.3.1 (Removed artifacts), §8.4
func (s *Memory) restoreLayerRowsLocked(tenantID, layerID string, at time.Time) {
	for key, rec := range s.manifests {
		if rec.TenantID == tenantID && rec.Layer == layerID && rec.DeletedAt != nil && rec.DeletedAt.Equal(at) {
			rec.DeletedAt = nil
			s.manifests[key] = rec
		}
	}
	for key, d := range s.domains {
		if key.tenantID == tenantID && key.layer == layerID && d.deletedAt != nil && d.deletedAt.Equal(at) {
			d.deletedAt = nil
			s.domains[key] = d
		}
	}
	for i, e := range s.deps[tenantID] {
		if e.edge.Layer == layerID && e.deletedAt != nil && e.deletedAt.Equal(at) {
			s.deps[tenantID][i].deletedAt = nil
		}
	}
}

// purgeLayerRowsLocked deletes every row a purged layer contributed, a live
// one included, so no later holder of the ID is served it. The caller holds
// s.mu.
//
// Spec: §8.4
func (s *Memory) purgeLayerRowsLocked(tenantID, layerID string) {
	for key, rec := range s.manifests {
		if rec.TenantID == tenantID && rec.Layer == layerID {
			delete(s.manifests, key)
		}
	}
	for key := range s.domains {
		if key.tenantID == tenantID && key.layer == layerID {
			delete(s.domains, key)
		}
	}
	kept := s.deps[tenantID][:0]
	for _, e := range s.deps[tenantID] {
		if e.edge.Layer != layerID {
			kept = append(kept, e)
		}
	}
	s.deps[tenantID] = kept
}

// purgeExpiredRowsLocked deletes every row tombstoned before before, which
// ends the window of a row tombstoned in a live layer on its own clock. The
// caller holds s.mu.
//
// Spec: §7.3.1 (Removed artifacts), §8.4
func (s *Memory) purgeExpiredRowsLocked(before time.Time) {
	for key, rec := range s.manifests {
		if rec.DeletedAt != nil && rec.DeletedAt.Before(before) {
			delete(s.manifests, key)
		}
	}
	for key, d := range s.domains {
		if d.deletedAt != nil && d.deletedAt.Before(before) {
			delete(s.domains, key)
		}
	}
	for tenant, edges := range s.deps {
		kept := edges[:0]
		for _, e := range edges {
			if e.deletedAt == nil || !e.deletedAt.Before(before) {
				kept = append(kept, e)
			}
		}
		s.deps[tenant] = kept
	}
}

// TombstoneUnservedRows tombstones the live rows of rows, across every
// tenant, that a layer the store holds soft-deleted contributed, with that
// layer's unregister time, and those of a layer the store does not hold,
// with at.
//
// Spec: §8.4
func (s *Memory) TombstoneUnservedRows(_ context.Context, rows UnservedRows, at time.Time) (UnservedCount, error) {
	if _, err := unservedTable(rows); err != nil {
		return UnservedCount{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	at = at.UTC()
	if rows == UnservedDomainRows {
		return s.tombstoneUnservedDomainsLocked(at), nil
	}
	if rows == UnservedDependencyRows {
		return s.tombstoneUnservedEdgesLocked(at), nil
	}
	var out UnservedCount
	for key, rec := range s.manifests {
		if rec.DeletedAt != nil {
			continue
		}
		if rec.DeletedAt = s.unservedStamp(rec.TenantID, rec.Layer, at, &out); rec.DeletedAt == nil {
			continue
		}
		s.manifests[key] = rec
	}
	return out, nil
}

// tombstoneUnservedDomainsLocked is TombstoneUnservedRows for the DOMAIN.md
// records. The caller holds s.mu.
//
// Spec: §8.4
func (s *Memory) tombstoneUnservedDomainsLocked(at time.Time) UnservedCount {
	var out UnservedCount
	for key, d := range s.domains {
		if d.deletedAt != nil {
			continue
		}
		if d.deletedAt = s.unservedStamp(key.tenantID, key.layer, at, &out); d.deletedAt == nil {
			continue
		}
		s.domains[key] = d
	}
	return out
}

// unservedStamp returns the tombstone the pass gives a live row of layerID:
// the layer's unregister time when the store holds the layer soft-deleted,
// at when it does not hold the layer, and nil when the row stays served. The
// caller holds s.mu.
//
// Spec: §8.4
func (s *Memory) unservedStamp(tenantID, layerID string, at time.Time, out *UnservedCount) *time.Time {
	cfg, ok := s.layers[layerKey(tenantID, layerID)]
	switch {
	case !ok && layerID != "":
		out.WithoutLayer++
		stamp := at
		return &stamp
	case ok && cfg.DeletedAt != nil:
		out.OnUnregisteredLayer++
		stamp := *cfg.DeletedAt
		return &stamp
	}
	return nil
}

// tombstoneUnservedEdgesLocked is the pass over the dependency edges: it
// tombstones the live edges of unregistered and absent layers. The caller
// holds s.mu.
//
// Spec: §8.4
func (s *Memory) tombstoneUnservedEdgesLocked(at time.Time) UnservedCount {
	var out UnservedCount
	for tenant, edges := range s.deps {
		for i, e := range edges {
			if e.deletedAt == nil {
				s.deps[tenant][i].deletedAt = s.unservedStamp(tenant, e.edge.Layer, at, &out)
			}
		}
	}
	return out
}
