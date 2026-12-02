package store

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"time"
)

// The §13.4 re-key work list of the managed vector backends (Pinecone, Qdrant
// Cloud, and Weaviate Cloud). The vector-keys-1 migration captures one entry
// per manifest row, before the registry serves, and a background drain moves
// each entry's vector from its old ID to its per-layer ID. The entry carries
// the row's content hash, so the drain moves a vector only while the row it
// was captured from exists.

// VectorRekeyEntry is one entry of the re-key work list.
type VectorRekeyEntry struct {
	TenantID    string
	Layer       string
	ArtifactID  string
	Version     string
	ContentHash string
}

// vectorRekeyKey keys the memory store's work list.
type vectorRekeyKey struct {
	tenantID, layer, artifactID, version string
}

func (e VectorRekeyEntry) key() vectorRekeyKey {
	return vectorRekeyKey{e.TenantID, e.Layer, e.ArtifactID, e.Version}
}

// VectorRekey reads and writes the re-key work list.
//
// Spec: §4.7 (Vectors written before per-layer keys), §13.4 (Key migrations)
type VectorRekey interface {
	// ListVectorRekey returns up to limit entries of every tenant whose key
	// follows after, in key order; a nil after starts at the first entry. A
	// limit below 1 returns every entry.
	ListVectorRekey(ctx context.Context, after *VectorRekeyEntry, limit int) ([]VectorRekeyEntry, error)
	// ListLayerVectorRekey returns the entries of one layer of the tenant.
	ListLayerVectorRekey(ctx context.Context, tenantID, layerID string) ([]VectorRekeyEntry, error)
	// VectorRekeyPending reports whether the row holds an entry.
	VectorRekeyPending(ctx context.Context, tenantID, layerID, artifactID, version string) (bool, error)
	// DeleteVectorRekey removes the row's entry. A missing entry is a no-op.
	DeleteVectorRekey(ctx context.Context, tenantID, layerID, artifactID, version string) error
	// VectorRekeyRowExists reports whether a manifest row with the entry's
	// layer, artifact ID, version, and content hash exists, a soft-deleted
	// one included.
	VectorRekeyRowExists(ctx context.Context, e VectorRekeyEntry) (bool, error)
	// MarkVectorRekey marks the row's entry, when one exists, before a write
	// of the row's vector under its new ID, so the drain's last step queues
	// the row (§13.4).
	MarkVectorRekey(ctx context.Context, tenantID, layerID, artifactID, version string) error
	// FinishVectorRekey is step 4 of the drain: in one transaction it reads
	// the entry and the manifest rows again and removes the entry. When the
	// entry's row exists and the entry is marked or gone, it queues that row
	// for an embedding; when the row is gone, it queues the served row that
	// now holds the entry's layer, artifact ID, and version, if any. texts
	// maps a content hash to the embedding text of the row that carries it;
	// a row whose hash has no text is not queued. On Postgres the transaction
	// locks the entry first, so a concurrent writer that marks or deletes it
	// waits.
	FinishVectorRekey(ctx context.Context, e VectorRekeyEntry, texts map[string]string) (VectorRekeyFinish, error)
}

// VectorRekeyFinish is what FinishVectorRekey found and did.
type VectorRekeyFinish struct {
	// Entry reports that the entry was present.
	Entry bool
	// Marked reports that a writer marked the entry.
	Marked bool
	// Row reports that the entry's row exists with its content hash.
	Row bool
	// Queued reports that the transaction queued a row for an embedding.
	Queued bool
}

// sqliteVectorRekeyTable creates the SQLite work list.
const sqliteVectorRekeyTable = `CREATE TABLE IF NOT EXISTS vector_rekey (
		tenant_id TEXT NOT NULL,
		layer TEXT NOT NULL,
		artifact_id TEXT NOT NULL,
		version TEXT NOT NULL,
		content_hash TEXT NOT NULL,
		marked INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (tenant_id, layer, artifact_id, version)
	)`

// pgVectorRekeyTable creates the Postgres work list in public, beside the
// vector outbox, so the drain reads every tenant's entries in one scan.
const pgVectorRekeyTable = `CREATE TABLE IF NOT EXISTS public.vector_rekey (
		tenant_id TEXT NOT NULL,
		layer TEXT NOT NULL,
		artifact_id TEXT NOT NULL,
		version TEXT NOT NULL,
		content_hash TEXT NOT NULL,
		marked BOOLEAN NOT NULL DEFAULT FALSE,
		PRIMARY KEY (tenant_id, layer, artifact_id, version)
	)`

// pgVectorRekeyRLS confines a role other than the table owner to its own
// tenant's entries, as the outbox's policy does.
var pgVectorRekeyRLS = []string{
	`ALTER TABLE public.vector_rekey ENABLE ROW LEVEL SECURITY`,
	`DO $$ BEGIN
		IF NOT EXISTS (
			SELECT 1 FROM pg_policies
			WHERE schemaname = 'public' AND tablename = 'vector_rekey'
			  AND policyname = 'vector_rekey_org_isolation'
		) THEN
			CREATE POLICY vector_rekey_org_isolation ON public.vector_rekey
				USING (tenant_id = current_setting('podium.org_id', true))
				WITH CHECK (tenant_id = current_setting('podium.org_id', true));
		END IF;
	END $$`,
}

// ListVectorRekey returns up to limit entries after the cursor in key order.
func (s *Memory) ListVectorRekey(_ context.Context, after *VectorRekeyEntry, limit int) ([]VectorRekeyEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]VectorRekeyEntry, 0, len(s.vectorRekey))
	for _, e := range s.vectorRekey {
		if after == nil || rekeyLess(after.key(), e.key()) {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return rekeyLess(out[i].key(), out[j].key()) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// rekeyLess orders work-list keys by tenant, layer, artifact, and version.
func rekeyLess(a, b vectorRekeyKey) bool {
	if a.tenantID != b.tenantID {
		return a.tenantID < b.tenantID
	}
	if a.layer != b.layer {
		return a.layer < b.layer
	}
	if a.artifactID != b.artifactID {
		return a.artifactID < b.artifactID
	}
	return a.version < b.version
}

// ListLayerVectorRekey returns the layer's entries.
func (s *Memory) ListLayerVectorRekey(_ context.Context, tenantID, layerID string) ([]VectorRekeyEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []VectorRekeyEntry
	for k, e := range s.vectorRekey {
		if k.tenantID == tenantID && k.layer == layerID {
			out = append(out, e)
		}
	}
	return out, nil
}

// VectorRekeyPending reports whether the row holds an entry.
func (s *Memory) VectorRekeyPending(_ context.Context, tenantID, layerID, artifactID, version string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.vectorRekey[vectorRekeyKey{tenantID, layerID, artifactID, version}]
	return ok, nil
}

// DeleteVectorRekey removes the row's entry.
func (s *Memory) DeleteVectorRekey(_ context.Context, tenantID, layerID, artifactID, version string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleteRekeyKeyLocked(vectorRekeyKey{tenantID, layerID, artifactID, version})
	return nil
}

// VectorRekeyRowExists reports whether the entry's row exists.
func (s *Memory) VectorRekeyRowExists(_ context.Context, e VectorRekeyEntry) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rekeyRowLocked(e), nil
}

// rekeyRowLocked reports whether the entry's row exists. The caller holds
// s.mu.
func (s *Memory) rekeyRowLocked(e VectorRekeyEntry) bool {
	rec, ok := s.manifests[mkey(e.TenantID, e.ArtifactID, e.Version)]
	return ok && rec.Layer == e.Layer && rec.ContentHash == e.ContentHash
}

// captureVectorRekeyLocked writes one entry per manifest row of the tenant.
// The caller holds s.mu.
func (s *Memory) captureVectorRekeyLocked(tenantID string) {
	if s.vectorRekey == nil {
		s.vectorRekey = map[vectorRekeyKey]VectorRekeyEntry{}
	}
	for _, m := range s.manifests {
		if m.TenantID != tenantID {
			continue
		}
		e := VectorRekeyEntry{TenantID: m.TenantID, Layer: m.Layer, ArtifactID: m.ArtifactID, Version: m.Version, ContentHash: m.ContentHash}
		s.vectorRekey[e.key()] = e
	}
}

// deleteRekeyLocked removes the entries that match. The caller holds s.mu.
func (s *Memory) deleteRekeyLocked(match func(vectorRekeyKey) bool) {
	for k := range s.vectorRekey {
		if match(k) {
			s.deleteRekeyKeyLocked(k)
		}
	}
}

// scanRekey reads (tenant_id, layer, artifact_id, version, content_hash)
// rows.
func scanRekey(rows *sql.Rows, err error) ([]VectorRekeyEntry, error) {
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []VectorRekeyEntry
	for rows.Next() {
		var e VectorRekeyEntry
		if err := rows.Scan(&e.TenantID, &e.Layer, &e.ArtifactID, &e.Version, &e.ContentHash); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

const rekeyColumns = `tenant_id, layer, artifact_id, version, content_hash`

// ListVectorRekey returns up to limit entries after the cursor in key order.
func (s *SQLite) ListVectorRekey(ctx context.Context, after *VectorRekeyEntry, limit int) ([]VectorRekeyEntry, error) {
	from, args := rekeyAfter(`?`, after)
	return scanRekey(s.db.QueryContext(ctx, `SELECT `+rekeyColumns+` FROM vector_rekey`+from+`
		ORDER BY tenant_id, layer, artifact_id, version LIMIT `+placeholders(`?`, len(args)+1)[len(args)], append(args, rekeyLimit(limit))...))
}

// rekeyAfter returns the condition and the arguments that start a listing
// after the cursor, or none for a nil cursor.
func rekeyAfter(dialect string, after *VectorRekeyEntry) (string, []any) {
	if after == nil {
		return "", nil
	}
	ph := placeholders(dialect, 4)
	return ` WHERE (tenant_id, layer, artifact_id, version) > (` + ph[0] + `, ` + ph[1] + `, ` + ph[2] + `, ` + ph[3] + `)`,
		[]any{after.TenantID, after.Layer, after.ArtifactID, after.Version}
}

// rekeyLimit maps a limit below 1 to no limit.
func rekeyLimit(limit int) int {
	if limit < 1 {
		return -1
	}
	return limit
}

// ListLayerVectorRekey returns the layer's entries.
func (s *SQLite) ListLayerVectorRekey(ctx context.Context, tenantID, layerID string) ([]VectorRekeyEntry, error) {
	return scanRekey(s.db.QueryContext(ctx, `SELECT `+rekeyColumns+` FROM vector_rekey
		WHERE tenant_id = ? AND layer = ?`, tenantID, layerID))
}

// VectorRekeyPending reports whether the row holds an entry.
func (s *SQLite) VectorRekeyPending(ctx context.Context, tenantID, layerID, artifactID, version string) (bool, error) {
	return rekeyPending(ctx, s.db, `?`, tenantID, layerID, artifactID, version)
}

// DeleteVectorRekey removes the row's entry.
func (s *SQLite) DeleteVectorRekey(ctx context.Context, tenantID, layerID, artifactID, version string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM vector_rekey
		WHERE tenant_id = ? AND layer = ? AND artifact_id = ? AND version = ?`, tenantID, layerID, artifactID, version)
	return err
}

// VectorRekeyRowExists reports whether the entry's row exists.
func (s *SQLite) VectorRekeyRowExists(ctx context.Context, e VectorRekeyEntry) (bool, error) {
	return rekeyRowExists(ctx, s.db, `?`, e)
}

// rekeyPending reports whether the row holds an entry, read through q.
func rekeyPending(ctx context.Context, q queryRower, dialect, tenantID, layerID, artifactID, version string) (bool, error) {
	ph := placeholders(dialect, 4)
	var one int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM vector_rekey WHERE tenant_id = `+ph[0]+` AND layer = `+ph[1]+
		` AND artifact_id = `+ph[2]+` AND version = `+ph[3], tenantID, layerID, artifactID, version).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// rekeyRowExists reports whether the entry's manifest row exists, read
// through q.
func rekeyRowExists(ctx context.Context, q queryRower, dialect string, e VectorRekeyEntry) (bool, error) {
	ph := placeholders(dialect, 5)
	var one int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM manifests WHERE tenant_id = `+ph[0]+` AND layer = `+ph[1]+
		` AND artifact_id = `+ph[2]+` AND version = `+ph[3]+` AND content_hash = `+ph[4],
		e.TenantID, e.Layer, e.ArtifactID, e.Version, e.ContentHash).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// ListVectorRekey returns up to limit entries of every tenant in key order.
// The table owner reads every tenant's rows past the row-level policy, as
// the outbox drain does.
func (p *Postgres) ListVectorRekey(ctx context.Context, after *VectorRekeyEntry, limit int) ([]VectorRekeyEntry, error) {
	from, args := rekeyAfter(`$`, after)
	q := `SELECT ` + rekeyColumns + ` FROM public.vector_rekey` + from + ` ORDER BY tenant_id, layer, artifact_id, version`
	if limit > 0 {
		return scanRekey(p.db.QueryContext(ctx, q+` LIMIT `+placeholders(`$`, len(args)+1)[len(args)], append(args, limit)...))
	}
	return scanRekey(p.db.QueryContext(ctx, q, args...))
}

// ListLayerVectorRekey returns the layer's entries.
func (p *Postgres) ListLayerVectorRekey(ctx context.Context, tenantID, layerID string) ([]VectorRekeyEntry, error) {
	return scanRekey(p.db.QueryContext(ctx, `SELECT `+rekeyColumns+` FROM public.vector_rekey
		WHERE tenant_id = $1 AND layer = $2`, tenantID, layerID))
}

// VectorRekeyPending reports whether the row holds an entry.
func (p *Postgres) VectorRekeyPending(ctx context.Context, tenantID, layerID, artifactID, version string) (bool, error) {
	var one int
	err := p.db.QueryRowContext(ctx, `SELECT 1 FROM public.vector_rekey
		WHERE tenant_id = $1 AND layer = $2 AND artifact_id = $3 AND version = $4`, tenantID, layerID, artifactID, version).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// DeleteVectorRekey removes the row's entry.
func (p *Postgres) DeleteVectorRekey(ctx context.Context, tenantID, layerID, artifactID, version string) error {
	_, err := p.db.ExecContext(ctx, `DELETE FROM public.vector_rekey
		WHERE tenant_id = $1 AND layer = $2 AND artifact_id = $3 AND version = $4`, tenantID, layerID, artifactID, version)
	return err
}

// VectorRekeyRowExists reports whether the entry's row exists in the
// tenant's schema.
func (p *Postgres) VectorRekeyRowExists(ctx context.Context, e VectorRekeyEntry) (bool, error) {
	conn, release, err := p.org(ctx, e.TenantID)
	if err != nil {
		return false, err
	}
	defer release()
	return rekeyRowExists(ctx, conn, `$`, e)
}

// EnqueueVectorPending queues the row in the memory store's outbox.
func (s *Memory) EnqueueVectorPending(_ context.Context, p VectorPending) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.vectorPending[mkey(p.TenantID, p.ArtifactID, p.Version)] = queuedRow(p)
	return nil
}

// queuedRow returns p as a new outbox row: no attempt, no error, not held,
// and a new enqueue identity.
func queuedRow(p VectorPending) VectorPending {
	p.Attempts, p.LastError, p.Held = 0, "", false
	p.EnqueueID = newEnqueueID()
	if p.EnqueuedAt.IsZero() {
		p.EnqueuedAt = time.Now().UTC()
	}
	if p.NextRetryAt.IsZero() {
		p.NextRetryAt = p.EnqueuedAt
	}
	return p
}

// EnqueueVectorPending queues the row in the SQLite outbox, replacing the
// version's row as the put does.
func (s *SQLite) EnqueueVectorPending(ctx context.Context, p VectorPending) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := sqliteQueueVector(ctx, tx, p); err != nil {
		return err
	}
	return tx.Commit()
}

// EnqueueVectorPending queues the row in the Postgres outbox, replacing the
// version's row as the put does.
func (p *Postgres) EnqueueVectorPending(ctx context.Context, row VectorPending) error {
	row = queuedRow(row)
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	rec := ManifestRecord{TenantID: row.TenantID, Layer: row.Layer, ArtifactID: row.ArtifactID, Version: row.Version}
	if err := pgQueueVector(ctx, tx, rec, row); err != nil {
		return err
	}
	return tx.Commit()
}
