package store

import (
	"context"
	"fmt"
	"strings"
)

// DeleteArtifactRowsOfLayers hard-deletes every manifest row of artifactID
// that one of layerIDs contributed, served or soft-deleted, then the
// attestation links of every version the store no longer holds and every
// bundle no version links. It is the §4.6 deletion an admin-defined layer's
// ingest cycle makes when it takes an ID from user-defined layers.
//
// Spec: §4.6 (Collisions), §4.7.11 (Attestation storage)
func (s *Memory) DeleteArtifactRowsOfLayers(_ context.Context, tenantID, artifactID string, layerIDs []string) error {
	if len(layerIDs) == 0 {
		return nil
	}
	layers := make(map[string]bool, len(layerIDs))
	for _, id := range layerIDs {
		layers[id] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, rec := range s.manifests {
		if rec.TenantID == tenantID && rec.ArtifactID == artifactID && layers[rec.Layer] {
			delete(s.manifests, key)
		}
	}
	s.sweepAttestationsLocked()
	return nil
}

// DeleteArtifactRowsOfLayers is the SQLite form of the §4.6 deletion: the
// rows and the attestation sweep commit in one transaction, so no link of a
// deleted version survives to attach to the version the caller stores next.
//
// Spec: §4.6 (Collisions), §4.7.11 (Attestation storage)
func (s *SQLite) DeleteArtifactRowsOfLayers(ctx context.Context, tenantID, artifactID string, layerIDs []string) error {
	if len(layerIDs) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	args := []any{tenantID, artifactID}
	marks := make([]string, len(layerIDs))
	for i, id := range layerIDs {
		args = append(args, id)
		marks[i] = "?"
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM manifests
		WHERE tenant_id = ? AND artifact_id = ? AND layer IN (`+strings.Join(marks, ", ")+`)`, args...); err != nil {
		return fmt.Errorf("store: delete rows of %s: %w", artifactID, err)
	}
	if err := sweepAttestations(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteArtifactRowsOfLayers is the Postgres form of the §4.6 deletion, run
// in the tenant's schema, with the rows and the attestation sweep in one
// transaction.
//
// Spec: §4.6 (Collisions), §4.7.11 (Attestation storage)
func (p *Postgres) DeleteArtifactRowsOfLayers(ctx context.Context, tenantID, artifactID string, layerIDs []string) error {
	if len(layerIDs) == 0 {
		return nil
	}
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return err
	}
	defer release()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	args := []any{tenantID, artifactID}
	marks := make([]string, len(layerIDs))
	for i, id := range layerIDs {
		args = append(args, id)
		marks[i] = fmt.Sprintf("$%d", len(args))
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM manifests
		WHERE tenant_id = $1 AND artifact_id = $2 AND layer IN (`+strings.Join(marks, ", ")+`)`, args...); err != nil {
		return fmt.Errorf("store: delete rows of %s: %w", artifactID, err)
	}
	if err := pgSweepAttestations(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}
