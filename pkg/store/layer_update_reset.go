package store

import (
	"context"
	"database/sql"
)

// LayerWriteConditions are the conditions of a conditional write of a live
// layer row.
type LayerWriteConditions struct {
	// Trust, when not nil, makes the write apply only while the row stores
	// *Trust as its trust requirements, compared in their stored form.
	Trust *[]TrustRequirement
	// Visibility, when not nil, makes the write apply only while the row's
	// visibility members equal it. Nil keeps the held visibility members.
	Visibility *VisibilityState
}

// assignments returns the update arm of a write under cond: one that carries
// the visibility members when the write is conditional on them, and one
// that keeps the held members otherwise.
func (cond LayerWriteConditions) assignments() string {
	if cond.Visibility != nil {
		return layerLiveWriteAssignments
	}
	return layerKeepVisibilityAssignments
}

// PutLayerConfigWithReset writes cfg over the live row under cond and, in the
// same step under the store lock, applies the mark reset.
//
// Spec: §4.7.11 (Mark reset), §7.3.1
func (s *Memory) PutLayerConfigWithReset(_ context.Context, cfg LayerConfig, toCommit string, cond LayerWriteConditions) (AttestationRecord, error) {
	cfg, err := storedLayerForm(cfg)
	if err != nil {
		return AttestationRecord{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, held, err := s.conditionalLayerLocked(cfg, cond)
	if err != nil {
		return AttestationRecord{}, err
	}
	prior := copyAttestationRecord(held.AttestationRecord)
	s.putLiveLayerLocked(cfg)
	key := layerKey(cfg.TenantID, cfg.ID)
	row := s.layers[key]
	row.Mark, row.Commit = nil, toCommit
	s.layers[key] = row
	return prior, nil
}

// PutLayerConfigWithReset writes cfg over the live row under cond and applies
// the mark reset in the same transaction, which takes the write lock before
// it reads the conditions and the record.
//
// Spec: §4.7.11 (Mark reset), §7.3.1
func (s *SQLite) PutLayerConfigWithReset(ctx context.Context, cfg LayerConfig, toCommit string, cond LayerWriteConditions) (AttestationRecord, error) {
	var prior AttestationRecord
	err := s.writeLiveLayer(ctx, cfg, cond.assignments(), func(tx *sql.Tx) error {
		if err := sqliteWriteConditions(ctx, tx, cfg, cond); err != nil {
			return err
		}
		// The layer write that follows leaves the attestation columns as
		// stored, so the reset written here is what the transaction commits.
		var err error
		prior, err = sqliteResetRecord(ctx, tx, cfg.TenantID, cfg.ID, toCommit)
		return err
	})
	if err != nil {
		return AttestationRecord{}, err
	}
	return prior, nil
}

// sqliteResetRecord reads the attestation record of the row the transaction
// holds, then clears its mark and sets its recorded commit to toCommit.
func sqliteResetRecord(ctx context.Context, tx *sql.Tx, tenantID, layerID, toCommit string) (AttestationRecord, error) {
	var mark, checked sql.NullString
	var prior AttestationRecord
	var details string
	if err := tx.QueryRowContext(ctx, `SELECT `+recordColumns+` FROM layer_configs WHERE tenant_id = ? AND id = ?`,
		tenantID, layerID).Scan(&mark, &prior.Commit, &prior.Status, &details, &prior.Dropped, &checked); err != nil {
		return AttestationRecord{}, err
	}
	var err error
	if prior.Details, err = parseAttestationDetails(details); err != nil {
		return AttestationRecord{}, err
	}
	prior.Mark, prior.CheckedAt = parseNullTimeText(mark), parseNullTimeText(checked)
	if _, err := tx.ExecContext(ctx, `UPDATE layer_configs SET attestation_mark = NULL, attested_commit = ?
		WHERE tenant_id = ? AND id = ?`, toCommit, tenantID, layerID); err != nil {
		return AttestationRecord{}, err
	}
	return prior, nil
}

// PutLayerConfigWithReset writes cfg over the live row under cond and applies
// the mark reset in the same transaction, with the row locked.
//
// Spec: §4.7.11 (Mark reset), §7.3.1
func (p *Postgres) PutLayerConfigWithReset(ctx context.Context, cfg LayerConfig, toCommit string, cond LayerWriteConditions) (AttestationRecord, error) {
	var prior AttestationRecord
	err := p.writeLiveLayer(ctx, cfg, cond.assignments(), func(tx *sql.Tx) error {
		if err := pgWriteConditions(ctx, tx, cfg, cond); err != nil {
			return err
		}
		// The layer write that follows leaves the attestation columns as
		// stored, so the reset written here is what the transaction commits.
		var err error
		prior, err = pgResetRecord(ctx, tx, cfg.TenantID, cfg.ID, toCommit)
		return err
	})
	if err != nil {
		return AttestationRecord{}, err
	}
	return prior, nil
}

// pgResetRecord reads the attestation record of the row the transaction
// locked, then clears its mark and sets its recorded commit to toCommit.
func pgResetRecord(ctx context.Context, tx *sql.Tx, tenantID, layerID, toCommit string) (AttestationRecord, error) {
	var mark, checked sql.NullTime
	var prior AttestationRecord
	var details string
	if err := tx.QueryRowContext(ctx, `SELECT `+recordColumns+` FROM layer_configs WHERE tenant_id = $1 AND id = $2`,
		tenantID, layerID).Scan(&mark, &prior.Commit, &prior.Status, &details, &prior.Dropped, &checked); err != nil {
		return AttestationRecord{}, err
	}
	var err error
	if prior.Details, err = parseAttestationDetails(details); err != nil {
		return AttestationRecord{}, err
	}
	prior.Mark, prior.CheckedAt = ptrFromNullTime(mark), ptrFromNullTime(checked)
	if _, err := tx.ExecContext(ctx, `UPDATE layer_configs SET attestation_mark = NULL, attested_commit = $3
		WHERE tenant_id = $1 AND id = $2`, tenantID, layerID, toCommit); err != nil {
		return AttestationRecord{}, err
	}
	return prior, nil
}
