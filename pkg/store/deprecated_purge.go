package store

import (
	"context"
	"fmt"
	"time"
)

// SelectExpiredDeprecated returns the tenant's versions deprecated before
// `before`, which PurgeDeprecatedVersions purges; the sweep deletes their
// vectors first. The selection compares times in Go, so it is the one set the
// vector deletion and the purge both act on.
//
// Spec: §8.4
func SelectExpiredDeprecated(ctx context.Context, s Store, tenantID string, before time.Time) ([]ManifestRecord, error) {
	manifests, err := s.ListManifestsIncludingDeleted(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list versions: %w", err)
	}
	var out []ManifestRecord
	for _, m := range manifests {
		if deprecatedBefore(m, before) {
			out = append(out, m)
		}
	}
	return out, nil
}

// deprecatedBefore reports whether m was deprecated before `before`.
func deprecatedBefore(m ManifestRecord, before time.Time) bool {
	return m.Deprecated && m.DeprecatedAt != nil && m.DeprecatedAt.Before(before)
}

// PurgeDeprecatedVersions removes each given version that is still
// deprecated before `before`, with its re-key entry.
//
// Spec: §8.4, §13.4 (Key migrations)
func (s *Memory) PurgeDeprecatedVersions(_ context.Context, tenantID string, versions []ManifestRecord, before time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, v := range versions {
		key := mkey(tenantID, v.ArtifactID, v.Version)
		if rec, ok := s.manifests[key]; ok && rec.Layer == v.Layer && deprecatedBefore(rec, before) {
			delete(s.manifests, key)
			s.deleteRekeyKeyLocked(vectorRekeyKey{tenantID, v.Layer, v.ArtifactID, v.Version})
			n++
		}
	}
	s.sweepAttestationsLocked()
	return n, nil
}

// PurgeDeprecatedVersions removes each given version that is still
// deprecated before `before`, with its re-key entry, in one transaction with
// the sweep of the attestation links and bundles. Timestamps are stored as
// RFC3339Nano UTC text, which timeKey compares in fixed width.
//
// Spec: §4.7.11 (Attestation storage), §8.4, §13.4 (Key migrations)
func (s *SQLite) PurgeDeprecatedVersions(ctx context.Context, tenantID string, versions []ManifestRecord, before time.Time) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	n, err := purgeDeprecatedTx(ctx, tx, `?`, tenantID, versions, before)
	if err != nil {
		return 0, err
	}
	if err := sweepAttestations(ctx, tx); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// PurgeDeprecatedVersions removes each given version that is still
// deprecated before `before` from the tenant's schema, with its re-key
// entry, in one transaction with the sweep of the attestation links and
// bundles.
//
// Spec: §4.7.11 (Attestation storage), §8.4, §13.4 (Key migrations)
func (p *Postgres) PurgeDeprecatedVersions(ctx context.Context, tenantID string, versions []ManifestRecord, before time.Time) (int, error) {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	defer release()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	n, err := purgeDeprecatedTx(ctx, tx, `$`, tenantID, versions, before)
	if err != nil {
		return 0, err
	}
	if err := pgSweepAttestations(ctx, tx); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// purgeDeprecatedTx deletes, through ex, each version that is still
// deprecated before `before`, and the re-key entry of each one it deletes.
func purgeDeprecatedTx(ctx context.Context, ex sqlExec, dialect, tenantID string, versions []ManifestRecord, before time.Time) (int, error) {
	ph := placeholders(dialect, 5)
	key := ` WHERE tenant_id = ` + ph[0] + ` AND layer = ` + ph[1] + ` AND artifact_id = ` + ph[2] + ` AND version = ` + ph[3]
	deprecated := ` AND deprecated = TRUE`
	if dialect == `?` {
		deprecated = ` AND deprecated = 1`
	}
	n := 0
	for _, v := range versions {
		args := []any{tenantID, v.Layer, v.ArtifactID, v.Version}
		gone, err := rowsChanged(ex.ExecContext(ctx, `DELETE FROM manifests`+key+deprecated+
			` AND deprecated_at IS NOT NULL AND `+timeKey(dialect, "deprecated_at")+` < `+ph[4], append(args, timeBound(dialect, before))...))
		if err != nil {
			return 0, err
		}
		if !gone {
			continue
		}
		if _, err := ex.ExecContext(ctx, `DELETE FROM vector_rekey`+key, args...); err != nil {
			return 0, err
		}
		n++
	}
	return n, nil
}
