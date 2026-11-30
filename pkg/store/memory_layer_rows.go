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
	if rows == UnservedDomainRows {
		return s.tombstoneUnservedDomainsLocked(at.UTC()), nil
	}
	var out UnservedCount
	at = at.UTC()
	for key, rec := range s.manifests {
		if rec.DeletedAt != nil {
			continue
		}
		cfg, ok := s.layers[layerKey(rec.TenantID, rec.Layer)]
		switch {
		case !ok && rec.Layer != "":
			stamp := at
			rec.DeletedAt = &stamp
			out.WithoutLayer++
		case ok && cfg.DeletedAt != nil:
			stamp := *cfg.DeletedAt
			rec.DeletedAt = &stamp
			out.OnUnregisteredLayer++
		default:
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
		cfg, ok := s.layers[layerKey(key.tenantID, key.layer)]
		switch {
		case !ok && key.layer != "":
			stamp := at
			d.deletedAt = &stamp
			out.WithoutLayer++
		case ok && cfg.DeletedAt != nil:
			stamp := *cfg.DeletedAt
			d.deletedAt = &stamp
			out.OnUnregisteredLayer++
		default:
			continue
		}
		s.domains[key] = d
	}
	return out
}
