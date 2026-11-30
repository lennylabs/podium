package store

import (
	"context"
	"fmt"
	"sort"
)

// takenVersions returns the versions of taken in ascending order.
func takenVersions(taken []TakenRow) []string {
	out := make([]string, 0, len(taken))
	for _, r := range taken {
		out = append(out, r.Version)
	}
	sort.Strings(out)
	return out
}

// TakeArtifact is the Memory form of the §4.6 takeover: under the store lock
// it deletes the rows of artifactID that a user-defined layer holds with
// everything kept under them, and places put, and it changes nothing when the
// put is refused.
//
// Spec: §4.6 (Collisions)
func (s *Memory) TakeArtifact(_ context.Context, tenantID, artifactID string, put *ManifestRecord, pending *VectorPending) ([]TakenRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var taken []TakenRow
	for _, rec := range s.manifests {
		if rec.TenantID == tenantID && rec.ArtifactID == artifactID && s.userDefinedLocked(tenantID, rec.Layer) {
			taken = append(taken, TakenRow{Layer: rec.Layer, Version: rec.Version})
		}
	}
	if put != nil {
		// Refuse the put before anything is deleted, on the rows that stay
		// once the taken ones are gone, so a refusal changes nothing.
		key := mkey(put.TenantID, put.ArtifactID, put.Version)
		if existing, ok := s.manifests[key]; ok && !s.userDefinedLocked(tenantID, existing.Layer) {
			if err := classifyExistingManifest(*put, existing.ContentHash, existing.Layer, existing.DeletedAt != nil); err != nil {
				return nil, err
			}
		}
	}
	s.deleteTakenLocked(tenantID, artifactID, taken)
	if put != nil {
		if err := s.placeManifestLocked(*put, pending); err != nil {
			return nil, err
		}
	}
	return taken, nil
}

// userDefinedLocked reports whether the stored record of layerID, live or
// soft-deleted, is user-defined.
func (s *Memory) userDefinedLocked(tenantID, layerID string) bool {
	cfg, ok := s.layers[tenantID+"/"+layerID]
	return ok && cfg.UserDefined
}

// deleteTakenLocked deletes the taken rows of artifactID and what the store
// keeps under them: their outbox entries, the overlap records that name them
// as a peer, the overlap records and computation of the ID, the dependency
// edges of the ID, and the attestation links no stored version holds.
func (s *Memory) deleteTakenLocked(tenantID, artifactID string, taken []TakenRow) {
	if len(taken) == 0 {
		return
	}
	for _, r := range taken {
		key := mkey(tenantID, artifactID, r.Version)
		delete(s.manifests, key)
		delete(s.vectorPending, key)
		for k, rec := range s.overlaps[tenantID] {
			if rec.Peer == artifactID && rec.PeerVersion == r.Version {
				delete(s.overlaps[tenantID], k)
			}
		}
	}
	s.deleteOwnedLocked(tenantID, artifactID)
	delete(s.overlapRuns[tenantID], artifactID)
	kept := s.deps[tenantID][:0]
	for _, e := range s.deps[tenantID] {
		if e.From != artifactID {
			kept = append(kept, e)
		}
	}
	s.deps[tenantID] = kept
	s.sweepAttestationsLocked()
}

// TakeArtifact is the SQLite form of the §4.6 takeover, in one transaction.
//
// Spec: §4.6 (Collisions)
func (s *SQLite) TakeArtifact(ctx context.Context, tenantID, artifactID string, put *ManifestRecord, pending *VectorPending) ([]TakenRow, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	taken, err := takeRows(ctx, tx, sqliteTakeSQL, tenantID, artifactID)
	if err != nil {
		return nil, err
	}
	if put != nil {
		if err := sqlitePlaceManifest(ctx, tx, *put, pending); err != nil {
			return nil, err
		}
	}
	return taken, tx.Commit()
}

// TakeArtifact is the Postgres form of the §4.6 takeover, in one transaction
// in the tenant's schema; the outbox entries live in the public schema.
//
// Spec: §4.6 (Collisions)
func (p *Postgres) TakeArtifact(ctx context.Context, tenantID, artifactID string, put *ManifestRecord, pending *VectorPending) ([]TakenRow, error) {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer release()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	taken, err := takeRows(ctx, tx, postgresTakeSQL, tenantID, artifactID)
	if err != nil {
		return nil, err
	}
	if put != nil {
		if err := postgresPlaceManifest(ctx, tx, *put, pending); err != nil {
			return nil, err
		}
	}
	return taken, tx.Commit()
}

// takeSQL holds the statements of the §4.6 takeover in one SQL dialect. Each
// statement takes the tenant and the artifact ID first; the per-version
// statements take the version third.
type takeSQL struct {
	selectTaken, deleteTaken, deleteEdges, deleteOwnedOverlaps, deleteComputation string
	deleteOutbox, deletePeerOverlaps                                              string
	sweep                                                                         func(context.Context, sqlExec) error
}

var sqliteTakeSQL = takeSQL{
	selectTaken: `SELECT layer, version FROM manifests WHERE tenant_id = ? AND artifact_id = ?
		AND layer IN (SELECT id FROM layer_configs WHERE tenant_id = ? AND user_defined = 1)`,
	deleteTaken: `DELETE FROM manifests WHERE tenant_id = ? AND artifact_id = ?
		AND layer IN (SELECT id FROM layer_configs WHERE tenant_id = ? AND user_defined = 1)`,
	deleteEdges:         `DELETE FROM dependencies WHERE tenant_id = ? AND from_artifact = ?`,
	deleteOwnedOverlaps: `DELETE FROM semantic_overlap_records WHERE tenant_id = ? AND owner_id = ?`,
	deleteComputation:   `DELETE FROM semantic_overlap_computations WHERE tenant_id = ? AND artifact_id = ?`,
	deleteOutbox:        `DELETE FROM vector_pending WHERE tenant_id = ? AND artifact_id = ? AND version = ?`,
	deletePeerOverlaps:  `DELETE FROM semantic_overlap_records WHERE tenant_id = ? AND peer_id = ? AND peer_version = ?`,
	sweep:               sweepAttestations,
}

var postgresTakeSQL = takeSQL{
	selectTaken: `SELECT layer, version FROM manifests WHERE tenant_id = $1 AND artifact_id = $2
		AND layer IN (SELECT id FROM layer_configs WHERE tenant_id = $3 AND user_defined)`,
	deleteTaken: `DELETE FROM manifests WHERE tenant_id = $1 AND artifact_id = $2
		AND layer IN (SELECT id FROM layer_configs WHERE tenant_id = $3 AND user_defined)`,
	deleteEdges:         `DELETE FROM dependencies WHERE tenant_id = $1 AND from_artifact = $2`,
	deleteOwnedOverlaps: `DELETE FROM semantic_overlap_records WHERE tenant_id = $1 AND owner_id = $2`,
	deleteComputation:   `DELETE FROM semantic_overlap_computations WHERE tenant_id = $1 AND artifact_id = $2`,
	deleteOutbox:        `DELETE FROM public.vector_pending WHERE tenant_id = $1 AND artifact_id = $2 AND version = $3`,
	deletePeerOverlaps:  `DELETE FROM semantic_overlap_records WHERE tenant_id = $1 AND peer_id = $2 AND peer_version = $3`,
	sweep:               pgSweepAttestations,
}

// takeRows deletes, in tx, the rows of artifactID that a user-defined layer
// holds and what the store keeps under them, and returns the deleted rows.
// The user-defined layers are read from the stored layer records in the same
// statement, so a row a racing cycle of such a layer committed is taken too.
func takeRows(ctx context.Context, tx sqlExec, q takeSQL, tenantID, artifactID string) ([]TakenRow, error) {
	rows, err := tx.QueryContext(ctx, q.selectTaken, tenantID, artifactID, tenantID)
	if err != nil {
		return nil, fmt.Errorf("store: read the rows of %s to take: %w", artifactID, err)
	}
	var taken []TakenRow
	for rows.Next() {
		var r TakenRow
		if err := rows.Scan(&r.Layer, &r.Version); err != nil {
			_ = rows.Close()
			return nil, err
		}
		taken = append(taken, r)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(taken) == 0 {
		return nil, nil
	}
	if _, err := tx.ExecContext(ctx, q.deleteTaken, tenantID, artifactID, tenantID); err != nil {
		return nil, fmt.Errorf("store: delete the rows of %s: %w", artifactID, err)
	}
	for _, stmt := range []string{q.deleteEdges, q.deleteOwnedOverlaps, q.deleteComputation} {
		if _, err := tx.ExecContext(ctx, stmt, tenantID, artifactID); err != nil {
			return nil, fmt.Errorf("store: delete what %s keeps: %w", artifactID, err)
		}
	}
	for _, v := range takenVersions(taken) {
		for _, stmt := range []string{q.deleteOutbox, q.deletePeerOverlaps} {
			if _, err := tx.ExecContext(ctx, stmt, tenantID, artifactID, v); err != nil {
				return nil, fmt.Errorf("store: delete what %s@%s keeps: %w", artifactID, v, err)
			}
		}
	}
	if err := q.sweep(ctx, tx); err != nil {
		return nil, err
	}
	return taken, nil
}
