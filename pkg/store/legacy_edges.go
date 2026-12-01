package store

import (
	"context"
	"database/sql"
	"strconv"
	"time"
)

// VersionEdge is a §4.7.3 dependency edge that one stored version records:
// Edge.From is the version's artifact and Edge.Layer its layer.
type VersionEdge struct {
	Version string
	Edge    DependencyEdge
}

// LegacyEdgeRebuild is what one RebuildLegacyEdges call changed.
type LegacyEdgeRebuild struct {
	// Deleted counts the edges that named no layer and were deleted.
	Deleted int
	// Recorded counts the edges recorded again from the stored versions.
	Recorded int
}

// legacyEdgeSQL selects, in the enclosing statement over dependencies, an
// edge that names no layer and whose from artifact has no stored version that
// names no layer: the edges an earlier release stored for a version that
// names a layer, which carry no record of that version.
const legacyEdgeSQL = `layer = '' AND NOT EXISTS (
		SELECT 1 FROM manifests m
		WHERE m.tenant_id = dependencies.tenant_id AND m.artifact_id = dependencies.from_artifact AND m.layer = '')`

// rebuildEdgeSQL records one derived edge from the version it names, with
// the version's layer and the version's soft-delete time as the version
// stands in the transaction, unless the version is gone or an edge with the
// same endpoints, kind, and layer is stored. The placeholders are numbered:
// tenant, layer, artifact, version, to, and kind.
func rebuildEdgeSQL(p func(int) string) string {
	return `
		INSERT INTO dependencies (tenant_id, from_artifact, to_artifact, kind, layer, deleted_at)
		SELECT m.tenant_id, m.artifact_id, CAST(` + p(5) + ` AS TEXT), CAST(` + p(6) + ` AS TEXT), m.layer, m.deleted_at
		FROM manifests m
		WHERE m.tenant_id = ` + p(1) + ` AND m.layer = ` + p(2) + ` AND m.artifact_id = ` + p(3) + ` AND m.version = ` + p(4) + `
		AND NOT EXISTS (
			SELECT 1 FROM dependencies d
			WHERE d.tenant_id = m.tenant_id AND d.from_artifact = m.artifact_id
				AND d.to_artifact = ` + p(5) + ` AND d.kind = ` + p(6) + ` AND d.layer = m.layer)`
}

// sqliteMark and pgMark are the numbered placeholders of the two dialects.
func sqliteMark(i int) string { return "?" + strconv.Itoa(i) }
func pgMark(i int) string     { return "$" + strconv.Itoa(i) }

// rebuildLegacyEdgesIn deletes the tenant's legacy edges and, when it
// deleted any, records the derived edges, in tx. It reports whether the
// caller commits: a rebuild that found no legacy edge, which another pass
// replaced in between, records nothing.
//
// Spec: §8.4
func rebuildLegacyEdgesIn(ctx context.Context, tx *sql.Tx, tenantID string, edges []VersionEdge, p func(int) string) (LegacyEdgeRebuild, error) {
	var out LegacyEdgeRebuild
	var err error
	if out.Deleted, err = execCount(ctx, tx, `DELETE FROM dependencies WHERE tenant_id = `+p(1)+` AND `+legacyEdgeSQL, tenantID); err != nil || out.Deleted == 0 {
		return LegacyEdgeRebuild{}, err
	}
	insert := rebuildEdgeSQL(p)
	for _, ve := range edges {
		n, err := execCount(ctx, tx, insert, tenantID, ve.Edge.Layer, ve.Edge.From, ve.Version, ve.Edge.To, ve.Edge.Kind)
		if err != nil {
			return LegacyEdgeRebuild{}, err
		}
		out.Recorded += n
	}
	return out, nil
}

// HasLegacyEdges reports whether the tenant holds a dependency edge that
// RebuildLegacyEdges replaces.
//
// Spec: §8.4
func (s *SQLite) HasLegacyEdges(ctx context.Context, tenantID string) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM dependencies WHERE tenant_id = ? AND `+legacyEdgeSQL+`)`, tenantID).Scan(&found)
	return found, err
}

// RebuildLegacyEdges deletes the tenant's dependency edges that name no
// layer, apart from those of an artifact that has a stored version naming no
// layer, and records edges, in one transaction. A tenant whose legacy edges
// are gone by then is left unchanged.
//
// Spec: §8.4
func (s *SQLite) RebuildLegacyEdges(ctx context.Context, tenantID string, edges []VersionEdge) (LegacyEdgeRebuild, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return LegacyEdgeRebuild{}, err
	}
	defer func() { _ = tx.Rollback() }()
	out, err := rebuildLegacyEdgesIn(ctx, tx, tenantID, edges, sqliteMark)
	if err != nil || out.Deleted == 0 {
		return LegacyEdgeRebuild{}, err
	}
	return out, tx.Commit()
}

// HasLegacyEdges is SQLite's HasLegacyEdges in the tenant's schema.
//
// Spec: §8.4
func (p *Postgres) HasLegacyEdges(ctx context.Context, tenantID string) (bool, error) {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return false, err
	}
	defer release()
	var found bool
	err = conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM dependencies WHERE tenant_id = $1 AND `+legacyEdgeSQL+`)`, tenantID).Scan(&found)
	return found, err
}

// RebuildLegacyEdges is SQLite's RebuildLegacyEdges in the tenant's schema.
//
// Spec: §8.4
func (p *Postgres) RebuildLegacyEdges(ctx context.Context, tenantID string, edges []VersionEdge) (LegacyEdgeRebuild, error) {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return LegacyEdgeRebuild{}, err
	}
	defer release()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return LegacyEdgeRebuild{}, err
	}
	defer func() { _ = tx.Rollback() }()
	out, err := rebuildLegacyEdgesIn(ctx, tx, tenantID, edges, pgMark)
	if err != nil || out.Deleted == 0 {
		return LegacyEdgeRebuild{}, err
	}
	return out, tx.Commit()
}

// HasLegacyEdges is SQLite's HasLegacyEdges under the store lock.
//
// Spec: §8.4
func (s *Memory) HasLegacyEdges(_ context.Context, tenantID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.deps[tenantID] {
		if s.isLegacyEdgeLocked(tenantID, e.edge) {
			return true, nil
		}
	}
	return false, nil
}

// RebuildLegacyEdges is SQLite's RebuildLegacyEdges under the store lock.
//
// Spec: §8.4
func (s *Memory) RebuildLegacyEdges(_ context.Context, tenantID string, edges []VersionEdge) (LegacyEdgeRebuild, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out LegacyEdgeRebuild
	kept := s.deps[tenantID][:0]
	for _, e := range s.deps[tenantID] {
		if s.isLegacyEdgeLocked(tenantID, e.edge) {
			out.Deleted++
			continue
		}
		kept = append(kept, e)
	}
	s.deps[tenantID] = kept
	if out.Deleted == 0 {
		return out, nil
	}
	for _, ve := range edges {
		rec, ok := s.manifests[mkey(tenantID, ve.Edge.From, ve.Version)]
		if !ok || rec.Layer != ve.Edge.Layer || s.hasEdgeLocked(tenantID, ve.Edge) {
			continue
		}
		var stamp *time.Time
		if rec.DeletedAt != nil {
			t := *rec.DeletedAt
			stamp = &t
		}
		s.deps[tenantID] = append(s.deps[tenantID], storedEdge{edge: ve.Edge, deletedAt: stamp})
		out.Recorded++
	}
	return out, nil
}

// isLegacyEdgeLocked is the Memory form of legacyEdgeSQL. The caller holds
// s.mu.
func (s *Memory) isLegacyEdgeLocked(tenantID string, e DependencyEdge) bool {
	if e.Layer != "" {
		return false
	}
	for _, rec := range s.manifests {
		if rec.TenantID == tenantID && rec.ArtifactID == e.From && rec.Layer == "" {
			return false
		}
	}
	return true
}

// hasEdgeLocked reports whether an edge with e's endpoints, kind, and layer
// is stored. The caller holds s.mu.
func (s *Memory) hasEdgeLocked(tenantID string, e DependencyEdge) bool {
	for _, d := range s.deps[tenantID] {
		if d.edge == e {
			return true
		}
	}
	return false
}
