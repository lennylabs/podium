package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"
)

// The writer's mark and the drain's last step of the §13.4 re-key work list.
// A write of a row's vector under its new ID marks the row's entry before its
// backend write; the drain's last step reads the entry and the rows again in
// one transaction and queues a row for an embedding when the entry is marked
// or gone, or when the entry's row was replaced, so no interleaving of the
// drain and a later write leaves the earlier vector in place.

// newEnqueueID returns a new outbox enqueue identity (§4.7).
func newEnqueueID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// deleteRekeyKeyLocked removes one entry and its mark. The caller holds s.mu.
func (s *Memory) deleteRekeyKeyLocked(k vectorRekeyKey) {
	delete(s.vectorRekey, k)
	delete(s.vectorRekeyMarked, k)
}

// MarkVectorRekey marks the row's entry when one exists.
//
// Spec: §13.4 (Key migrations)
func (s *Memory) MarkVectorRekey(_ context.Context, tenantID, layerID, artifactID, version string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := vectorRekeyKey{tenantID, layerID, artifactID, version}
	if _, ok := s.vectorRekey[k]; !ok {
		return nil
	}
	if s.vectorRekeyMarked == nil {
		s.vectorRekeyMarked = map[vectorRekeyKey]bool{}
	}
	s.vectorRekeyMarked[k] = true
	return nil
}

// FinishVectorRekey runs the drain's last step under the store's lock.
//
// Spec: §13.4 (Key migrations)
func (s *Memory) FinishVectorRekey(_ context.Context, e VectorRekeyEntry, texts map[string]string) (VectorRekeyFinish, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var f VectorRekeyFinish
	_, f.Entry = s.vectorRekey[e.key()]
	f.Marked = s.vectorRekeyMarked[e.key()]
	f.Row = s.rekeyRowLocked(e)
	s.deleteRekeyKeyLocked(e.key())
	rec, ok := s.manifests[mkey(e.TenantID, e.Layer, e.ArtifactID, e.Version)]
	if !ok || rec.DeletedAt != nil || !finishQueues(f) {
		return f, nil
	}
	text, ok := texts[rec.ContentHash]
	if !ok {
		return f, nil
	}
	s.vectorPending[mkey(e.TenantID, e.Layer, e.ArtifactID, e.Version)] = queuedRow(VectorPending{
		TenantID: e.TenantID, Layer: e.Layer, ArtifactID: e.ArtifactID, Version: e.Version, Text: text})
	f.Queued = true
	return f, nil
}

// finishQueues reports whether the last step queues the row that holds the
// entry's key: the entry's own row when the entry is marked or gone, and the
// row that replaced it when the entry's row is gone.
func finishQueues(f VectorRekeyFinish) bool {
	return !f.Row || f.Marked || !f.Entry
}

// MarkVectorRekey marks the row's entry when one exists.
//
// Spec: §13.4 (Key migrations)
func (s *SQLite) MarkVectorRekey(ctx context.Context, tenantID, layerID, artifactID, version string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE vector_rekey SET marked = 1
		WHERE tenant_id = ? AND layer = ? AND artifact_id = ? AND version = ?`, tenantID, layerID, artifactID, version)
	return err
}

// FinishVectorRekey runs the drain's last step in an immediate transaction.
//
// Spec: §13.4 (Key migrations)
func (s *SQLite) FinishVectorRekey(ctx context.Context, e VectorRekeyEntry, texts map[string]string) (VectorRekeyFinish, error) {
	return finishRekey(ctx, s.db, `?`, e, texts, func(ctx context.Context, tx *sql.Tx, p VectorPending) error {
		return sqliteQueueVector(ctx, tx, p)
	})
}

// MarkVectorRekey marks the row's entry when one exists. A drain whose last
// step holds the entry's lock makes the mark wait, and the mark then finds
// the entry gone.
//
// Spec: §13.4 (Key migrations)
func (p *Postgres) MarkVectorRekey(ctx context.Context, tenantID, layerID, artifactID, version string) error {
	_, err := p.db.ExecContext(ctx, `UPDATE public.vector_rekey SET marked = TRUE
		WHERE tenant_id = $1 AND layer = $2 AND artifact_id = $3 AND version = $4`, tenantID, layerID, artifactID, version)
	return err
}

// FinishVectorRekey runs the drain's last step in a transaction on the
// tenant's schema, whose search path reaches public.vector_rekey, after it
// locks the entry.
//
// Spec: §13.4 (Key migrations)
func (p *Postgres) FinishVectorRekey(ctx context.Context, e VectorRekeyEntry, texts map[string]string) (VectorRekeyFinish, error) {
	conn, release, err := p.org(ctx, e.TenantID)
	if err != nil {
		return VectorRekeyFinish{}, err
	}
	defer release()
	return finishRekey(ctx, conn, `$`, e, texts, func(ctx context.Context, tx *sql.Tx, row VectorPending) error {
		rec := ManifestRecord{TenantID: row.TenantID, Layer: row.Layer, ArtifactID: row.ArtifactID, Version: row.Version}
		return pgQueueVector(ctx, tx, rec, row)
	})
}

// finishRekey runs the drain's last step in one transaction on db: it locks
// and reads the entry, reads whether the entry's row exists and which served
// row holds the entry's key, deletes the entry, and queues that row through
// queue when finishQueues says so and texts holds its text.
func finishRekey(ctx context.Context, db txBeginner, dialect string, e VectorRekeyEntry, texts map[string]string,
	queue func(context.Context, *sql.Tx, VectorPending) error) (VectorRekeyFinish, error) {
	var f VectorRekeyFinish
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return f, err
	}
	defer func() { _ = tx.Rollback() }()
	ph := placeholders(dialect, 4)
	where := ` WHERE tenant_id = ` + ph[0] + ` AND layer = ` + ph[1] + ` AND artifact_id = ` + ph[2] + ` AND version = ` + ph[3]
	args := []any{e.TenantID, e.Layer, e.ArtifactID, e.Version}
	lock := ""
	if dialect == `$` {
		lock = ` FOR UPDATE`
	}
	err = tx.QueryRowContext(ctx, `SELECT marked FROM vector_rekey`+where+lock, args...).Scan(&f.Marked)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return f, err
	}
	f.Entry = err == nil
	if f.Row, err = rekeyRowExists(ctx, tx, dialect, e); err != nil {
		return f, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM vector_rekey`+where, args...); err != nil {
		return f, err
	}
	var hash string
	err = tx.QueryRowContext(ctx, `SELECT content_hash FROM manifests`+where+` AND deleted_at IS NULL`, args...).Scan(&hash)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return f, err
	}
	if text, ok := texts[hash]; err == nil && ok && finishQueues(f) {
		row := queuedRow(VectorPending{TenantID: e.TenantID, Layer: e.Layer, ArtifactID: e.ArtifactID, Version: e.Version, Text: text})
		if err := queue(ctx, tx, row); err != nil {
			return f, err
		}
		f.Queued = true
	}
	return f, tx.Commit()
}

// sqliteQueueVector queues p in the SQLite outbox through ex as a new row,
// replacing the row of p's copy as the put does.
func sqliteQueueVector(ctx context.Context, ex sqlExec, p VectorPending) error {
	p = queuedRow(p)
	if _, err := ex.ExecContext(ctx, `DELETE FROM vector_pending WHERE tenant_id = ? AND layer = ? AND artifact_id = ? AND version = ?`,
		p.TenantID, p.Layer, p.ArtifactID, p.Version); err != nil {
		return err
	}
	_, err := ex.ExecContext(ctx, `
		INSERT INTO vector_pending
			(tenant_id, artifact_id, version, layer, text, enqueued_at, attempts, next_retry_at, last_error, held, enqueue_id)
		VALUES (?, ?, ?, ?, ?, ?, 0, ?, '', 0, ?)`,
		p.TenantID, p.ArtifactID, p.Version, p.Layer, []byte(p.Text),
		p.EnqueuedAt.UTC().Format(time.RFC3339Nano), p.NextRetryAt.UTC().Format(time.RFC3339Nano), p.EnqueueID)
	return err
}
