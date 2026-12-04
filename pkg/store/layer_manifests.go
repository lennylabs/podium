package store

import (
	"context"
	"strings"

	"github.com/lib/pq"
)

// The reads of this file address manifest rows by layer, which the per-layer
// keys place after the tenant (§13.4 Key migrations), so each reads the key
// ranges of the layers it names and no row of another layer.

// ListLayerManifests returns the rows layerID contributed to tenantID.
//
// Spec: §13.4 (Key migrations)
func (s *Memory) ListLayerManifests(_ context.Context, tenantID, layerID string, includeDeleted bool) ([]ManifestRecord, error) {
	return s.selectManifests(tenantID, includeDeleted, func(rec ManifestRecord) bool { return rec.Layer == layerID }), nil
}

// ListManifestsInLayers returns the live rows of the named layers, of
// artifactID only when it is not empty.
//
// Spec: §13.4 (Key migrations)
func (s *Memory) ListManifestsInLayers(_ context.Context, tenantID string, layerIDs []string, artifactID string) ([]ManifestRecord, error) {
	named := make(map[string]bool, len(layerIDs))
	for _, id := range layerIDs {
		named[id] = true
	}
	return s.selectManifests(tenantID, false, func(rec ManifestRecord) bool {
		return named[rec.Layer] && (artifactID == "" || rec.ArtifactID == artifactID)
	}), nil
}

// ListLayerManifests returns the rows layerID contributed to tenantID.
//
// Spec: §13.4 (Key migrations)
func (s *SQLite) ListLayerManifests(ctx context.Context, tenantID, layerID string, includeDeleted bool) ([]ManifestRecord, error) {
	return s.selectManifests(ctx, tenantID, includeDeleted, "AND layer = ?", layerID)
}

// ListManifestsInLayers returns the live rows of the named layers, of
// artifactID only when it is not empty.
//
// Spec: §13.4 (Key migrations)
func (s *SQLite) ListManifestsInLayers(ctx context.Context, tenantID string, layerIDs []string, artifactID string) ([]ManifestRecord, error) {
	if len(layerIDs) == 0 {
		return []ManifestRecord{}, nil
	}
	marks := make([]string, len(layerIDs))
	args := make([]any, 0, len(layerIDs)+1)
	for i, id := range layerIDs {
		marks[i] = "?"
		args = append(args, id)
	}
	where := "AND layer IN (" + strings.Join(marks, ", ") + ")"
	if artifactID != "" {
		where += " AND artifact_id = ?"
		args = append(args, artifactID)
	}
	return s.selectManifests(ctx, tenantID, false, where, args...)
}

// ListLayerManifests returns the rows layerID contributed to tenantID.
//
// Spec: §13.4 (Key migrations)
func (p *Postgres) ListLayerManifests(ctx context.Context, tenantID, layerID string, includeDeleted bool) ([]ManifestRecord, error) {
	return p.selectManifests(ctx, tenantID, includeDeleted, "AND layer = $2", layerID)
}

// ListManifestsInLayers returns the live rows of the named layers, of
// artifactID only when it is not empty.
//
// Spec: §13.4 (Key migrations)
func (p *Postgres) ListManifestsInLayers(ctx context.Context, tenantID string, layerIDs []string, artifactID string) ([]ManifestRecord, error) {
	if len(layerIDs) == 0 {
		return []ManifestRecord{}, nil
	}
	if artifactID == "" {
		return p.selectManifests(ctx, tenantID, false, "AND layer = ANY($2)", pq.Array(layerIDs))
	}
	return p.selectManifests(ctx, tenantID, false, "AND layer = ANY($2) AND artifact_id = $3", pq.Array(layerIDs), artifactID)
}
