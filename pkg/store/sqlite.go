package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

// SQLite is a Store implementation backed by a SQLite file or
// in-memory database. Used by the standalone deployment per
// spec §13.10 (default backend) and by integration tests that need a
// realistic SQL backing.
type SQLite struct {
	db *sql.DB
	keyFaultHook
	// newAtOpen records that the database held no manifest row and no
	// data-migration record when it was opened (§8.6).
	newAtOpen bool
}

// OpenSQLite opens (or creates) the SQLite database at path. Use
// ":memory:" for an in-memory database. The schema is applied on every
// open; existing schemas are unchanged thanks to IF NOT EXISTS.
func OpenSQLite(path string) (*SQLite, error) {
	// Every transaction the store opens writes, and most read a row before
	// they write it. _txlock=immediate starts each with BEGIN IMMEDIATE,
	// which takes the write lock up front under the busy timeout. A deferred
	// transaction takes it at its first write instead, and SQLite fails that
	// upgrade at once with "database is locked", without the busy timeout,
	// while another connection or process writes the file.
	dsn := path + "?_busy_timeout=5000&_journal_mode=WAL&_foreign_keys=ON&_txlock=immediate"
	memory := path == ":memory:"
	if memory {
		dsn = "file::memory:?cache=shared&_busy_timeout=5000&_txlock=immediate"
	}
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// A shared-cache in-memory database is a single database with no WAL,
	// so concurrent writers contend on a table lock that the busy handler
	// cannot resolve (SQLITE_LOCKED, not SQLITE_BUSY). Serialize access
	// through one connection so concurrent PutManifest calls queue instead
	// of leaking "database table is locked". MaxIdleConns stays at its
	// default so the single connection is retained and the in-memory cache
	// is not torn down between calls. File-backed databases keep the
	// default pool: WAL plus _busy_timeout lets readers run concurrently
	// with a single writer.
	if memory {
		db.SetMaxOpenConns(1)
	}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}
	// Spec: §13.4 (Rollback floors) — the floor check reads before the
	// schema setup, so a build below the store's floor changes nothing.
	if err := refuseFloorAtOpen(db, sqliteFloorTableExists, "data_migrations"); err != nil {
		_ = db.Close()
		return nil, err
	}
	// Spec: §8.6 (Audit schema version) — newness is read before the schema
	// setup and before any record is written, so the first floor record can
	// carry the audit marker.
	newAtOpen, err := sqliteNewAtOpen(db)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	s := &SQLite{db: db, newAtOpen: newAtOpen}
	if err := s.applySchema(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// sqliteFloorTableExists reports whether the table of completed data
// migrations exists, without creating it.
const sqliteFloorTableExists = `SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'data_migrations')`

// Close releases the underlying database connection.
func (s *SQLite) Close() error { return s.db.Close() }

// applySchema runs the schema migrations idempotently. Per spec §13.4 the
// setup is additive: tables are created when absent (CREATE TABLE IF NOT
// EXISTS) and columns added after a table first shipped are backfilled by
// applyAdditiveSQLite, so a binary upgrade migrates an existing database
// forward in place without a separate migration step.
func (s *SQLite) applySchema() error {
	tableStmts := []string{
		`CREATE TABLE IF NOT EXISTS tenants (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			storage_quota INTEGER NOT NULL DEFAULT 0,
			search_qps_quota INTEGER NOT NULL DEFAULT 0,
			materialize_rate_quota INTEGER NOT NULL DEFAULT 0,
			audit_volume_quota INTEGER NOT NULL DEFAULT 0,
			max_user_layers INTEGER NOT NULL DEFAULT 0,
			expose_scope_preview INTEGER,
			active INTEGER NOT NULL DEFAULT 1,
			trust_floor_mode TEXT NOT NULL DEFAULT '',
			trust_floor_require_types TEXT NOT NULL DEFAULT '',
			trust_floor_signers TEXT NOT NULL DEFAULT ''
		)`,
		sqliteManifestsTable("manifests"),
		`CREATE TABLE IF NOT EXISTS domains (
			tenant_id TEXT NOT NULL,
			layer TEXT NOT NULL,
			path TEXT NOT NULL,
			raw BLOB,
			deleted_at TEXT,
			PRIMARY KEY (tenant_id, layer, path)
		)`,
		`CREATE TABLE IF NOT EXISTS dependencies (
			tenant_id TEXT NOT NULL,
			from_artifact TEXT NOT NULL,
			to_artifact TEXT NOT NULL,
			kind TEXT NOT NULL,
			layer TEXT NOT NULL DEFAULT '',
			deleted_at TEXT
		)`,
		`CREATE TABLE IF NOT EXISTS admin_grants (
			user_id TEXT NOT NULL,
			org_id TEXT NOT NULL,
			granted_at TEXT NOT NULL,
			PRIMARY KEY (user_id, org_id)
		)`,
		`CREATE TABLE IF NOT EXISTS operator_grants (
			identity TEXT PRIMARY KEY,
			granted_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS layer_configs (
			tenant_id TEXT NOT NULL,
			id TEXT NOT NULL,
			source_type TEXT NOT NULL,
			repo TEXT NOT NULL DEFAULT '',
			ref TEXT NOT NULL DEFAULT '',
			root TEXT NOT NULL DEFAULT '',
			local_path TEXT NOT NULL DEFAULT '',
			ord INTEGER NOT NULL DEFAULT 0,
			user_defined INTEGER NOT NULL DEFAULT 0,
			owner TEXT NOT NULL DEFAULT '',
			public INTEGER NOT NULL DEFAULT 0,
			organization INTEGER NOT NULL DEFAULT 0,
			groups TEXT NOT NULL DEFAULT '',
			users TEXT NOT NULL DEFAULT '',
			webhook_secret TEXT NOT NULL DEFAULT '',
			last_ingested_ref TEXT NOT NULL DEFAULT '',
			force_push_policy TEXT NOT NULL DEFAULT '',
			git_provider TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			deleted_at TEXT,
			last_ingested_at TEXT,
			repo_userinfo TEXT,
			ingest_claim TEXT,
			trust_mode TEXT NOT NULL DEFAULT '',
			trust_requirements TEXT NOT NULL DEFAULT '',
			trust_require_types TEXT NOT NULL DEFAULT '',
			trust_layer_root TEXT NOT NULL DEFAULT '',
			attestation_mark TEXT,
			attested_commit TEXT NOT NULL DEFAULT '',
			attestation_status TEXT NOT NULL DEFAULT '',
			attestation_details TEXT NOT NULL DEFAULT '',
			attestation_dropped INTEGER NOT NULL DEFAULT 0,
			attestation_checked_at TEXT,
			visibility_source TEXT NOT NULL DEFAULT '',
			visibility_pending TEXT NOT NULL DEFAULT '',
			declared INTEGER NOT NULL DEFAULT 0,
			revision INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (tenant_id, id)
		)`,
		sqliteVectorPendingTable("vector_pending"),
		`CREATE TABLE IF NOT EXISTS data_migrations (
			name TEXT PRIMARY KEY,
			applied_at TEXT NOT NULL
		)`,
		// §13.1.3 run claims of the background passes and deployment flags.
		`CREATE TABLE IF NOT EXISTS background_passes (
			pass TEXT PRIMARY KEY,
			started_at TEXT NOT NULL,
			holder TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS deployment_flags (
			name TEXT PRIMARY KEY,
			value BOOLEAN NOT NULL,
			changed_at TEXT NOT NULL
		)`,
		// §7.3.1 semantic overlap records, keyed by owner and peer, and the
		// per-artifact computation entries.
		sqliteOverlapRecordsTable("semantic_overlap_records"),
		sqliteOverlapComputationsTable("semantic_overlap_computations"),
		// §8.7 daily usage totals, one row per day, layer, artifact, client, and
		// harness. day is the UTC date as YYYY-MM-DD. The table is clustered on
		// its key (WITHOUT ROWID), so the report's sums over a range of days
		// read the rows in place rather than looking each one up from the key
		// index, which cuts their time by more than half and stores the key once.
		`CREATE TABLE IF NOT EXISTS usage_daily (
			tenant_id TEXT NOT NULL,
			day TEXT NOT NULL,
			layer TEXT NOT NULL,
			artifact_id TEXT NOT NULL,
			client_kind TEXT NOT NULL,
			harness TEXT NOT NULL,
			loads INTEGER NOT NULL DEFAULT 0,
			syncs INTEGER NOT NULL DEFAULT 0,
			search_hits INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (tenant_id, day, layer, artifact_id, client_kind, harness)
		) WITHOUT ROWID`,
		// §4.7.8 daily audit-event counts, one row per tenant and UTC day,
		// which every replica adds its buffered events to.
		`CREATE TABLE IF NOT EXISTS audit_volume_daily (
			tenant_id TEXT NOT NULL,
			day TEXT NOT NULL,
			events INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (tenant_id, day)
		) WITHOUT ROWID`,
	}
	// Indexes are created after the additive column migration because
	// idx_manifests_tenant_layer references the `layer` column, which the
	// migration backfills on a database initialized by an earlier binary.
	indexStmts := append(append([]string{}, sqliteManifestIndexStmts...), sqliteVectorPendingIndexStmts...)
	indexStmts = append(indexStmts,
		`CREATE INDEX IF NOT EXISTS idx_domains_tenant_path
			ON domains(tenant_id, path)`,
		`CREATE INDEX IF NOT EXISTS idx_deps_to
			ON dependencies(tenant_id, to_artifact)`,
		depsFromIndexStmt,
		`DROP INDEX IF EXISTS idx_vector_pending_next_retry`,
	)
	indexStmts = append(indexStmts, scimIndexStmts...)
	indexStmts = append(indexStmts, webhookRecordIndexes("")...)
	// Spec: §4.7.11 (Attestation storage, Root record).
	// Spec: §13.4 (Key migrations) — the re-key work list of the managed
	// vector backends.
	tableStmts = append(tableStmts, domainEmbeddingsPendingTable, sqliteVectorRekeyTable)
	tableStmts = append(tableStmts, attestationTableStmts("BLOB", "TEXT")...)
	tableStmts = append(tableStmts, rootRecordTableStmt("attestation_roots", "TEXT"))
	// Spec: §6.3.1 — the SCIM directory of each tenant.
	tableStmts = append(tableStmts, scimTableStmts("INTEGER", "TEXT")...)
	// Spec: §7.3.2 — the outbound webhook receivers, event records, and
	// delivery records.
	tableStmts = append(tableStmts, webhookReceiverTable("INTEGER", "0"))
	tableStmts = append(tableStmts, webhookRecordTables("", "BLOB")...)
	// Spec: §7.6 (Change-event stream) — the change-event log.
	tableStmts = append(tableStmts, sqliteChangeEventTables...)
	indexStmts = append(indexStmts, sqliteChangeEventIndexes...)
	for _, sql := range tableStmts {
		if _, err := s.db.Exec(sql); err != nil {
			return fmt.Errorf("schema: %w (statement: %s)", err, sql)
		}
	}
	// §13.4 additive migration: CREATE TABLE IF NOT EXISTS is a no-op on a
	// table that already exists, so columns added after that table first
	// shipped are added here against a database initialized by an earlier
	// binary.
	if err := applyAdditiveSQLite(s.db); err != nil {
		return err
	}
	for _, sql := range indexStmts {
		if _, err := s.db.Exec(sql); err != nil {
			return fmt.Errorf("schema: %w (statement: %s)", err, sql)
		}
	}
	return nil
}

// CreateTenant inserts a new tenant. Inserting an existing tenant ID
// is a no-op (matches Memory).
func (s *SQLite) CreateTenant(ctx context.Context, t Tenant) error {
	if err := checkTenantFloor(t); err != nil {
		return err
	}
	fm, ft, fs := floorColumns(t.TrustFloor)
	_, err := s.db.ExecContext(ctx, `
		INSERT OR IGNORE INTO tenants
			(id, name, storage_quota, search_qps_quota, materialize_rate_quota, audit_volume_quota, max_user_layers, expose_scope_preview,
			 trust_floor_mode, trust_floor_require_types, trust_floor_signers)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.Name,
		t.Quota.StorageBytes, t.Quota.SearchQPS,
		t.Quota.MaterializeRate, t.Quota.AuditVolumePerDay, t.Quota.MaxUserLayers,
		nullBoolFromPtr(t.ExposeScopePreview), fm, ft, fs)
	return err
}

// GetTenant returns the tenant or ErrTenantNotFound.
func (s *SQLite) GetTenant(ctx context.Context, id string) (Tenant, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT `+tenantColumns+`
		FROM tenants WHERE id = ?`, id)
	t, err := scanTenant(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Tenant{}, ErrTenantNotFound
	}
	return t, err
}

// ListTenants returns every provisioned tenant, ordered by ID.
func (s *SQLite) ListTenants(ctx context.Context) ([]Tenant, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+tenantColumns+`
		FROM tenants ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Tenant
	for rows.Next() {
		t, err := scanTenant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// UpdateTenant writes a tenant's mutable configuration (Quota,
// ExposeScopePreview, active, the trust floor), preserving the ID and name.
// An unknown ID returns ErrTenantNotFound.
func (s *SQLite) UpdateTenant(ctx context.Context, t Tenant) error {
	return s.updateTenant(ctx, t, nil)
}

// UpdateTenantIf writes t only while the stored mutable record equals
// expect's, in one conditional statement.
//
// Spec: §7.3.3
func (s *SQLite) UpdateTenantIf(ctx context.Context, t Tenant, expect Tenant) error {
	return s.updateTenant(ctx, t, &expect)
}

// updateTenant writes t's mutable record, conditional on expect's when it
// is not nil. The condition compares decoded values, so a floor column that
// decodes to the record the caller read matches whatever its stored text
// (such as "[]" or spaced JSON from a hand edit): a no-op update takes the
// write lock on the row, the row is read and decoded under it, and the
// write follows in the same transaction. An absent tenant is
// ErrTenantNotFound and a changed record ErrTenantChanged.
func (s *SQLite) updateTenant(ctx context.Context, t Tenant, expect *Tenant) error {
	if err := checkTenantFloor(t); err != nil {
		return err
	}
	if expect == nil {
		return sqliteWriteTenant(ctx, s.db, t)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `UPDATE tenants SET id = id WHERE id = ?`, t.ID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrTenantNotFound
	}
	held, err := scanTenant(tx.QueryRowContext(ctx, `SELECT `+tenantColumns+` FROM tenants WHERE id = ?`, t.ID))
	if err != nil {
		return err
	}
	if !sameMutableTenant(held, *expect) {
		return ErrTenantChanged
	}
	if err := sqliteWriteTenant(ctx, tx, t); err != nil {
		return err
	}
	return tx.Commit()
}

// sqliteWriteTenant writes t's mutable record through x, and answers
// ErrTenantNotFound when no row holds t's ID.
func sqliteWriteTenant(ctx context.Context, x interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}, t Tenant) error {
	fm, ft, fs := floorColumns(t.TrustFloor)
	res, err := x.ExecContext(ctx, `
		UPDATE tenants SET
			storage_quota = ?, search_qps_quota = ?, materialize_rate_quota = ?,
			audit_volume_quota = ?, max_user_layers = ?, expose_scope_preview = ?, active = ?,
			trust_floor_mode = ?, trust_floor_require_types = ?, trust_floor_signers = ?
		WHERE id = ?`,
		t.Quota.StorageBytes, t.Quota.SearchQPS, t.Quota.MaterializeRate,
		t.Quota.AuditVolumePerDay, t.Quota.MaxUserLayers, nullBoolFromPtr(t.ExposeScopePreview), t.Active,
		fm, ft, fs, t.ID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrTenantNotFound
	}
	return nil
}

// DeactivateTenant sets a tenant's active flag false without deleting its
// data. An unknown ID returns ErrTenantNotFound.
func (s *SQLite) DeactivateTenant(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE tenants SET active = 0 WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrTenantNotFound
	}
	return nil
}

// PutManifest enforces the §4.7 immutability invariant: the same
// (tenant, id, version) with a different content hash is rejected with
// ErrImmutableViolation; the same content hash is an idempotent no-op.
//
// spec: §4.7 — the invariant must hold under concurrent ingest. A
// SELECT-then-INSERT pair can let two writers both observe no row and
// then collide on the primary key, leaking a raw constraint error.
// A single atomic INSERT ... ON CONFLICT DO NOTHING is the
// immutability anchor instead: at most one writer inserts the row, and
// the loser reads the stored hash back to classify the outcome — a
// differing hash is the conflict (ErrImmutableViolation), an identical
// hash is the idempotent retry.
func (s *SQLite) PutManifest(ctx context.Context, rec ManifestRecord) error {
	return sqlitePlaceManifest(ctx, s.db, rec, nil, nil)
}

// PutManifestClaimed puts rec as PutManifest does, in one transaction that
// first checks, with the write lock taken, that the live layer rec.Layer
// holds claim. An empty claim puts unconditionally.
//
// Spec: §7.3.1 (Removed artifacts)
func (s *SQLite) PutManifestClaimed(ctx context.Context, rec ManifestRecord, claim string, events ...EventRecord) error {
	if claim == "" && len(events) == 0 {
		return s.PutManifest(ctx, rec)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if claim != "" {
		if err := sqliteLockClaim(ctx, tx, rec.TenantID, rec.Layer, claim); err != nil {
			return err
		}
	}
	if err := sqlitePlaceManifest(ctx, tx, rec, nil, events); err != nil {
		return err
	}
	return tx.Commit()
}

// sqliteLockClaim takes the database's write lock in tx with a no-op update
// of the live layer row that holds claim, and returns ErrIngestSuperseded
// when no such row exists. An unregister clears the claim in the statement
// that tombstones the layer, so a put after it stores nothing, and a put
// before it commits first and is tombstoned by it.
//
// Spec: §7.3.1 (Removed artifacts)
func sqliteLockClaim(ctx context.Context, tx *sql.Tx, tenantID, layerID, claim string) error {
	held, err := rowsChanged(tx.ExecContext(ctx, `
		UPDATE layer_configs SET ingest_claim = ingest_claim
		WHERE tenant_id = ? AND id = ? AND deleted_at IS NULL AND ingest_claim = ?`,
		tenantID, layerID, claim))
	if err != nil {
		return err
	}
	if !held {
		return ErrIngestSuperseded
	}
	return nil
}

// sqlitePlaceManifest is the put PutManifest and PutManifestWithVectorPending
// share, run on ex, which is the database or a transaction.
// It inserts rec, restores a tombstoned row of rec's layer with rec's hash, or
// classifies the row that holds the key. With pending set, it writes the
// outbox row when it inserted or restored the manifest, and not on an
// idempotent put, so an unchanged artifact is not queued again.
func sqlitePlaceManifest(ctx context.Context, ex sqlExec, rec ManifestRecord, pending *VectorPending, events []EventRecord) error {
	ingestedAt := rec.IngestedAt
	if ingestedAt.IsZero() {
		ingestedAt = time.Now().UTC()
	}
	stampDeprecation(&rec)
	resources, err := MarshalResources(rec.Resources)
	if err != nil {
		return fmt.Errorf("marshal resources: %w", err)
	}
	failure, err := failureColumn(rec.AttestationFailure)
	if err != nil {
		return err
	}
	res, err := ex.ExecContext(ctx, `
		INSERT INTO manifests
			(tenant_id, artifact_id, version, content_hash, type, description,
			 tags, sensitivity, layer, deprecated, ingested_at, frontmatter, body, skill_raw,
			 signature, search_visibility, resources, deprecated_at, deleted_at, package_digest,
			 attestation_outcome, attestation_failure, attestation_evaluated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT DO NOTHING`,
		rec.TenantID, rec.ArtifactID, rec.Version, rec.ContentHash,
		rec.Type, rec.Description,
		strings.Join(rec.Tags, "\n"),
		rec.Sensitivity, rec.Layer,
		boolToInt(rec.Deprecated),
		ingestedAt.UTC().Format(time.RFC3339Nano),
		rec.Frontmatter, rec.Body, rec.SkillRaw,
		rec.Signature, rec.SearchVisibility, resources,
		nullTimeText(rec.DeprecatedAt), nullTimeText(rec.DeletedAt), rec.PackageDigest,
		rec.AttestationOutcome, failure, nullTimeText(rec.AttestationEvaluatedAt))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	written := n > 0
	if !written {
		if written, err = sqliteRevive(ctx, ex, rec, ingestedAt, resources, failure); err != nil {
			return err
		}
	}
	if !written {
		// The row already existed (a prior ingest, or the winner of a
		// concurrent race). Read the stored hash back to classify.
		var existing string
		err = ex.QueryRowContext(ctx, `
			SELECT content_hash FROM manifests
			WHERE tenant_id = ? AND layer = ? AND artifact_id = ? AND version = ?`,
			rec.TenantID, rec.Layer, rec.ArtifactID, rec.Version).Scan(&existing)
		if err != nil {
			return err
		}
		return classifyExistingManifest(rec, existing)
	}
	// Spec: §7.3.2 (Event records) — the events of a stored or restored
	// version commit with it, and an idempotent put records none.
	if err := sqliteWH.insertEvents(ctx, ex, events); err != nil {
		return err
	}
	if pending == nil {
		return nil
	}
	// The outbox row is written as a new row, with no conflict target, as
	// pgQueueVector writes it. It replaces the row of rec's copy alone.
	if _, err := ex.ExecContext(ctx, `
		DELETE FROM vector_pending WHERE tenant_id = ? AND layer = ? AND artifact_id = ? AND version = ?`,
		rec.TenantID, rec.Layer, rec.ArtifactID, rec.Version); err != nil {
		return err
	}
	_, err = ex.ExecContext(ctx, `
		INSERT INTO vector_pending
			(tenant_id, artifact_id, version, layer, text, enqueued_at, attempts, next_retry_at, last_error, held, enqueue_id)
		VALUES (?, ?, ?, ?, ?, ?, 0, ?, '', 0, ?)`,
		rec.TenantID, rec.ArtifactID, rec.Version, rec.Layer, []byte(pending.Text),
		pending.EnqueuedAt.UTC().Format(time.RFC3339Nano),
		pending.NextRetryAt.UTC().Format(time.RFC3339Nano), newEnqueueID())
	return err
}

// sqliteRevive restores the tombstoned row of rec's (layer, artifact_id,
// version) that carries rec's content hash, rewriting it
// as rec states it, and reports whether it did. A live row or a different hash is left for the caller to
// classify.
//
// Spec: §7.3.1 (Removed artifacts)
func sqliteRevive(ctx context.Context, ex execContexter, rec ManifestRecord, ingestedAt time.Time, resources []byte, failure string) (bool, error) {
	res, err := ex.ExecContext(ctx, `
		UPDATE manifests SET
			type = ?, description = ?, tags = ?, sensitivity = ?, layer = ?, deprecated = ?,
			ingested_at = ?, frontmatter = ?, body = ?, skill_raw = ?, signature = ?,
			search_visibility = ?, resources = ?, deprecated_at = ?, package_digest = ?,
			attestation_outcome = ?, attestation_failure = ?, attestation_evaluated_at = ?, deleted_at = NULL
		WHERE tenant_id = ? AND layer = ? AND artifact_id = ? AND version = ?
			AND content_hash = ? AND deleted_at IS NOT NULL`,
		rec.Type, rec.Description, strings.Join(rec.Tags, "\n"), rec.Sensitivity, rec.Layer,
		boolToInt(rec.Deprecated), ingestedAt.UTC().Format(time.RFC3339Nano),
		rec.Frontmatter, rec.Body, rec.SkillRaw, rec.Signature, rec.SearchVisibility, resources,
		nullTimeText(rec.DeprecatedAt), rec.PackageDigest,
		rec.AttestationOutcome, failure, nullTimeText(rec.AttestationEvaluatedAt),
		rec.TenantID, rec.Layer, rec.ArtifactID, rec.Version, rec.ContentHash)
	return rowsChanged(res, err)
}

// manifestLayerLive is the predicate the SQL stores add to every served
// manifest read: the row's layer is not one the store holds soft-deleted. A
// row an unregister did not reach, such as one an earlier release stored
// while the unregister ran, is therefore served by no read.
//
// Spec: §8.4
var manifestLayerLive = layerNotUnregistered("manifests")

// domainLayerLive is manifestLayerLive for the DOMAIN.md records.
//
// Spec: §8.4
var domainLayerLive = layerNotUnregistered("domains")

// rowsChanged reports whether a statement changed any row, passing its error
// through. Both SQL stores' restore updates read it.
func rowsChanged(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SoftDeleteArtifacts tombstones the live rows layerID contributed for each
// of artifactIDs (§7.3.1 removed artifacts). It binds the IDs in batches of
// softDeleteBatchSize inside one transaction. With a claim, the tombstoning
// statements run first and the claim is read after them: the first write
// takes the database's write lock, so no other connection can commit a later
// claim between the read and the commit, and a read made first could instead
// fail the upgrade to a writer with SQLITE_BUSY once another connection
// committed. A claim the layer no longer holds rolls back.
func (s *SQLite) SoftDeleteArtifacts(ctx context.Context, tenantID, layerID string, artifactIDs []string, at time.Time, claim string) error {
	if len(artifactIDs) == 0 {
		if claim == "" {
			return nil
		}
		return sqliteHoldsClaim(ctx, s.db, tenantID, layerID, claim)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := softDeleteBatches(ctx, tx, at.UTC().Format(time.RFC3339Nano), tenantID, layerID, artifactIDs); err != nil {
		return err
	}
	if claim != "" {
		if err := sqliteHoldsClaim(ctx, tx, tenantID, layerID, claim); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// sqliteHoldsClaim returns ErrIngestSuperseded unless the live layer holds
// claim.
//
// Spec: §7.3.1 (Removed artifacts)
func sqliteHoldsClaim(ctx context.Context, q queryRower, tenantID, layerID, claim string) error {
	var one int
	err := q.QueryRowContext(ctx, `
		SELECT 1 FROM layer_configs
		WHERE tenant_id = ? AND id = ? AND deleted_at IS NULL AND ingest_claim = ?`,
		tenantID, layerID, claim).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrIngestSuperseded
	}
	return err
}

// ClaimLayerIngest makes claim the live layer's ingest claim (§7.3.1) and
// returns the layer as stored and the claim it replaced. A layer that is
// absent or unregistered claims nothing.
func (s *SQLite) ClaimLayerIngest(ctx context.Context, tenantID, layerID, claim string) (LayerConfig, string, error) {
	cfg, previous, _, err := s.claimLayer(ctx, tenantID, layerID, claim, nil)
	return cfg, previous, err
}

// ReleaseLayerIngest puts previous back as the layer's ingest claim when the
// live layer still holds claim (§7.3.1). An empty previous stores NULL.
func (s *SQLite) ReleaseLayerIngest(ctx context.Context, tenantID, layerID, claim, previous string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE layer_configs SET ingest_claim = ?
		WHERE tenant_id = ? AND id = ? AND deleted_at IS NULL AND ingest_claim = ?`,
		sql.NullString{String: previous, Valid: previous != ""}, tenantID, layerID, claim)
	return err
}

// RecordLayerIngest sets the ingest reference and time of the live layer that
// holds claim (§7.3.1) with one update of those two columns.
//
// Spec: §7.3.2 (Event records) — the cycle's events commit in the same
// transaction, and a superseded cycle records none.
func (s *SQLite) RecordLayerIngest(ctx context.Context, tenantID, layerID, claim, ref string, at *time.Time, events ...EventRecord) error {
	return inTx(ctx, s.db.BeginTx, func(tx *sql.Tx) error {
		recorded, err := rowsChanged(tx.ExecContext(ctx, `
			UPDATE layer_configs SET last_ingested_ref = ?, last_ingested_at = ?
			WHERE tenant_id = ? AND id = ? AND deleted_at IS NULL AND ingest_claim = ?`,
			ref, nullTimeText(at), tenantID, layerID, claim))
		if err != nil {
			return err
		}
		if !recorded {
			return ErrIngestSuperseded
		}
		return sqliteWH.insertEvents(ctx, tx, events)
	})
}

// softDeleteBatches runs the SQLite tombstoning statements in tx.
func softDeleteBatches(ctx context.Context, tx *sql.Tx, stamp, tenantID, layerID string, artifactIDs []string) error {
	for _, batch := range idBatches(artifactIDs, softDeleteBatchSize) {
		args := []any{stamp, tenantID, layerID}
		marks := make([]string, len(batch))
		for i, id := range batch {
			marks[i] = "?"
			args = append(args, id)
		}
		// Spec: §7.3.1 (Removed artifacts) — the versions and the edges they
		// recorded take one time in one transaction.
		for _, rows := range removedArtifactRows {
			if _, err := tx.ExecContext(ctx, `
				UPDATE `+rows.table+` SET deleted_at = ?
				WHERE tenant_id = ? AND layer = ? AND deleted_at IS NULL
					AND `+rows.artifactColumn+` IN (`+strings.Join(marks, ", ")+`)`, args...); err != nil {
				return err
			}
		}
	}
	return nil
}

// PutManifestWithVectorPending commits the manifest and the §4.7.2 vector
// outbox row in a single transaction, so a crash never leaves a stored
// artifact without a queued embedding. The pending row is written only when
// the manifest is newly inserted; an idempotent re-ingest (same hash) commits
// the manifest no-op without re-queuing, and a differing hash rolls back with
// ErrImmutableViolation.
func (s *SQLite) PutManifestWithVectorPending(ctx context.Context, rec ManifestRecord, pending VectorPending, claim string, events ...EventRecord) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if claim != "" {
		if err := sqliteLockClaim(ctx, tx, rec.TenantID, rec.Layer, claim); err != nil {
			return err
		}
	}
	if err := sqlitePlaceManifest(ctx, tx, rec, &pending, events); err != nil {
		return err
	}
	return tx.Commit()
}

// sqliteDueVectorPending reads the outbox rows due at a bound, oldest first.
// It compares the fixed-width form of next_retry_at, which
// idx_vector_pending_due indexes, so a drain pass reads the due rows rather
// than the whole table.
var sqliteDueVectorPending = `
		SELECT tenant_id, artifact_id, version, layer, text, enqueued_at, attempts, next_retry_at, last_error, enqueue_id
		FROM vector_pending
		WHERE ` + timeKey(`?`, "next_retry_at") + ` <= ?
		ORDER BY ` + timeKey(`?`, "enqueued_at") + ` ASC
		LIMIT ?`

// ListVectorPending returns up to limit eligible outbox rows, oldest first.
func (s *SQLite) ListVectorPending(ctx context.Context, limit int, now time.Time) ([]VectorPending, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, sqliteDueVectorPending, timeBound(`?`, now), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []VectorPending
	for rows.Next() {
		var p VectorPending
		var text []byte
		var enqueued, nextRetry string
		if err := rows.Scan(&p.TenantID, &p.ArtifactID, &p.Version, &p.Layer, &text,
			&enqueued, &p.Attempts, &nextRetry, &p.LastError, &p.EnqueueID); err != nil {
			return nil, err
		}
		p.Text = string(text)
		p.EnqueuedAt, _ = time.Parse(time.RFC3339Nano, enqueued)
		p.NextRetryAt, _ = time.Parse(time.RFC3339Nano, nextRetry)
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListVectorPendingKeys returns the key of every outbox row of tenantID.
func (s *SQLite) ListVectorPendingKeys(ctx context.Context, tenantID string) ([]VectorPendingKey, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT layer, artifact_id, version FROM vector_pending WHERE tenant_id = ?`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanVectorPendingKeys(rows)
}

// scanVectorPendingKeys reads (layer, artifact_id, version) rows, which the
// SQLite and Postgres outbox key listings both select.
func scanVectorPendingKeys(rows *sql.Rows) ([]VectorPendingKey, error) {
	var out []VectorPendingKey
	for rows.Next() {
		var k VectorPendingKey
		if err := rows.Scan(&k.Layer, &k.ArtifactID, &k.Version); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// MarkVectorPendingDone removes a drained outbox row.
func (s *SQLite) MarkVectorPendingDone(ctx context.Context, tenantID, layerID, artifactID, version, enqueueID string) error {
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM vector_pending
		WHERE tenant_id = ? AND layer = ? AND artifact_id = ? AND version = ? AND enqueue_id = ?`,
		tenantID, layerID, artifactID, version, enqueueID)
	return err
}

// MarkVectorPendingRetry records a failed drain attempt with backoff.
func (s *SQLite) MarkVectorPendingRetry(ctx context.Context, tenantID, layerID, artifactID, version string, nextRetryAt time.Time, errMsg string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE vector_pending
		SET attempts = attempts + 1, next_retry_at = ?, last_error = ?, held = 0
		WHERE tenant_id = ? AND layer = ? AND artifact_id = ? AND version = ?`,
		nextRetryAt.UTC().Format(time.RFC3339Nano), errMsg, tenantID, layerID, artifactID, version)
	return err
}

// MarkVectorPendingHeld records that the drain held the row for an
// unregistered layer.
//
// Spec: §4.7
func (s *SQLite) MarkVectorPendingHeld(ctx context.Context, tenantID, layerID, artifactID, version string, nextRetryAt time.Time, reason string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE vector_pending
		SET attempts = attempts + 1, next_retry_at = ?, last_error = ?, held = 1
		WHERE tenant_id = ? AND layer = ? AND artifact_id = ? AND version = ?`,
		nextRetryAt.UTC().Format(time.RFC3339Nano), reason, tenantID, layerID, artifactID, version)
	return err
}

// VectorOutboxStats returns the outbox depth and oldest enqueue time.
func (s *SQLite) VectorOutboxStats(ctx context.Context) (int, time.Time, error) {
	var depth int
	var oldest sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*), MIN(enqueued_at) FROM vector_pending WHERE held = 0`).Scan(&depth, &oldest)
	if err != nil {
		return 0, time.Time{}, err
	}
	var t time.Time
	if oldest.Valid {
		t, _ = time.Parse(time.RFC3339Nano, oldest.String)
	}
	return depth, t, nil
}

// GetManifest returns the manifest or ErrNotFound.
func (s *SQLite) GetManifest(ctx context.Context, tenantID, layerID, artifactID, version string) (ManifestRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT tenant_id, artifact_id, version, content_hash, type, description,
		       tags, sensitivity, layer, deprecated, ingested_at, frontmatter, body, skill_raw,
		       signature, search_visibility, resources, deprecated_at, deleted_at, package_digest,
		       attestation_outcome, attestation_failure, attestation_evaluated_at
		FROM manifests
		WHERE tenant_id = ? AND layer = ? AND artifact_id = ? AND version = ? AND deleted_at IS NULL AND `+manifestLayerLive,
		tenantID, layerID, artifactID, version)
	rec, err := scanManifest(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ManifestRecord{}, ErrNotFound
	}
	return rec, err
}

// RehashManifest rewrites one row's content hash and signature under the
// compare-and-swap the Store interface documents. It carries no deleted_at
// condition, because the §13.4 migration rewrites a soft-deleted row a
// restore would bring back.
func (s *SQLite) RehashManifest(ctx context.Context, tenantID, layerID, artifactID, version, oldHash, oldSignature, newHash, signature string) error {
	stmt := `
		UPDATE manifests SET content_hash = ?, signature = ?
		WHERE tenant_id = ? AND layer = ? AND artifact_id = ? AND version = ?
		  AND content_hash = ? AND signature = ?`
	res, err := s.db.ExecContext(ctx, stmt,
		newHash, signature, tenantID, layerID, artifactID, version, oldHash, oldSignature)
	if err != nil {
		return fmt.Errorf("store: rehash %s/%s@%s: %w", tenantID, artifactID, version, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: rehash %s/%s@%s: %w", tenantID, artifactID, version, err)
	}
	if n > 0 {
		return nil
	}
	return s.classifyConditionalMiss(ctx, "rehash", tenantID, layerID, artifactID, version)
}

// SetPackageDigest stores one row's package digest under the content-hash
// condition the Store interface documents. It carries no deleted_at
// condition, because the §13.4 fill covers a soft-deleted row a restore would
// bring back.
func (s *SQLite) SetPackageDigest(ctx context.Context, tenantID, layerID, artifactID, version, contentHash, digest string) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE manifests SET package_digest = ?
		WHERE tenant_id = ? AND layer = ? AND artifact_id = ? AND version = ? AND content_hash = ?`,
		digest, tenantID, layerID, artifactID, version, contentHash)
	changed, err := rowsChanged(res, err)
	if err != nil {
		return fmt.Errorf("store: set package digest %s/%s@%s: %w", tenantID, artifactID, version, err)
	}
	if changed {
		return nil
	}
	return s.classifyConditionalMiss(ctx, "set package digest", tenantID, layerID, artifactID, version)
}

// classifyConditionalMiss reads the row back after a conditional update of
// operation op changed nothing, to tell an absent key (ErrNotFound)
// from a stored value that no longer matches what the caller read
// (ErrImmutableViolation).
func (s *SQLite) classifyConditionalMiss(ctx context.Context, op, tenantID, layerID, artifactID, version string) error {
	var existing string
	err := s.db.QueryRowContext(ctx, `
		SELECT content_hash FROM manifests
		WHERE tenant_id = ? AND layer = ? AND artifact_id = ? AND version = ?`,
		tenantID, layerID, artifactID, version).Scan(&existing)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("store: %s %s/%s@%s: %w", op, tenantID, artifactID, version, err)
	}
	return ErrImmutableViolation
}

// DataMigrationApplied reports whether the named §13.4 stored-value rewrite
// has completed against this database.
func (s *SQLite) DataMigrationApplied(ctx context.Context, name string) (bool, error) {
	row := s.db.QueryRowContext(ctx, `SELECT 1 FROM data_migrations WHERE name = ?`, name)
	var dummy int
	err := row.Scan(&dummy)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: data migration %s: %w", name, err)
	}
	return true, nil
}

// SetDataMigrationApplied records or removes the named marker. Both
// directions are idempotent.
func (s *SQLite) SetDataMigrationApplied(ctx context.Context, name string, applied bool) error {
	var err error
	if applied {
		_, err = s.db.ExecContext(ctx, `
			INSERT OR IGNORE INTO data_migrations (name, applied_at) VALUES (?, ?)`,
			name, time.Now().UTC().Format(time.RFC3339Nano))
	} else {
		_, err = s.db.ExecContext(ctx, `DELETE FROM data_migrations WHERE name = ?`, name)
	}
	if err != nil {
		return fmt.Errorf("store: data migration %s: %w", name, err)
	}
	return nil
}

// ListManifests returns every manifest for the tenant, ordered by
// artifact ID then version (matches Memory).
func (s *SQLite) ListManifests(ctx context.Context, tenantID string) ([]ManifestRecord, error) {
	return s.listManifests(ctx, tenantID, false)
}

// ListManifestsIncludingDeleted returns the tenant's manifests without the
// §8.4 tombstone filter, so the §13.4 stored-value migration reaches the rows
// a restored layer would serve.
func (s *SQLite) ListManifestsIncludingDeleted(ctx context.Context, tenantID string) ([]ManifestRecord, error) {
	return s.listManifests(ctx, tenantID, true)
}

func (s *SQLite) listManifests(ctx context.Context, tenantID string, includeDeleted bool) ([]ManifestRecord, error) {
	return s.selectManifests(ctx, tenantID, includeDeleted, "")
}

// selectManifests returns the tenant's rows that the predicate where admits,
// with args bound after the tenant, live rows only unless includeDeleted,
// ordered by artifact ID, version, and layer.
func (s *SQLite) selectManifests(ctx context.Context, tenantID string, includeDeleted bool, where string, args ...any) ([]ManifestRecord, error) {
	tombstone := "AND deleted_at IS NULL AND " + manifestLayerLive
	if includeDeleted {
		tombstone = ""
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT tenant_id, artifact_id, version, content_hash, type, description,
		       tags, sensitivity, layer, deprecated, ingested_at, frontmatter, body, skill_raw,
		       signature, search_visibility, resources, deprecated_at, deleted_at, package_digest,
		       attestation_outcome, attestation_failure, attestation_evaluated_at
		FROM manifests
		WHERE tenant_id = ? `+where+` `+tombstone+`
		ORDER BY artifact_id ASC, version ASC, layer ASC`, append([]any{tenantID}, args...)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []ManifestRecord{}
	for rows.Next() {
		rec, err := scanManifest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// PutDomain upserts the DOMAIN.md record for a (tenant, layer, path).
func (s *SQLite) PutDomain(ctx context.Context, rec DomainRecord, claim string, events ...EventRecord) error {
	if claim == "" && len(events) == 0 {
		return sqlitePutDomain(ctx, s.db, rec)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if claim != "" {
		if err := sqliteLockClaim(ctx, tx, rec.TenantID, rec.Layer, claim); err != nil {
			return err
		}
	}
	if err := sqlitePutDomain(ctx, tx, rec); err != nil {
		return err
	}
	// Spec: §7.3.2 (Event records)
	if err := sqliteWH.insertEvents(ctx, tx, events); err != nil {
		return err
	}
	return tx.Commit()
}

// sqlitePutDomain upserts rec as a live record through ex.
func sqlitePutDomain(ctx context.Context, ex execContexter, rec DomainRecord) error {
	_, err := ex.ExecContext(ctx, `
		INSERT INTO domains (tenant_id, layer, path, raw, deleted_at)
		VALUES (?, ?, ?, ?, NULL)
		ON CONFLICT (tenant_id, layer, path) DO UPDATE SET raw = excluded.raw, deleted_at = NULL`,
		rec.TenantID, rec.Layer, rec.Path, rec.Raw)
	return err
}

// SoftDeleteDomains tombstones the live DOMAIN.md records layerID holds at
// paths, in one transaction that first checks claim with the write lock
// taken (§7.3.1 removed artifacts).
func (s *SQLite) SoftDeleteDomains(ctx context.Context, tenantID, layerID string, paths []string, at time.Time, claim string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if claim != "" {
		if err := sqliteLockClaim(ctx, tx, tenantID, layerID, claim); err != nil {
			return err
		}
	}
	stamp := at.UTC().Format(time.RFC3339Nano)
	for _, batch := range idBatches(paths, softDeleteBatchSize) {
		args := []any{stamp, tenantID, layerID}
		marks := make([]string, len(batch))
		for i, p := range batch {
			marks[i] = "?"
			args = append(args, p)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE domains SET deleted_at = ?
			WHERE tenant_id = ? AND layer = ? AND deleted_at IS NULL
				AND path IN (`+strings.Join(marks, ", ")+`)`, args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListDomains returns every domain record for the tenant, ordered by
// path then layer (matches Memory).
func (s *SQLite) ListDomains(ctx context.Context, tenantID string) ([]DomainRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT tenant_id, layer, path, raw
		FROM domains
		WHERE tenant_id = ? AND deleted_at IS NULL AND `+domainLayerLive+`
		ORDER BY path ASC, layer ASC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []DomainRecord{}
	for rows.Next() {
		var rec DomainRecord
		if err := rows.Scan(&rec.TenantID, &rec.Layer, &rec.Path, &rec.Raw); err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// PutDependency records a dependency edge. With a claim it runs in one
// transaction that first checks, with the write lock taken, that the live
// layer edge.Layer holds the claim.
func (s *SQLite) PutDependency(ctx context.Context, tenantID string, edge DependencyEdge, claim string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if claim != "" {
		if err := sqliteLockClaim(ctx, tx, tenantID, edge.Layer, claim); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO dependencies (tenant_id, from_artifact, to_artifact, kind, layer)
		VALUES (?, ?, ?, ?, ?)`,
		tenantID, edge.From, edge.To, edge.Kind, edge.Layer); err != nil {
		return err
	}
	return tx.Commit()
}

// DependentsOf returns every §4.7.3 edge whose To matches artifactID.
func (s *SQLite) DependentsOf(ctx context.Context, tenantID, artifactID string) ([]DependencyEdge, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT from_artifact, to_artifact, kind, layer
		FROM dependencies
		WHERE tenant_id = ? AND to_artifact = ? AND `+indexedEdgeKindsSQL+` AND `+servedEdgeSQL+`
		ORDER BY from_artifact, kind`,
		tenantID, artifactID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []DependencyEdge
	for rows.Next() {
		var e DependencyEdge
		if err := rows.Scan(&e.From, &e.To, &e.Kind, &e.Layer); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// DependencySources returns each distinct (target, source, layer) of the
// tenant's served §4.7.3 edges that end at one of targets (§4.7.3). It reads
// the targets in chunks of sqliteTargetChunk, so a long candidate list stays
// under the statement's variable limit. Each statement's DISTINCT covers its
// own chunk alone, so the targets are made distinct before they are chunked;
// otherwise an ID that two chunks repeat would return its rows twice.
func (s *SQLite) DependencySources(ctx context.Context, tenantID string, targets []string) ([]DependencySource, error) {
	targets = distinctTargets(targets)
	var out []DependencySource
	for start := 0; start < len(targets); start += sqliteTargetChunk {
		chunk := targets[start:min(start+sqliteTargetChunk, len(targets))]
		marks := strings.Repeat(", ?", len(chunk))[2:]
		args := make([]any, 0, len(chunk)+1)
		args = append(args, tenantID)
		for _, id := range chunk {
			args = append(args, id)
		}
		part, err := scanDependencySources(s.db.QueryContext(ctx, `
			SELECT DISTINCT to_artifact, from_artifact, layer
			FROM dependencies
			WHERE tenant_id = ? AND to_artifact IN (`+marks+`) AND `+indexedEdgeKindsSQL+` AND `+servedEdgeSQL,
			args...))
		if err != nil {
			return nil, err
		}
		out = append(out, part...)
	}
	sortDependencySources(out)
	return out, nil
}

// distinctTargets returns targets without repeats, in first-seen order. The
// Memory store matches targets through a set and Postgres reads them in one
// DISTINCT statement, so only the chunked SQLite read needs it.
func distinctTargets(targets []string) []string {
	seen := make(map[string]bool, len(targets))
	out := make([]string, 0, len(targets))
	for _, id := range targets {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// sqliteTargetChunk is the number of target IDs one DependencySources
// statement binds on SQLite, well under the default variable limit of 32766.
// It sets no observable result, so it is not operator-tunable.
const sqliteTargetChunk = 500

// GrantAdmin records an admin grant.
func (s *SQLite) GrantAdmin(ctx context.Context, g AdminGrant) error {
	granted := g.Granted
	if granted.IsZero() {
		granted = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT OR REPLACE INTO admin_grants (user_id, org_id, granted_at)
		VALUES (?, ?, ?)`,
		g.UserID, g.OrgID, granted.UTC().Format(time.RFC3339Nano))
	return err
}

// IsAdmin checks the admin grant table.
func (s *SQLite) IsAdmin(ctx context.Context, userID, orgID string) (bool, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT 1 FROM admin_grants WHERE user_id = ? AND org_id = ?`,
		userID, orgID)
	var dummy int
	err := row.Scan(&dummy)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// ListAdminGrants returns every grant for orgID, ordered by user_id.
func (s *SQLite) ListAdminGrants(ctx context.Context, orgID string) ([]AdminGrant, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT user_id, org_id, granted_at FROM admin_grants
		WHERE org_id = ? ORDER BY user_id`, orgID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []AdminGrant
	for rows.Next() {
		var g AdminGrant
		var granted string
		if err := rows.Scan(&g.UserID, &g.OrgID, &granted); err != nil {
			return nil, err
		}
		g.Granted, _ = time.Parse(time.RFC3339Nano, granted)
		out = append(out, g)
	}
	return out, rows.Err()
}

// RevokeAdmin removes the admin grant; missing rows are a no-op.
func (s *SQLite) RevokeAdmin(ctx context.Context, userID, orgID string) error {
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM admin_grants WHERE user_id = ? AND org_id = ?`,
		userID, orgID)
	return err
}

// GrantOperator records an instance-level operator grant (§4.7.1 Operator
// role). Inserting an existing identity is a no-op.
func (s *SQLite) GrantOperator(ctx context.Context, identity string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT OR IGNORE INTO operator_grants (identity, granted_at)
		VALUES (?, ?)`,
		identity, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

// IsOperator reports whether the identity holds an operator grant.
func (s *SQLite) IsOperator(ctx context.Context, identity string) (bool, error) {
	row := s.db.QueryRowContext(ctx, `SELECT 1 FROM operator_grants WHERE identity = ?`, identity)
	var dummy int
	err := row.Scan(&dummy)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// PutLayerConfig is the registration write: it inserts the row, or replaces
// the held row, live or soft-deleted, with cfg, its tombstone included. In the
// same transaction, a registration over a layer the store holds no live row
// for first tombstones every row still live under the ID, with the held
// layer's unregister time or, for an absent layer, the current time.
//
// Spec: §8.4
func (s *SQLite) PutLayerConfig(ctx context.Context, cfg LayerConfig) error {
	_, err := s.registerLayer(ctx, cfg, func(LayerConfig, bool) error { return nil })
	return err
}

// RegisterLayerConfig is the registration write of the row the operation
// read, in one transaction that holds the database's write lock.
//
// Spec: §7.3.1 (Concurrent writes of a layer), §8.4
func (s *SQLite) RegisterLayerConfig(ctx context.Context, cfg LayerConfig, read *LayerConfig, unlessLive bool) (bool, error) {
	return s.registerLayer(ctx, cfg, func(held LayerConfig, ok bool) error {
		return registrationRefusal(held, ok, read, unlessLive)
	})
}

// registerLayer is the registration write, after check accepts the row the
// store holds; it reports whether it wrote over a live row.
func (s *SQLite) registerLayer(ctx context.Context, cfg LayerConfig, check func(LayerConfig, bool) error) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	var deleted sql.NullString
	var held LayerConfig
	err = tx.QueryRowContext(ctx, `
		SELECT deleted_at, revision FROM layer_configs WHERE tenant_id = ? AND id = ?`, cfg.TenantID, cfg.ID).Scan(&deleted, &held.Revision)
	found := err == nil
	switch {
	case errors.Is(err, sql.ErrNoRows):
		deleted = sql.NullString{String: time.Now().UTC().Format(time.RFC3339Nano), Valid: true}
	case err != nil:
		return false, err
	}
	held.DeletedAt = parseNullTimeText(deleted)
	if err := check(held, found); err != nil {
		return false, err
	}
	if deleted.Valid {
		if err := sqliteTombstoneLayerRows(ctx, tx, cfg.TenantID, cfg.ID, deleted.String); err != nil {
			return false, err
		}
	}
	if err := sqlitePutLayer(ctx, tx, cfg); err != nil {
		return false, err
	}
	return found && !deleted.Valid, tx.Commit()
}

// PutLayerConfigKeepingVisibility writes cfg over the live row and keeps its
// visibility members.
func (s *SQLite) PutLayerConfigKeepingVisibility(ctx context.Context, cfg LayerConfig) error {
	return s.writeLiveLayer(ctx, cfg, layerKeepVisibilityAssignments, nil)
}

// PutDeclaredLayerConfig writes the start's declaration over the live row of
// a declared layer and keeps the row's registration time and ingest record,
// except that a declaration that changes the layer's source empties the
// reference and clears the claim.
func (s *SQLite) PutDeclaredLayerConfig(ctx context.Context, cfg LayerConfig) error {
	return s.writeLiveRow(ctx, cfg, layerDeclaredStartAssignments, sourceRuleStart, func(tx *sql.Tx, _ time.Time) error {
		return sqliteRevisionMatches(ctx, tx, cfg)
	})
}

// sqliteRevisionMatches returns ErrLayerChanged when the row of cfg's layer
// does not carry cfg's revision.
//
// Spec: §7.3.1 (Concurrent writes of a layer)
func sqliteRevisionMatches(ctx context.Context, tx *sql.Tx, cfg LayerConfig) error {
	var rev int64
	if err := tx.QueryRowContext(ctx, `
		SELECT revision FROM layer_configs WHERE tenant_id = ? AND id = ?`, cfg.TenantID, cfg.ID).Scan(&rev); err != nil {
		return err
	}
	if rev != cfg.Revision {
		return ErrLayerChanged
	}
	return nil
}

// ReorderLayerConfigs writes the orders of a reorder in one transaction that
// holds the database's write lock.
//
// Spec: §7.3.1 (Concurrent writes of a layer, Writes on an unregistered layer)
func (s *SQLite) ReorderLayerConfigs(ctx context.Context, tenantID string, orders []LayerOrderWrite) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var skipped []string
	var write []LayerOrderWrite
	for _, o := range orders {
		var created string
		var rev int64
		err := tx.QueryRowContext(ctx, `
			SELECT created_at, revision FROM layer_configs
			WHERE tenant_id = ? AND id = ? AND deleted_at IS NULL`, tenantID, o.ID).Scan(&created, &rev)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			skipped = append(skipped, o.ID)
			continue
		case err != nil:
			return nil, err
		}
		if err := reorderCheck(o, parseCreatedAtText(created), rev); err != nil {
			if errors.Is(err, ErrNotFound) {
				skipped = append(skipped, o.ID)
				continue
			}
			return nil, err
		}
		write = append(write, o)
	}
	for _, o := range write {
		if _, err := tx.ExecContext(ctx, `
			UPDATE layer_configs SET ord = ?, revision = revision + 1
			WHERE tenant_id = ? AND id = ?`, o.Order, tenantID, o.ID); err != nil {
			return nil, err
		}
	}
	return skipped, tx.Commit()
}

// writeLiveLayer writes cfg over the live row of its layer with assignments,
// in one transaction, after check accepts the row; a nil check accepts every
// live row of cfg's registration. A layer with no live row, absent or
// soft-deleted, and a live row of another registration, whose created_at
// differs from cfg's, return ErrNotFound and write nothing, so a write built
// from a row read earlier never registers an unregistered layer again and
// never writes over a later registration of the ID.
//
// Spec: §7.3.1 (Writes on an unregistered layer)
func (s *SQLite) writeLiveLayer(ctx context.Context, cfg LayerConfig, assignments string, check func(*sql.Tx) error) error {
	return s.writeLiveRow(ctx, cfg, assignments, sourceRuleUpdate, func(tx *sql.Tx, created time.Time) error {
		if !sameRegistration(created, cfg.CreatedAt) {
			return ErrNotFound
		}
		if err := sqliteRevisionMatches(ctx, tx, cfg); err != nil {
			return err
		}
		if check == nil {
			return nil
		}
		return check(tx)
	})
}

// writeLiveRow writes cfg over the live row of its layer with assignments,
// in one transaction, after accept, when not nil, accepts the row's
// created_at. The first statement takes the database's write lock on the
// live row, so no unregister or registration can commit between the check
// and the write. A layer with no live row, absent or soft-deleted, returns
// ErrNotFound and writes nothing. A write that changes the layer's source
// under rule also empties the last ingested reference and clears the claim.
//
// Spec: §7.3.1 (Writes on an unregistered layer, Patch semantics on the update body, Declared layers)
func (s *SQLite) writeLiveRow(ctx context.Context, cfg LayerConfig, assignments string, rule sourceRule, accept func(*sql.Tx, time.Time) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	live, err := rowsChanged(tx.ExecContext(ctx, `
		UPDATE layer_configs SET ingest_claim = ingest_claim
		WHERE tenant_id = ? AND id = ? AND deleted_at IS NULL`, cfg.TenantID, cfg.ID))
	if err != nil {
		return err
	}
	if !live {
		return ErrNotFound
	}
	var created string
	var held LayerConfig
	var userinfo sql.NullString
	if err := tx.QueryRowContext(ctx, `
		SELECT created_at, source_type, repo, repo_userinfo, ref FROM layer_configs WHERE tenant_id = ? AND id = ?`,
		cfg.TenantID, cfg.ID).Scan(&created, &held.SourceType, &held.Repo, &userinfo, &held.Ref); err != nil {
		return err
	}
	if accept != nil {
		if err := accept(tx, parseCreatedAtText(created)); err != nil {
			return err
		}
	}
	changed, err := liveWriteClears(held, userinfo, cfg, rule)
	if err != nil {
		return err
	}
	if changed {
		assignments += layerIngestClear
	}
	if err := sqliteUpsertLayer(ctx, tx, cfg, assignments+layerRevisionBump); err != nil {
		return err
	}
	return tx.Commit()
}

// sqlitePutLayer writes cfg through ex, a database or a transaction.
func sqlitePutLayer(ctx context.Context, ex execContexter, cfg LayerConfig) error {
	return sqliteUpsertLayer(ctx, ex, cfg, layerWriteAssignments+layerClaimClear+layerRevisionBump)
}

// sqliteUpsertLayer writes cfg through ex, updating a held row with
// assignments.
func sqliteUpsertLayer(ctx context.Context, ex execContexter, cfg LayerConfig, assignments string) error {
	// Spec: §7.3.1 (Repository credentials). The write rule runs before any
	// statement, so a config it refuses writes nothing.
	repo, userinfo, err := LayerRepoColumns(cfg)
	if err != nil {
		return err
	}
	groups, users, err := layerListColumns(cfg)
	if err != nil {
		return err
	}
	trustReqs, err := trustRequirementsColumn(cfg.TrustRequirements)
	if err != nil {
		return err
	}
	pending, err := pendingColumn(cfg.VisibilityPending)
	if err != nil {
		// pendingColumn fails only on a visibility that does not encode,
		// which booleans and strings cannot produce.
		return err
	}
	createdAt := cfg.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	// The upsert names the columns a layer write carries, so the §7.3.1 ingest
	// claim and the §4.7.11 attestation record stay as stored, on a live row
	// and on a soft-deleted one; dropping the claim would supersede a cycle in
	// flight on every layer update. Only the assignments a caller appends,
	// layerClaimClear and layerIngestClear, clear the claim.
	_, err = ex.ExecContext(ctx, `
		INSERT INTO layer_configs
			(tenant_id, id, source_type, repo, ref, root, local_path, ord,
			 user_defined, owner, public, organization, groups, users,
			 webhook_secret, last_ingested_ref, force_push_policy, git_provider, created_at, deleted_at, last_ingested_at,
			 repo_userinfo, trust_mode, trust_requirements, trust_require_types, trust_layer_root, visibility_source, visibility_pending,
			 declared)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (tenant_id, id) DO UPDATE SET `+assignments,
		cfg.TenantID, cfg.ID, cfg.SourceType, repo, cfg.Ref, cfg.Root, cfg.LocalPath,
		cfg.Order, boolToInt(cfg.UserDefined), cfg.Owner,
		boolToInt(cfg.Public), boolToInt(cfg.Organization),
		groups, users,
		cfg.WebhookSecret, cfg.LastIngestedRef, cfg.ForcePushPolicy, cfg.GitProvider,
		createdAt.UTC().Format(time.RFC3339Nano), nullTimeText(cfg.DeletedAt), nullTimeText(cfg.LastIngestedAt),
		userinfo, cfg.TrustMode, trustReqs, requireTypesColumn(cfg.TrustRequireTypes), cfg.TrustLayerRoot, cfg.VisibilitySource, pending,
		boolToInt(cfg.Declared))
	return err
}

// GetLayerConfig returns one layer config or ErrNotFound.
func (s *SQLite) GetLayerConfig(ctx context.Context, tenantID, id string) (LayerConfig, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT tenant_id, id, source_type, repo, ref, root, local_path, ord,
		       user_defined, owner, public, organization, groups, users,
		       webhook_secret, last_ingested_ref, force_push_policy, git_provider, created_at, deleted_at, last_ingested_at,
		       repo_userinfo, trust_mode, trust_requirements, trust_require_types, trust_layer_root,
		       attestation_mark, attested_commit, attestation_status, attestation_details, attestation_dropped, attestation_checked_at,
		       visibility_source, visibility_pending, declared, revision
		FROM layer_configs
		WHERE tenant_id = ? AND id = ? AND deleted_at IS NULL`, tenantID, id)
	cfg, err := scanLayerConfig(row)
	if errors.Is(err, sql.ErrNoRows) {
		return LayerConfig{}, ErrNotFound
	}
	return cfg, err
}

// ListLayerConfigs returns every layer for the tenant in Order ascending.
func (s *SQLite) ListLayerConfigs(ctx context.Context, tenantID string) ([]LayerConfig, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT tenant_id, id, source_type, repo, ref, root, local_path, ord,
		       user_defined, owner, public, organization, groups, users,
		       webhook_secret, last_ingested_ref, force_push_policy, git_provider, created_at, deleted_at, last_ingested_at,
		       repo_userinfo, trust_mode, trust_requirements, trust_require_types, trust_layer_root,
		       attestation_mark, attested_commit, attestation_status, attestation_details, attestation_dropped, attestation_checked_at,
		       visibility_source, visibility_pending, declared, revision
		FROM layer_configs WHERE tenant_id = ? AND deleted_at IS NULL
		ORDER BY ord ASC, id ASC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []LayerConfig{}
	for rows.Next() {
		cfg, err := scanLayerConfig(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, cfg)
	}
	return out, rows.Err()
}

// DeleteLayerConfig soft-deletes a layer and the artifacts ingested from
// it (§8.4): both rows get a deleted_at tombstone, hiding them from
// normal reads while keeping them recoverable for 30 days.
func (s *SQLite) DeleteLayerConfig(ctx context.Context, tenantID, id string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
		UPDATE layer_configs SET deleted_at = ?, ingest_claim = NULL
		WHERE tenant_id = ? AND id = ? AND deleted_at IS NULL`, now, tenantID, id); err != nil {
		return err
	}
	if err := sqliteTombstoneLayerRows(ctx, tx, tenantID, id, now); err != nil {
		return err
	}
	return tx.Commit()
}

// sqliteTombstoneLayerRows stamps every live row the layer contributed to the
// layerRowTables with stamp, in tx.
//
// Spec: §8.4
func sqliteTombstoneLayerRows(ctx context.Context, tx *sql.Tx, tenantID, layerID, stamp string) error {
	for _, table := range layerRowTables {
		if _, err := tx.ExecContext(ctx, `
			UPDATE `+table+` SET deleted_at = ?
			WHERE tenant_id = ? AND layer = ? AND deleted_at IS NULL`, stamp, tenantID, layerID); err != nil {
			return err
		}
	}
	return nil
}

// RestoreLayerConfig clears the soft-delete tombstone on a layer and on the
// artifacts its unregister tombstoned (§8.4 admin recovery). DeleteLayerConfig
// stamps the layer and those artifacts with one timestamp, so a row whose
// tombstone differs was removed by an earlier ingest and stays removed. The
// artifacts are cleared first, while the layer's tombstone is still readable.
//
// Spec: §7.3.1 (Removed artifacts), §8.4
func (s *SQLite) RestoreLayerConfig(ctx context.Context, tenantID, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, table := range layerRowTables {
		if _, err := tx.ExecContext(ctx, `
			UPDATE `+table+` SET deleted_at = NULL
			WHERE tenant_id = ? AND layer = ? AND deleted_at = (
				SELECT deleted_at FROM layer_configs WHERE tenant_id = ? AND id = ?)`,
			tenantID, id, tenantID, id); err != nil {
			return err
		}
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE layer_configs SET deleted_at = NULL
		WHERE tenant_id = ? AND id = ? AND deleted_at IS NOT NULL`, tenantID, id)
	changed, err := rowsChanged(res, err)
	if err != nil {
		return err
	}
	if !changed {
		return ErrNotFound
	}
	return tx.Commit()
}

// ListDeletedLayerConfigs returns the tenant's soft-deleted layers.
func (s *SQLite) ListDeletedLayerConfigs(ctx context.Context, tenantID string) ([]LayerConfig, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT tenant_id, id, source_type, repo, ref, root, local_path, ord,
		       user_defined, owner, public, organization, groups, users,
		       webhook_secret, last_ingested_ref, force_push_policy, git_provider, created_at, deleted_at, last_ingested_at,
		       repo_userinfo, trust_mode, trust_requirements, trust_require_types, trust_layer_root,
		       attestation_mark, attested_commit, attestation_status, attestation_details, attestation_dropped, attestation_checked_at,
		       visibility_source, visibility_pending, declared, revision
		FROM layer_configs WHERE tenant_id = ? AND deleted_at IS NOT NULL
		ORDER BY id ASC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []LayerConfig{}
	for rows.Next() {
		cfg, err := scanLayerConfig(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, cfg)
	}
	return out, rows.Err()
}

// parseCreatedAtText reads the created_at column of a SQLite layer row, the
// way every layer read does, so a live write compares the value a read
// returned. A value that does not parse reads as the zero time.
func parseCreatedAtText(col string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, col)
	return t
}

func scanLayerConfig(scanner rowScanner) (LayerConfig, error) {
	var cfg LayerConfig
	var userDefined, public, org int
	var repo, groups, users, createdAt, trustReqs, requireTypes string
	var deletedAt, lastIngestedAt, repoUserinfo, mark, checkedAt sql.NullString
	var details, pending string
	var declared int
	err := scanner.Scan(
		&cfg.TenantID, &cfg.ID, &cfg.SourceType,
		&repo, &cfg.Ref, &cfg.Root, &cfg.LocalPath,
		&cfg.Order, &userDefined, &cfg.Owner,
		&public, &org, &groups, &users,
		&cfg.WebhookSecret, &cfg.LastIngestedRef, &cfg.ForcePushPolicy, &cfg.GitProvider,
		&createdAt, &deletedAt, &lastIngestedAt, &repoUserinfo,
		&cfg.TrustMode, &trustReqs, &requireTypes, &cfg.TrustLayerRoot,
		&mark, &cfg.Commit, &cfg.Status, &details,
		&cfg.Dropped, &checkedAt, &cfg.VisibilitySource, &pending, &declared, &cfg.Revision)
	if err != nil {
		return LayerConfig{}, err
	}
	cfg.Declared = declared != 0
	if cfg.VisibilityPending, err = parsePending(pending); err != nil {
		return LayerConfig{}, err
	}
	if cfg.TrustRequirements, err = parseTrustRequirements(trustReqs); err != nil {
		return LayerConfig{}, err
	}
	if cfg.TrustRequireTypes, err = parseRequireTypes(requireTypes); err != nil {
		return LayerConfig{}, err
	}
	if cfg.Details, err = parseAttestationDetails(details); err != nil {
		return LayerConfig{}, err
	}
	cfg.Mark = parseNullTimeText(mark)
	cfg.CheckedAt = parseNullTimeText(checkedAt)
	cfg.Repo, cfg.RegisteredRepo = SplitLayerRepo(repo, repoUserinfo)
	cfg.UserDefined = userDefined != 0
	cfg.Public = public != 0
	cfg.Organization = org != 0
	if groups != "" {
		cfg.Groups = strings.Split(groups, layerListSeparator)
	}
	if users != "" {
		cfg.Users = strings.Split(users, layerListSeparator)
	}
	if createdAt != "" {
		cfg.CreatedAt = parseCreatedAtText(createdAt)
	}
	cfg.DeletedAt = parseNullTimeText(deletedAt)
	cfg.LastIngestedAt = parseNullTimeText(lastIngestedAt)
	return cfg, nil
}

// rowScanner is satisfied by *sql.Row and *sql.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

func scanManifest(scanner rowScanner) (ManifestRecord, error) {
	var rec ManifestRecord
	var deprecated int
	var tags string
	var ingestedAt string
	var resources []byte
	var deprecatedAt, deletedAt, evaluatedAt sql.NullString
	var failure string
	err := scanner.Scan(
		&rec.TenantID, &rec.ArtifactID, &rec.Version, &rec.ContentHash,
		&rec.Type, &rec.Description, &tags, &rec.Sensitivity, &rec.Layer,
		&deprecated, &ingestedAt, &rec.Frontmatter, &rec.Body, &rec.SkillRaw,
		&rec.Signature, &rec.SearchVisibility, &resources,
		&deprecatedAt, &deletedAt, &rec.PackageDigest,
		&rec.AttestationOutcome, &failure, &evaluatedAt)
	if err != nil {
		return ManifestRecord{}, err
	}
	if rec.AttestationFailure, err = parseFailureColumn(failure); err != nil {
		return ManifestRecord{}, err
	}
	rec.AttestationEvaluatedAt = parseNullTimeText(evaluatedAt)
	rec.Deprecated = deprecated != 0
	if tags != "" {
		rec.Tags = strings.Split(tags, "\n")
	}
	if ingestedAt != "" {
		rec.IngestedAt, _ = time.Parse(time.RFC3339Nano, ingestedAt)
	}
	rec.DeprecatedAt = parseNullTimeText(deprecatedAt)
	rec.DeletedAt = parseNullTimeText(deletedAt)
	if rec.Resources, err = UnmarshalResources(resources); err != nil {
		return ManifestRecord{}, err
	}
	return rec, nil
}

// nullTimeText renders an optional timestamp for a SQLite TEXT column:
// nil persists as NULL, a value as RFC3339Nano UTC.
func nullTimeText(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// parseNullTimeText is the inverse of nullTimeText.
func parseNullTimeText(ns sql.NullString) *time.Time {
	if !ns.Valid || ns.String == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, ns.String)
	if err != nil {
		return nil
	}
	t = t.UTC()
	return &t
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ReplaceOverlapRecords removes the records the computed copy owns, stores
// recs, and upserts the copy's computation entry in one transaction. It
// returns ErrOverlapSuperseded, changing nothing, when the copy's stored
// entry supersedes comp. The transaction's first statement is the delete, a
// write, so SQLite grants it the database's single write lock before it reads
// the entry: a concurrent call for the same copy waits under the busy timeout
// and then replaces this call's records whole, and the entry read is the
// latest committed one.
func (s *SQLite) ReplaceOverlapRecords(ctx context.Context, tenantID string, comp OverlapComputation, recs []OverlapRecord) error {
	comp, norm, err := normalizeOverlapComputation(tenantID, comp, recs)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM semantic_overlap_records WHERE tenant_id = ? AND owner_layer = ? AND owner_id = ?`,
		tenantID, comp.Layer, comp.ArtifactID); err != nil {
		return err
	}
	if superseded, err := s.overlapSupersededTx(ctx, tx, comp); err != nil || superseded {
		if err == nil {
			err = ErrOverlapSuperseded
		}
		return err
	}
	for _, r := range norm {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO semantic_overlap_records
				(tenant_id, owner_layer, owner_id, owner_version, peer_layer, peer_id, peer_version, similarity, model_id, computed_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.TenantID, r.OwnerLayer, r.Owner, r.OwnerVersion, r.PeerLayer, r.Peer, r.PeerVersion, r.Similarity, r.ModelID,
			r.ComputedAt.Format(time.RFC3339Nano)); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM semantic_overlap_computations WHERE tenant_id = ? AND layer = ? AND artifact_id = ?`,
		comp.TenantID, comp.Layer, comp.ArtifactID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO semantic_overlap_computations
			(tenant_id, layer, artifact_id, version, model_id, computed_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		comp.TenantID, comp.Layer, comp.ArtifactID, comp.Version, comp.ModelID, comp.ComputedAt.Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return tx.Commit()
}

// overlapSupersededTx reports whether the computation entry stored for
// comp's copy supersedes comp, reading it inside tx.
func (s *SQLite) overlapSupersededTx(ctx context.Context, tx *sql.Tx, comp OverlapComputation) (bool, error) {
	var prev OverlapComputation
	var at string
	err := tx.QueryRowContext(ctx, `
		SELECT version, computed_at FROM semantic_overlap_computations
		WHERE tenant_id = ? AND layer = ? AND artifact_id = ?`, comp.TenantID, comp.Layer, comp.ArtifactID).Scan(&prev.Version, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if prev.ComputedAt, err = time.Parse(time.RFC3339Nano, at); err != nil {
		return false, fmt.Errorf("store: parse overlap computed_at %q: %w", at, err)
	}
	return supersededBy(prev, comp), nil
}

// ListOverlapRecords returns the tenant's records ordered by owner, peer,
// and their layers.
func (s *SQLite) ListOverlapRecords(ctx context.Context, tenantID string) ([]OverlapRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT tenant_id, owner_layer, owner_id, owner_version, peer_layer, peer_id, peer_version, similarity, model_id, computed_at
		FROM semantic_overlap_records
		WHERE tenant_id = ?
		ORDER BY owner_id, peer_id, owner_layer, peer_layer`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []OverlapRecord{}
	for rows.Next() {
		var r OverlapRecord
		var at string
		if err := rows.Scan(&r.TenantID, &r.OwnerLayer, &r.Owner, &r.OwnerVersion, &r.PeerLayer, &r.Peer, &r.PeerVersion, &r.Similarity, &r.ModelID, &at); err != nil {
			return nil, err
		}
		if r.ComputedAt, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, fmt.Errorf("store: parse overlap computed_at %q: %w", at, err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListOverlapComputations returns the tenant's computation entries ordered by
// artifact and layer.
func (s *SQLite) ListOverlapComputations(ctx context.Context, tenantID string) ([]OverlapComputation, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT tenant_id, layer, artifact_id, version, model_id, computed_at
		FROM semantic_overlap_computations
		WHERE tenant_id = ?
		ORDER BY artifact_id, layer`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []OverlapComputation{}
	for rows.Next() {
		var c OverlapComputation
		var at string
		if err := rows.Scan(&c.TenantID, &c.Layer, &c.ArtifactID, &c.Version, &c.ModelID, &at); err != nil {
			return nil, err
		}
		if c.ComputedAt, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, fmt.Errorf("store: parse overlap computation computed_at %q: %w", at, err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DeleteOverlapArtifacts removes the records owned by and the computation
// entries of each named copy in one transaction.
func (s *SQLite) DeleteOverlapArtifacts(ctx context.Context, tenantID string, copies []OverlapCopy) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, c := range copies {
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM semantic_overlap_records WHERE tenant_id = ? AND owner_layer = ? AND owner_id = ?`,
			tenantID, c.Layer, c.ArtifactID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM semantic_overlap_computations WHERE tenant_id = ? AND layer = ? AND artifact_id = ?`,
			tenantID, c.Layer, c.ArtifactID); err != nil {
			return err
		}
	}
	return tx.Commit()
}
