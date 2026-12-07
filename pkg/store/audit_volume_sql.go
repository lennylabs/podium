package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// AddAuditVolume adds each day's events to the tenant's audit_volume_daily
// rows in one transaction, inserting a row for a new day and adding to an
// existing one.
//
// Spec: §4.7.8
func (s *SQLite) AddAuditVolume(ctx context.Context, tenantID string, days []AuditVolumeDay) error {
	norm, err := normalizeAuditVolume(days)
	if err != nil || len(norm) == 0 {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, d := range norm {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO audit_volume_daily (tenant_id, day, events) VALUES (?, ?, ?)
			ON CONFLICT (tenant_id, day) DO UPDATE SET events = events + excluded.events`,
			tenantID, d.Day, d.Events); err != nil {
			return fmt.Errorf("store: add audit volume: %w", err)
		}
	}
	return tx.Commit()
}

// AuditVolume returns the tenant's stored count for day, or 0 without a row.
func (s *SQLite) AuditVolume(ctx context.Context, tenantID, day string) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx,
		`SELECT events FROM audit_volume_daily WHERE tenant_id = ? AND day = ?`, tenantID, day).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("store: read audit volume: %w", err)
	}
	return n, nil
}

// DeleteAuditVolumeBefore removes every tenant's audit_volume_daily rows dated
// before day. day is stored as YYYY-MM-DD text, so text order is date order.
func (s *SQLite) DeleteAuditVolumeBefore(ctx context.Context, day string) (int, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM audit_volume_daily WHERE day < ?`, day)
	if err != nil {
		return 0, fmt.Errorf("store: delete audit volume: %w", err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// AddAuditVolume adds each day's events to the org's audit_volume_daily rows
// in one transaction. ON CONFLICT DO UPDATE takes the row lock, so concurrent
// flushes from two replicas both add.
//
// Spec: §4.7.8
func (p *Postgres) AddAuditVolume(ctx context.Context, tenantID string, days []AuditVolumeDay) error {
	norm, err := normalizeAuditVolume(days)
	if err != nil || len(norm) == 0 {
		return err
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
	for _, d := range norm {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO audit_volume_daily (tenant_id, day, events) VALUES ($1, $2::date, $3)
			ON CONFLICT (tenant_id, day) DO UPDATE SET events = audit_volume_daily.events + EXCLUDED.events`,
			tenantID, d.Day, d.Events); err != nil {
			return fmt.Errorf("store: add audit volume: %w", err)
		}
	}
	return tx.Commit()
}

// AuditVolume returns the org's stored count for day, or 0 without a row.
func (p *Postgres) AuditVolume(ctx context.Context, tenantID, day string) (int64, error) {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	defer release()
	var n int64
	err = conn.QueryRowContext(ctx,
		`SELECT events FROM audit_volume_daily WHERE tenant_id = $1 AND day = $2::date`, tenantID, day).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("store: read audit volume: %w", err)
	}
	return n, nil
}

// DeleteAuditVolumeBefore removes the audit_volume_daily rows dated before
// day in every org schema.
func (p *Postgres) DeleteAuditVolumeBefore(ctx context.Context, day string) (int, error) {
	idents, err := p.listOrgSchemas(ctx)
	if err != nil {
		return 0, err
	}
	total := 0
	for _, ident := range idents {
		n, err := p.deleteBeforeInSchema(ctx, ident, `DELETE FROM audit_volume_daily WHERE day < $1::date`, day)
		if err != nil {
			return total, fmt.Errorf("store: delete audit volume: %w", err)
		}
		total += n
	}
	return total, nil
}
