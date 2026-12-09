package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lib/pq"

	"github.com/lennylabs/podium/pkg/outbound"
)

// Postgres is a Store implementation backed by Postgres via lib/pq.
// Used by the standard deployment per spec §13.10. The conformance
// suite (pkg/store/storetest) covers the same contract that Memory
// and SQLite satisfy; Postgres-specific tests gate on the
// PODIUM_POSTGRES_DSN env var so CI can run with or without a
// database.
//
// spec: §4.7.1 — tenancy isolation is schema-per-org. Each org's tables
// (manifests, domains, dependencies, admin_grants, layer_configs) live in a
// dedicated "org_<id>" schema, so a query for one org cannot reach another
// org's rows even with a forged WHERE clause, and dropping an org is a single
// DROP SCHEMA CASCADE. The cross-org "shared infrastructure metadata" tables
// (the tenants registry and the vector outbox) stay in public and carry
// row-level security policies keyed on the org id.
type Postgres struct {
	db *sql.DB
	keyFaultHook

	// mu guards provisioned. ensureOrg holds it across the per-org schema
	// provisioning so a fresh org's tables are created exactly once.
	mu sync.Mutex
	// provisioned records org ids whose schema and tables this process has
	// already created, so the per-call routing skips the idempotent DDL after
	// the first write for an org.
	provisioned map[string]bool
	// newAtOpen records that the database held no manifest row and no
	// data-migration record when it was opened (§8.6).
	newAtOpen bool
}

// orgIDPattern is the allowlist an org id must match before it is interpolated
// into a schema identifier, where bind parameters are not allowed. Org ids are
// UUIDs (§4.7.1) and tenant ids in the conformance suite are short slugs; both
// fit [A-Za-z0-9._-]. Rejecting anything else (notably a double quote that
// could break out of the quoted identifier) keeps the schema name injection-safe.
var orgIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,54}$`)

// quoteIdent renders name as a double-quoted Postgres identifier, doubling any
// embedded quote.
func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// orgSchemaIdent maps an org id to the quoted identifier of the schema that
// holds that org's tables (§4.7.1 schema-per-org). It validates the id against
// orgIDPattern first because the name lands in a DDL identifier position.
func orgSchemaIdent(orgID string) (string, error) {
	if !orgIDPattern.MatchString(orgID) {
		return "", fmt.Errorf("store: invalid org id %q for schema isolation", orgID)
	}
	return quoteIdent("org_" + orgID), nil
}

// orgTableStmts create the per-org tables inside the current search_path
// (the org schema). They carry the tenant_id column and tenant-scoped WHERE
// clauses unchanged from the flat layout, so the schema boundary is an
// additional physical isolation on top of the existing key scoping rather than
// a rewrite of every query.
var orgTableStmts = append([]string{
	// Spec: §13.4 (Key migrations) — a manifest row is keyed by its layer
	// after the tenant.
	`CREATE TABLE IF NOT EXISTS manifests (
		tenant_id TEXT NOT NULL,
		artifact_id TEXT NOT NULL,
		version TEXT NOT NULL,
		content_hash TEXT NOT NULL,
		type TEXT NOT NULL,
		description TEXT NOT NULL DEFAULT '',
		tags TEXT NOT NULL DEFAULT '',
		sensitivity TEXT NOT NULL DEFAULT '',
		layer TEXT NOT NULL DEFAULT '',
		deprecated BOOLEAN NOT NULL DEFAULT FALSE,
		ingested_at TIMESTAMPTZ NOT NULL,
		frontmatter BYTEA,
		body BYTEA,
		skill_raw BYTEA,
		signature TEXT NOT NULL DEFAULT '',
		search_visibility TEXT NOT NULL DEFAULT '',
		resources BYTEA,
		deprecated_at TIMESTAMPTZ,
		deleted_at TIMESTAMPTZ,
		package_digest TEXT NOT NULL DEFAULT '',
		attestation_outcome TEXT NOT NULL DEFAULT 'not_evaluated',
		attestation_failure TEXT NOT NULL DEFAULT '',
		attestation_evaluated_at TIMESTAMPTZ,
		PRIMARY KEY (tenant_id, layer, artifact_id, version)
	)`,
	`CREATE TABLE IF NOT EXISTS domains (
		tenant_id TEXT NOT NULL,
		layer TEXT NOT NULL,
		path TEXT NOT NULL,
		raw BYTEA,
		deleted_at TIMESTAMPTZ,
		PRIMARY KEY (tenant_id, layer, path)
	)`,
	`CREATE TABLE IF NOT EXISTS dependencies (
		tenant_id TEXT NOT NULL,
		from_artifact TEXT NOT NULL,
		to_artifact TEXT NOT NULL,
		kind TEXT NOT NULL,
		layer TEXT NOT NULL DEFAULT '',
		deleted_at TIMESTAMPTZ
	)`,
	`CREATE TABLE IF NOT EXISTS admin_grants (
		user_id TEXT NOT NULL,
		org_id TEXT NOT NULL,
		granted_at TIMESTAMPTZ NOT NULL,
		PRIMARY KEY (user_id, org_id)
	)`,
	`CREATE TABLE IF NOT EXISTS layer_configs (
		tenant_id TEXT NOT NULL,
		id TEXT NOT NULL,
		source_type TEXT NOT NULL,
		repo TEXT NOT NULL DEFAULT '',
		ref TEXT NOT NULL DEFAULT '',
		root TEXT NOT NULL DEFAULT '',
		local_path TEXT NOT NULL DEFAULT '',
		ord BIGINT NOT NULL DEFAULT 0,
		user_defined BOOLEAN NOT NULL DEFAULT FALSE,
		owner TEXT NOT NULL DEFAULT '',
		public BOOLEAN NOT NULL DEFAULT FALSE,
		organization BOOLEAN NOT NULL DEFAULT FALSE,
		groups TEXT NOT NULL DEFAULT '',
		users TEXT NOT NULL DEFAULT '',
		webhook_secret TEXT NOT NULL DEFAULT '',
		last_ingested_ref TEXT NOT NULL DEFAULT '',
		force_push_policy TEXT NOT NULL DEFAULT '',
		git_provider TEXT NOT NULL DEFAULT '',
		created_at TIMESTAMPTZ NOT NULL,
		deleted_at TIMESTAMPTZ,
		last_ingested_at TIMESTAMPTZ,
		repo_userinfo TEXT,
		ingest_claim TEXT,
		trust_mode TEXT NOT NULL DEFAULT '',
		trust_requirements TEXT NOT NULL DEFAULT '',
		trust_require_types TEXT NOT NULL DEFAULT '',
		trust_layer_root TEXT NOT NULL DEFAULT '',
		attestation_mark TIMESTAMPTZ,
		attested_commit TEXT NOT NULL DEFAULT '',
		attestation_status TEXT NOT NULL DEFAULT '',
		attestation_details TEXT NOT NULL DEFAULT '',
		attestation_dropped BIGINT NOT NULL DEFAULT 0,
		attestation_checked_at TIMESTAMPTZ,
		visibility_source TEXT NOT NULL DEFAULT '',
		visibility_pending TEXT NOT NULL DEFAULT '',
		declared BOOLEAN NOT NULL DEFAULT FALSE,
		revision BIGINT NOT NULL DEFAULT 0,
		PRIMARY KEY (tenant_id, id)
	)`,
	// §7.3.1 semantic overlap records, keyed by owner and peer, and the
	// per-artifact computation entries.
	pgOverlapRecordsTable("semantic_overlap_records"),
	pgOverlapComputationsTable("semantic_overlap_computations"),
	// §8.7 daily usage totals, one row per day, layer, artifact, client, and client
	// harness.
	`CREATE TABLE IF NOT EXISTS usage_daily (
		tenant_id TEXT NOT NULL,
		day DATE NOT NULL,
		layer TEXT NOT NULL,
		artifact_id TEXT NOT NULL,
		client_kind TEXT NOT NULL,
		harness TEXT NOT NULL,
		loads BIGINT NOT NULL DEFAULT 0,
		syncs BIGINT NOT NULL DEFAULT 0,
		search_hits BIGINT NOT NULL DEFAULT 0,
		PRIMARY KEY (tenant_id, day, layer, artifact_id, client_kind, harness)
	)`,
	// §4.7.8 daily audit-event counts, one row per tenant and UTC day, which
	// every replica adds its buffered events to.
	`CREATE TABLE IF NOT EXISTS audit_volume_daily (
		tenant_id TEXT NOT NULL,
		day DATE NOT NULL,
		events BIGINT NOT NULL DEFAULT 0,
		PRIMARY KEY (tenant_id, day)
	)`,
	domainEmbeddingsPendingTable,
}, append(attestationTableStmts("BYTEA", "TIMESTAMPTZ"), // Spec: §4.7.11 (Attestation storage)
	append(scimTableStmts("BOOLEAN", "TIMESTAMPTZ"), // Spec: §6.3.1
		webhookReceiverTable("BOOLEAN", "FALSE"))...)...) // Spec: §7.3.2

// orgIndexStmts create the per-org indexes after the org tables and the
// additive column migration (idx_manifests_tenant_layer references the layer
// column, which the migration backfills on an org schema initialized by an
// earlier binary).
var orgIndexStmts = append([]string{
	`CREATE INDEX IF NOT EXISTS idx_manifests_tenant_type
		ON manifests(tenant_id, type)`,
	`CREATE INDEX IF NOT EXISTS idx_manifests_tenant_layer
		ON manifests(tenant_id, layer)`,
	`CREATE INDEX IF NOT EXISTS idx_domains_tenant_path
		ON domains(tenant_id, path)`,
	`CREATE INDEX IF NOT EXISTS idx_deps_to
		ON dependencies(tenant_id, to_artifact)`,
	depsFromIndexStmt,
	// The §8.7 report sums one page of artifacts over the window.
	`CREATE INDEX IF NOT EXISTS idx_usage_daily_artifact
		ON usage_daily(tenant_id, artifact_id, day)`,
}, scimIndexStmts...) // Spec: §6.3.1

// sharedTableStmts create the cross-org tables in public: the tenants registry
// (§4.7.1 "shared infrastructure metadata") and the vector outbox the §4.7.2
// drain worker reconciles across orgs. They are schema-qualified so they always
// land in public regardless of the connection's search_path.
var sharedTableStmts = append([]string{
	`CREATE TABLE IF NOT EXISTS public.tenants (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		storage_quota BIGINT NOT NULL DEFAULT 0,
		search_qps_quota BIGINT NOT NULL DEFAULT 0,
		materialize_rate_quota BIGINT NOT NULL DEFAULT 0,
		audit_volume_quota BIGINT NOT NULL DEFAULT 0,
		max_user_layers BIGINT NOT NULL DEFAULT 0,
		expose_scope_preview BOOLEAN,
		active BOOLEAN NOT NULL DEFAULT TRUE,
		trust_floor_mode TEXT NOT NULL DEFAULT '',
		trust_floor_require_types TEXT NOT NULL DEFAULT '',
		trust_floor_signers TEXT NOT NULL DEFAULT ''
	)`,
	// Spec: §13.4 (Key migrations) — an outbox row is keyed by its layer
	// after the tenant.
	`CREATE TABLE IF NOT EXISTS public.vector_pending (
		tenant_id TEXT NOT NULL,
		artifact_id TEXT NOT NULL,
		version TEXT NOT NULL,
		text BYTEA NOT NULL,
		enqueued_at TIMESTAMPTZ NOT NULL,
		attempts BIGINT NOT NULL DEFAULT 0,
		next_retry_at TIMESTAMPTZ NOT NULL,
		last_error TEXT NOT NULL DEFAULT '',
		layer TEXT NOT NULL DEFAULT '',
		held BOOLEAN NOT NULL DEFAULT FALSE,
		enqueue_id TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (tenant_id, layer, artifact_id, version)
	)`,
	`CREATE TABLE IF NOT EXISTS public.operator_grants (
		identity TEXT PRIMARY KEY,
		granted_at TIMESTAMPTZ NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS public.data_migrations (
		name TEXT PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL
	)`,
	// Spec: §13.1.3 — the run claims of the background passes and the
	// deployment flags cover every tenant, so they live in public and carry
	// no row-level security.
	`CREATE TABLE IF NOT EXISTS public.background_passes (
		pass TEXT PRIMARY KEY,
		started_at TIMESTAMPTZ NOT NULL,
		holder TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS public.deployment_flags (
		name TEXT PRIMARY KEY,
		value BOOLEAN NOT NULL,
		changed_at TIMESTAMPTZ NOT NULL
	)`,
	// Spec: §13.4 (Key migrations) — the re-key work list of the managed
	// vector backends.
	pgVectorRekeyTable,
}, append([]string{rootRecordTableStmt("public.attestation_roots", "TIMESTAMPTZ")}, // Spec: §4.7.11 (Root record)
	webhookRecordTables("public.", "BYTEA")...)...) // Spec: §7.3.2

// sharedIndexStmts index the cross-org tables in public.
var sharedIndexStmts = append([]string{
	`CREATE INDEX IF NOT EXISTS idx_vector_pending_next_retry
		ON public.vector_pending(next_retry_at)`,
}, webhookRecordIndexes("public.")...) // Spec: §7.3.2

// rlsStmts enable §4.7.1 row-level security on the cross-org tables, keyed on
// the org id carried in the per-request podium.org_id setting.
//
// tenants is the org registry: it is FORCE'd so even the table owner is subject
// to the policy, and the store sets podium.org_id to the target org id around
// every tenants read and write (set_config(..., is_local := true)), so a
// session scoped to one org cannot read or write another org's registry row.
// ListTenants performs the one cross-org read by setting podium.org_id to the
// operatorListSentinel value, which the policy's USING clause admits, returning
// every row on the owner connection without a BYPASSRLS role; the WITH CHECK
// never admits the sentinel, so every write stays confined to a real org.
//
// vector_pending is the cross-org outbox: the policy is the same org_id check,
// but it is not FORCE'd so the trusted registry process (the table owner) drains
// every org's queued embeddings in one scan, while any non-owner role is still
// confined to its own org's rows.

// operatorListSentinel is the podium.org_id value ListTenants sets to read every
// tenant row past the FORCE'd policy. It is not a valid org id (orgIDPattern
// admits only UUIDs), so no tenant row carries it. The literal in the
// tenants_org_isolation policy below must match this value.
const operatorListSentinel = "*operator-list*"

var rlsStmts = []string{
	`ALTER TABLE public.tenants ENABLE ROW LEVEL SECURITY`,
	`ALTER TABLE public.tenants FORCE ROW LEVEL SECURITY`,
	// The USING clause admits the per-request org id and the operator-list
	// sentinel so ListTenants reads every row on the owner connection; the
	// WITH CHECK admits only a real org id so writes stay confined. The policy
	// is updated in place on an already-provisioned database (ALTER POLICY,
	// inside an atomic DO block) so a binary upgrade picks up the sentinel
	// without a manual step; Postgres has no CREATE OR REPLACE POLICY.
	`DO $$ BEGIN
		IF EXISTS (
			SELECT 1 FROM pg_policies
			WHERE schemaname = 'public' AND tablename = 'tenants'
			  AND policyname = 'tenants_org_isolation'
		) THEN
			ALTER POLICY tenants_org_isolation ON public.tenants
				USING (id = current_setting('podium.org_id', true)
					OR current_setting('podium.org_id', true) = '*operator-list*')
				WITH CHECK (id = current_setting('podium.org_id', true));
		ELSE
			CREATE POLICY tenants_org_isolation ON public.tenants
				USING (id = current_setting('podium.org_id', true)
					OR current_setting('podium.org_id', true) = '*operator-list*')
				WITH CHECK (id = current_setting('podium.org_id', true));
		END IF;
	END $$`,
	`ALTER TABLE public.vector_pending ENABLE ROW LEVEL SECURITY`,
	`DO $$ BEGIN
		IF NOT EXISTS (
			SELECT 1 FROM pg_policies
			WHERE schemaname = 'public' AND tablename = 'vector_pending'
			  AND policyname = 'vector_pending_org_isolation'
		) THEN
			CREATE POLICY vector_pending_org_isolation ON public.vector_pending
				USING (tenant_id = current_setting('podium.org_id', true))
				WITH CHECK (tenant_id = current_setting('podium.org_id', true));
		END IF;
	END $$`,
}

// OpenPostgres opens a connection to the database at dsn. The DSN
// follows the lib/pq form, e.g.
// "postgres://user:pass@host:5432/db?sslmode=disable". The shared schema is
// applied on every open; existing schemas are unchanged thanks to
// IF NOT EXISTS. Per-org schemas are provisioned lazily on first use.
func OpenPostgres(dsn string) (*Postgres, error) {
	db, err := outbound.Default().OpenPostgres(dsn)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	// Spec: §13.4 (Rollback floors) — the floor check reads before the
	// schema setup, so a build below the store's floor changes nothing.
	if err := refuseFloorAtOpen(db, pgFloorTableExists, "public.data_migrations"); err != nil {
		_ = db.Close()
		return nil, err
	}
	// Spec: §8.6 (Audit schema version) — newness is read before the schema
	// setup and before any record is written, so the first floor record can
	// carry the audit marker.
	newAtOpen, err := postgresNewAtOpen(db)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	p := &Postgres{db: db, provisioned: map[string]bool{}, newAtOpen: newAtOpen}
	if err := p.applySchema(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return p, nil
}

// pgFloorTableExists reports whether the table of completed data migrations
// exists, without creating it.
const pgFloorTableExists = `SELECT to_regclass('public.data_migrations') IS NOT NULL`

// Close releases the underlying database connection pool.
func (p *Postgres) Close() error { return p.db.Close() }

// DB returns the underlying *sql.DB. Test fixtures use it to inspect the
// per-org schemas; production code should not need it.
func (p *Postgres) DB() *sql.DB { return p.db }

// ReplicationLagSeconds returns the §13.2.1 observed replication lag in
// seconds. On a read replica it measures how far the replica trails the
// primary via pg_last_xact_replay_timestamp(); on a primary (no replay
// in progress) that function is NULL and the COALESCE reports 0, the
// genuine no-replica value. The /readyz body and the
// X-Podium-Read-Only-Lag-Seconds header surface this value.
func (p *Postgres) ReplicationLagSeconds(ctx context.Context) (int, error) {
	var secs int
	err := p.db.QueryRowContext(ctx,
		`SELECT COALESCE(EXTRACT(EPOCH FROM (now() - pg_last_xact_replay_timestamp()))::int, 0)`).Scan(&secs)
	if err != nil {
		return 0, err
	}
	if secs < 0 {
		secs = 0
	}
	return secs, nil
}

// applySchema creates the cross-org tables and their row-level-security
// policies. The Postgres schema mirrors the SQLite layout but uses native
// types: BYTEA for blobs, BOOLEAN for bool fields, TIMESTAMPTZ for timestamps.
// Per spec §13.4 the setup is additive: tables are created when absent and
// columns added after a table first shipped are backfilled by
// applyAdditivePostgres, so a binary upgrade migrates an existing database
// forward in place without a separate migration step. Per-org tables are
// created on demand by ensureOrg.
func (p *Postgres) applySchema() error {
	ctx := context.Background()
	conn, err := p.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("schema: %w", err)
	}
	defer func() { _ = conn.Close() }()
	// Two processes that create one table of public at once race on the
	// catalog, and Postgres refuses one of them with a unique violation of
	// pg_type, so two registries starting on a new store, such as the pods of
	// a new install, would fail one start. A session lock on a fixed key,
	// the one ensureOrg takes with the schema name, serializes the setup;
	// the second process waits and finds every table in place.
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(hashtext('podium.provision'), hashtext('public'))`); err != nil {
		return fmt.Errorf("schema: lock the public setup: %w", err)
	}
	defer func() {
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtext('podium.provision'), hashtext('public'))`)
	}()
	return applySharedSchema(ctx, conn)
}

// applySharedSchema runs the public setup statements on ex: the shared
// tables, their additive columns, their indexes, and their row-level
// security.
func applySharedSchema(ctx context.Context, ex execContexter) error {
	for _, stmt := range append(append([]string{}, sharedTableStmts...), pgChangeEventTables...) {
		if _, err := ex.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("schema: %w (statement: %s)", err, stmt)
		}
	}
	// §13.4 additive migration for the shared tables. The list also names
	// the org tables, which do not exist in public; those ALTERs are skipped
	// as undefined_table.
	if err := applyAdditivePostgresCtx(ctx, ex); err != nil {
		return err
	}
	for _, stmts := range [][]string{sharedIndexStmts, rlsStmts, pgVectorRekeyRLS, pgChangeEventIndexes, pgChangeEventRLS, webhookRLSStmts} {
		for _, stmt := range stmts {
			if _, err := ex.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("schema: %w (statement: %s)", err, stmt)
			}
		}
	}
	return nil
}

// ensureOrg provisions the per-org schema and its tables, idempotently, and
// caches success so subsequent writes for the org skip the DDL. It returns the
// quoted schema identifier for callers that route a connection at it.
func (p *Postgres) ensureOrg(ctx context.Context, orgID string) (string, error) {
	ident, err := orgSchemaIdent(orgID)
	if err != nil {
		return "", err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.provisioned[orgID] {
		return ident, nil
	}
	conn, err := p.db.Conn(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }()
	// A session lock keyed on the schema serializes two processes that
	// provision it at once, through the additive columns and the indexes,
	// which run outside the transaction; the second finds everything in
	// place.
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(hashtext('podium.provision'), hashtext($1))`, ident); err != nil {
		return "", fmt.Errorf("provision org schema %s: %w", ident, err)
	}
	defer func() {
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtext('podium.provision'), hashtext($1))`, ident)
	}()
	if err := provisionOrgSchema(ctx, conn, ident, orgID); err != nil {
		return "", err
	}
	// Org tables resolve to the org schema (first on the path); shared tables
	// referenced by the additive migration resolve to public.
	if _, err := conn.ExecContext(ctx, `SET search_path TO `+ident+`, public`); err != nil {
		return "", err
	}
	if err := applyAdditivePostgresCtx(ctx, conn); err != nil {
		return "", err
	}
	for _, stmt := range orgIndexStmts {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return "", fmt.Errorf("provision org index: %w (statement: %s)", err, stmt)
		}
	}
	p.provisioned[orgID] = true
	return ident, nil
}

// provisionOrgSchema creates the org schema and its tables in one
// transaction, so no other process sees the schema without its tables. A
// schema this transaction creates holds every keyed table in the form every
// key migration leaves, the per-layer key with no transitional index, so the
// transaction writes the record of the schema's part of each key migration.
//
// Spec: §8.4, §13.4 (Key migrations)
func provisionOrgSchema(ctx context.Context, conn *sql.Conn, ident, orgID string) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var existed bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regnamespace($1) IS NOT NULL`, ident).Scan(&existed); err != nil {
		return fmt.Errorf("provision org schema %s: %w", ident, err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS `+ident); err != nil {
		return fmt.Errorf("provision org schema %s: %w", ident, err)
	}
	if _, err := tx.ExecContext(ctx, `SET LOCAL search_path TO `+ident+`, public`); err != nil {
		return err
	}
	stmts := orgTableStmts
	if !existed {
		stmts = append(append([]string{}, orgTableStmts...), depsFromIndexStmt)
	}
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("provision org table: %w (statement: %s)", err, stmt)
		}
	}
	// A new schema holds no manifest row, so the tenant's vector-keys-1
	// part has no vector to move and no entry to capture.
	for _, migration := range knownKeyMigrations {
		if existed {
			break
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO public.data_migrations (name, applied_at) VALUES ($1, $2) ON CONFLICT (name) DO NOTHING`,
			migration+"/"+orgID, recordStamp()); err != nil {
			return fmt.Errorf("provision org schema %s: record %s: %w", ident, migration, err)
		}
	}
	return tx.Commit()
}

// org returns a pooled connection pinned to the org's schema for the duration
// of one store call, plus a release func the caller defers. The org schema is
// first on the search_path so the unqualified org-table queries resolve to it;
// public is second so a shared table (vector_pending) still resolves. The
// schema and tables are provisioned on first use.
func (p *Postgres) org(ctx context.Context, orgID string) (*sql.Conn, func(), error) {
	ident, err := p.ensureOrg(ctx, orgID)
	if err != nil {
		return nil, nil, err
	}
	conn, err := p.db.Conn(ctx)
	if err != nil {
		return nil, nil, err
	}
	if _, err := conn.ExecContext(ctx, `SET search_path TO `+ident+`, public`); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return conn, func() { _ = conn.Close() }, nil
}

// listOrgSchemas returns the quoted identifiers of every provisioned org schema,
// for the cross-org maintenance scans (deprecated-version purge, layer-deletion
// purge) that operate over all orgs.
func (p *Postgres) listOrgSchemas(ctx context.Context) ([]string, error) {
	rows, err := p.db.QueryContext(ctx,
		`SELECT nspname FROM pg_namespace WHERE nspname LIKE 'org\_%' ESCAPE '\'`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var idents []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		idents = append(idents, quoteIdent(name))
	}
	return idents, rows.Err()
}

// DropOrg removes an org's schema (and every table in it) and its registry row,
// giving the §4.7.1 clean drop-org semantics ("schema-per-org gives clean
// drop-org semantics"). The DROP SCHEMA CASCADE removes exactly one org's data
// and leaves every other org untouched.
func (p *Postgres) DropOrg(ctx context.Context, orgID string) error {
	ident, err := orgSchemaIdent(orgID)
	if err != nil {
		return err
	}
	if _, err := p.db.ExecContext(ctx, `DROP SCHEMA IF EXISTS `+ident+` CASCADE`); err != nil {
		return fmt.Errorf("drop org schema %s: %w", ident, err)
	}
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('podium.org_id', $1, true)`, orgID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM public.tenants WHERE id = $1`, orgID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM public.vector_pending WHERE tenant_id = $1`, orgID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM public.vector_rekey WHERE tenant_id = $1`, orgID); err != nil {
		return err
	}
	// Spec: §7.3.2, §4.7.1 — the org's webhook event and delivery records
	// leave with it, so no replica expands or claims a record of an org
	// that no longer exists, which would provision its schema again.
	for _, table := range []string{"public.webhook_events", "public.webhook_deliveries"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE tenant_id = $1`, orgID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	p.mu.Lock()
	delete(p.provisioned, orgID)
	p.mu.Unlock()
	return nil
}

// ResetForTest drops every org schema, truncates the shared tables, and clears
// the provisioning cache so a test fixture can start from an empty database
// while reusing the connection pool. Test-support only.
func (p *Postgres) ResetForTest(ctx context.Context) error {
	idents, err := p.listOrgSchemas(ctx)
	if err != nil {
		return err
	}
	for _, ident := range idents {
		if _, err := p.db.ExecContext(ctx, `DROP SCHEMA IF EXISTS `+ident+` CASCADE`); err != nil {
			return err
		}
	}
	if _, err := p.db.ExecContext(ctx,
		`TRUNCATE public.tenants, public.vector_pending, public.vector_rekey, public.data_migrations, public.change_events, public.change_event_floor, public.webhook_events, public.webhook_deliveries RESTART IDENTITY`); err != nil {
		return err
	}
	p.mu.Lock()
	p.provisioned = map[string]bool{}
	p.mu.Unlock()
	return nil
}

// CreateTenant inserts a new tenant. Inserting an existing tenant ID
// is a no-op (matches Memory and SQLite). It provisions the org's schema first
// (§4.7.1) and writes the registry row under the per-request podium.org_id so
// the row passes the row-level-security WITH CHECK.
func (p *Postgres) CreateTenant(ctx context.Context, t Tenant) error {
	if err := checkTenantFloor(t); err != nil {
		return err
	}
	ident, err := p.ensureOrg(ctx, t.ID)
	if err != nil {
		return err
	}
	// Spec: §13.4 (Key migrations) — a schema that an earlier failed creation
	// left in the old form is migrated before the tenant's records are
	// written, so a part that fails or refuses leaves no tenant.
	if err := p.runTenantKeyParts(ctx, ident, t.ID); err != nil {
		return err
	}
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('podium.org_id', $1, true)`, t.ID); err != nil {
		return err
	}
	fm, ft, fs := floorColumns(t.TrustFloor)
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO public.tenants
			(id, name, storage_quota, search_qps_quota, materialize_rate_quota, audit_volume_quota, max_user_layers, expose_scope_preview,
			 trust_floor_mode, trust_floor_require_types, trust_floor_signers)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		ON CONFLICT (id) DO NOTHING`,
		t.ID, t.Name,
		t.Quota.StorageBytes, t.Quota.SearchQPS,
		t.Quota.MaterializeRate, t.Quota.AuditVolumePerDay, t.Quota.MaxUserLayers,
		nullBoolFromPtr(t.ExposeScopePreview), fm, ft, fs); err != nil {
		return err
	}
	return tx.Commit()
}

// GetTenant returns the tenant or ErrTenantNotFound. The read runs under the
// per-request podium.org_id so the row-level-security policy on the tenants
// registry returns only this org's row (§4.7.1).
func (p *Postgres) GetTenant(ctx context.Context, id string) (Tenant, error) {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return Tenant{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('podium.org_id', $1, true)`, id); err != nil {
		return Tenant{}, err
	}
	row := tx.QueryRowContext(ctx, `
		SELECT `+tenantColumns+`
		FROM public.tenants WHERE id = $1`, id)
	t, err := scanTenant(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Tenant{}, ErrTenantNotFound
	}
	if err != nil {
		return Tenant{}, err
	}
	if err := tx.Commit(); err != nil {
		return Tenant{}, err
	}
	return t, nil
}

// ListTenants returns every provisioned tenant, ordered by ID. It is the only
// cross-org tenant read: public.tenants is FORCE'd, so the read runs on the
// owner connection with podium.org_id set to operatorListSentinel, which the
// policy's USING clause admits, returning every row without a BYPASSRLS role
// (§7.3.3).
func (p *Postgres) ListTenants(ctx context.Context) ([]Tenant, error) {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('podium.org_id', $1, true)`, operatorListSentinel); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT `+tenantColumns+`
		FROM public.tenants ORDER BY id`)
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
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// UpdateTenant writes a tenant's mutable configuration (Quota,
// ExposeScopePreview, active, the trust floor), preserving the ID and name.
// It runs under the
// per-request podium.org_id so the row-level-security WITH CHECK passes. An
// unknown ID returns ErrTenantNotFound.
func (p *Postgres) UpdateTenant(ctx context.Context, t Tenant) error {
	return p.updateTenant(ctx, t, nil)
}

// UpdateTenantIf writes t only while the stored mutable record equals
// expect's, in one conditional statement.
//
// Spec: §7.3.3
func (p *Postgres) UpdateTenantIf(ctx context.Context, t Tenant, expect Tenant) error {
	return p.updateTenant(ctx, t, &expect)
}

// updateTenant writes t's mutable record under the per-request
// podium.org_id, conditional on expect's when it is not nil. The condition
// compares decoded values: the row is read with SELECT ... FOR UPDATE and
// decoded in the write's transaction, so a floor column that decodes to the
// record the caller read matches whatever its stored text. An absent tenant
// is ErrTenantNotFound and a changed record ErrTenantChanged.
func (p *Postgres) updateTenant(ctx context.Context, t Tenant, expect *Tenant) error {
	if err := checkTenantFloor(t); err != nil {
		return err
	}
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('podium.org_id', $1, true)`, t.ID); err != nil {
		return err
	}
	if expect != nil {
		held, err := scanTenant(tx.QueryRowContext(ctx, `SELECT `+tenantColumns+` FROM public.tenants WHERE id = $1 FOR UPDATE`, t.ID))
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return ErrTenantNotFound
		case err != nil:
			return err
		case !sameMutableTenant(held, *expect):
			return ErrTenantChanged
		}
	}
	fm, ft, fs := floorColumns(t.TrustFloor)
	res, err := tx.ExecContext(ctx, `
		UPDATE public.tenants SET
			storage_quota = $2, search_qps_quota = $3, materialize_rate_quota = $4,
			audit_volume_quota = $5, max_user_layers = $6, expose_scope_preview = $7, active = $8,
			trust_floor_mode = $9, trust_floor_require_types = $10, trust_floor_signers = $11
		WHERE id = $1`,
		t.ID,
		t.Quota.StorageBytes, t.Quota.SearchQPS, t.Quota.MaterializeRate,
		t.Quota.AuditVolumePerDay, t.Quota.MaxUserLayers, nullBoolFromPtr(t.ExposeScopePreview), t.Active,
		fm, ft, fs)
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
	return tx.Commit()
}

// DeactivateTenant sets a tenant's active flag false without deleting its data.
// An unknown ID returns ErrTenantNotFound.
func (p *Postgres) DeactivateTenant(ctx context.Context, id string) error {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('podium.org_id', $1, true)`, id); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE public.tenants SET active = FALSE WHERE id = $1`, id)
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
	return tx.Commit()
}

// GrantOperator records an instance-level operator grant (§4.7.1 Operator role)
// in the cross-org public.operator_grants table. That table carries no org_id
// and no row-level-security policy; the registry reads and writes it on the
// owner connection. Inserting an existing identity is a no-op.
func (p *Postgres) GrantOperator(ctx context.Context, identity string) error {
	_, err := p.db.ExecContext(ctx, `
		INSERT INTO public.operator_grants (identity, granted_at)
		VALUES ($1, $2)
		ON CONFLICT (identity) DO NOTHING`,
		identity, time.Now().UTC())
	return err
}

// IsOperator reports whether the identity holds an operator grant.
func (p *Postgres) IsOperator(ctx context.Context, identity string) (bool, error) {
	row := p.db.QueryRowContext(ctx, `SELECT 1 FROM public.operator_grants WHERE identity = $1`, identity)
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

// PutManifest enforces the §4.7 immutability invariant: the same
// (tenant, id, version) with a different content hash is rejected with
// ErrImmutableViolation; the same content hash is an idempotent no-op.
//
// spec: §4.7 — the invariant must hold under concurrent ingest. A
// SELECT-then-INSERT pair lets two writers both observe no row under
// READ COMMITTED and then collide on the primary key, leaking the raw
// unique-violation error. A single atomic
// INSERT ... ON CONFLICT DO NOTHING is the immutability anchor instead:
// at most one writer inserts the row, and the loser reads the stored
// hash back to classify the outcome deterministically — a differing hash
// is the conflict (ErrImmutableViolation), an identical hash is the
// idempotent retry.
func (p *Postgres) PutManifest(ctx context.Context, rec ManifestRecord) error {
	conn, release, err := p.org(ctx, rec.TenantID)
	if err != nil {
		return err
	}
	defer release()
	return postgresPlaceManifest(ctx, conn, rec, nil, nil)
}

// PutManifestClaimed puts rec as PutManifest does, in one transaction that
// first reads the live layer row rec.Layer FOR UPDATE where it holds claim,
// so an unregister, which clears the claim, cannot commit between the check
// and the put. An empty claim puts unconditionally.
//
// Spec: §7.3.1 (Removed artifacts)
func (p *Postgres) PutManifestClaimed(ctx context.Context, rec ManifestRecord, claim string, events ...EventRecord) error {
	if claim == "" && len(events) == 0 {
		return p.PutManifest(ctx, rec)
	}
	conn, release, err := p.org(ctx, rec.TenantID)
	if err != nil {
		return err
	}
	defer release()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if claim != "" {
		if err := postgresHoldsClaim(ctx, tx, rec.TenantID, rec.Layer, claim); err != nil {
			return err
		}
	}
	if err := postgresPlaceManifest(ctx, tx, rec, nil, events); err != nil {
		return err
	}
	return tx.Commit()
}

// postgresPlaceManifest is the put PutManifest and PutManifestWithVectorPending
// share, run on ex, a connection or a transaction whose
// search path is the tenant's schema. It inserts rec, restores a tombstoned
// row of rec's layer with rec's hash, or classifies the row that holds the
// key. With pending set, it writes the public outbox row when it inserted or
// restored the manifest, and not on an idempotent put.
func postgresPlaceManifest(ctx context.Context, ex sqlExec, rec ManifestRecord, pending *VectorPending, events []EventRecord) error {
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
			 tags, sensitivity, layer, deprecated, ingested_at, frontmatter, body,
			 signature, search_visibility, resources, deprecated_at, deleted_at, skill_raw, package_digest,
			 attestation_outcome, attestation_failure, attestation_evaluated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23)
		ON CONFLICT DO NOTHING`,
		rec.TenantID, rec.ArtifactID, rec.Version, rec.ContentHash,
		rec.Type, rec.Description,
		strings.Join(rec.Tags, "\n"),
		rec.Sensitivity, rec.Layer,
		rec.Deprecated, ingestedAt.UTC(),
		rec.Frontmatter, rec.Body,
		rec.Signature, rec.SearchVisibility, resources,
		nullTimePG(rec.DeprecatedAt), nullTimePG(rec.DeletedAt), rec.SkillRaw, rec.PackageDigest,
		rec.AttestationOutcome, failure, nullTimePG(rec.AttestationEvaluatedAt))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	written := n > 0
	if !written {
		if written, err = postgresRevive(ctx, ex, rec, ingestedAt, resources, failure); err != nil {
			return err
		}
	}
	if !written {
		// The row already existed (a prior ingest, or the winner of a
		// concurrent race). Read the stored hash back to classify.
		var existing string
		err = ex.QueryRowContext(ctx, `
			SELECT content_hash FROM manifests
			WHERE tenant_id = $1 AND layer = $2 AND artifact_id = $3 AND version = $4`,
			rec.TenantID, rec.Layer, rec.ArtifactID, rec.Version).Scan(&existing)
		if err != nil {
			return err
		}
		return classifyExistingManifest(rec, existing)
	}
	// Spec: §7.3.2 (Event records) — the events of a stored or restored
	// version commit with it, and an idempotent put records none.
	if err := pgWH.insertEvents(ctx, ex, events); err != nil {
		return err
	}
	if pending == nil {
		return nil
	}
	return pgQueueVector(ctx, ex, rec, *pending)
}

// pgQueueVector writes the outbox row of rec's copy as a new row: it deletes
// the row of rec's layer, artifact, and version and inserts one. The put calls
// it only after it inserted or restored the manifest row in the same
// transaction, which holds that row, so a second put of the copy waits for
// this one and then writes nothing. The outbox row of another layer's copy of
// the version is its own row, which the write leaves.
//
// Spec: §4.7, §13.4 (Key migrations)
func pgQueueVector(ctx context.Context, ex sqlExec, rec ManifestRecord, pending VectorPending) error {
	if _, err := ex.ExecContext(ctx, `
		DELETE FROM public.vector_pending WHERE tenant_id = $1 AND layer = $2 AND artifact_id = $3 AND version = $4`,
		rec.TenantID, rec.Layer, rec.ArtifactID, rec.Version); err != nil {
		return err
	}
	_, err := ex.ExecContext(ctx, `
		INSERT INTO public.vector_pending
			(tenant_id, artifact_id, version, layer, text, enqueued_at, attempts, next_retry_at, last_error, held, enqueue_id)
		VALUES ($1, $2, $3, $4, $5, $6, 0, $7, '', FALSE, $8)`,
		rec.TenantID, rec.ArtifactID, rec.Version, rec.Layer, []byte(pending.Text),
		pending.EnqueuedAt.UTC(), pending.NextRetryAt.UTC(), newEnqueueID())
	return err
}

// postgresRevive restores the tombstoned row of rec's (layer, artifact_id,
// version) that carries rec's content hash, rewriting it as rec states it, and reports whether it did. A live row or a different hash is left for the caller to
// classify.
//
// Spec: §7.3.1 (Removed artifacts)
func postgresRevive(ctx context.Context, ex execContexter, rec ManifestRecord, ingestedAt time.Time, resources []byte, failure string) (bool, error) {
	res, err := ex.ExecContext(ctx, `
		UPDATE manifests SET
			type = $1, description = $2, tags = $3, sensitivity = $4, layer = $5, deprecated = $6,
			ingested_at = $7, frontmatter = $8, body = $9, skill_raw = $10, signature = $11,
			search_visibility = $12, resources = $13, deprecated_at = $14, package_digest = $19,
			attestation_outcome = $20, attestation_failure = $21, attestation_evaluated_at = $22, deleted_at = NULL
		WHERE tenant_id = $15 AND layer = $5 AND artifact_id = $16 AND version = $17
			AND content_hash = $18 AND deleted_at IS NOT NULL`,
		rec.Type, rec.Description, strings.Join(rec.Tags, "\n"), rec.Sensitivity, rec.Layer,
		rec.Deprecated, ingestedAt.UTC(),
		rec.Frontmatter, rec.Body, rec.SkillRaw, rec.Signature, rec.SearchVisibility, resources,
		nullTimePG(rec.DeprecatedAt),
		rec.TenantID, rec.ArtifactID, rec.Version, rec.ContentHash, rec.PackageDigest,
		rec.AttestationOutcome, failure, nullTimePG(rec.AttestationEvaluatedAt))
	return rowsChanged(res, err)
}

// SoftDeleteArtifacts tombstones the live rows layerID contributed for each
// of artifactIDs (§7.3.1 removed artifacts). It binds the IDs in batches of
// softDeleteBatchSize inside one transaction. With a claim, the transaction
// first reads the layer row FOR UPDATE where it holds the claim: the read
// waits for a concurrent claim of that row to finish, reads the row again
// after it, and then holds the row, so no later claim can land between the
// check and the tombstoning.
func (p *Postgres) SoftDeleteArtifacts(ctx context.Context, tenantID, layerID string, artifactIDs []string, at time.Time, claim string) error {
	if len(artifactIDs) == 0 && claim == "" {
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
	if claim != "" {
		if err := postgresHoldsClaim(ctx, tx, tenantID, layerID, claim); err != nil {
			return err
		}
	}
	for _, batch := range idBatches(artifactIDs, softDeleteBatchSize) {
		args := []any{at.UTC(), tenantID, layerID}
		marks := make([]string, len(batch))
		for i, id := range batch {
			args = append(args, id)
			marks[i] = fmt.Sprintf("$%d", len(args))
		}
		// Spec: §7.3.1 (Removed artifacts) — the versions and the edges they
		// recorded take one time in one transaction.
		for _, rows := range removedArtifactRows {
			if _, err := tx.ExecContext(ctx, `
				UPDATE `+rows.table+` SET deleted_at = $1
				WHERE tenant_id = $2 AND layer = $3 AND deleted_at IS NULL
					AND `+rows.artifactColumn+` IN (`+strings.Join(marks, ", ")+`)`, args...); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// postgresHoldsClaim returns ErrIngestSuperseded unless the live layer holds
// claim, locking the layer row for the rest of tx.
//
// Spec: §7.3.1 (Removed artifacts)
func postgresHoldsClaim(ctx context.Context, tx *sql.Tx, tenantID, layerID, claim string) error {
	var one int
	err := tx.QueryRowContext(ctx, `
		SELECT 1 FROM layer_configs
		WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL AND ingest_claim = $3
		FOR UPDATE`, tenantID, layerID, claim).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrIngestSuperseded
	}
	return err
}

// ClaimLayerIngest makes claim the live layer's ingest claim (§7.3.1) and
// returns the layer as stored and the claim it replaced. The old claim is
// read in the updating statement, from the row version the update locked, so
// no other claim lands between the two. A layer that is absent or
// unregistered claims nothing.
func (p *Postgres) ClaimLayerIngest(ctx context.Context, tenantID, layerID, claim string) (LayerConfig, string, error) {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return LayerConfig{}, "", err
	}
	var previous sql.NullString
	err = conn.QueryRowContext(ctx, `
		UPDATE layer_configs AS l SET ingest_claim = $1
		FROM (SELECT tenant_id, id, ingest_claim FROM layer_configs
		      WHERE tenant_id = $2 AND id = $3 AND deleted_at IS NULL FOR UPDATE) AS old
		WHERE l.tenant_id = old.tenant_id AND l.id = old.id
		RETURNING old.ingest_claim`, claim, tenantID, layerID).Scan(&previous)
	release()
	if errors.Is(err, sql.ErrNoRows) {
		return LayerConfig{}, "", ErrNotFound
	}
	if err != nil {
		return LayerConfig{}, "", err
	}
	cfg, err := p.GetLayerConfig(ctx, tenantID, layerID)
	return cfg, previous.String, err
}

// ReleaseLayerIngest puts previous back as the layer's ingest claim when the
// live layer still holds claim (§7.3.1). An empty previous stores NULL.
func (p *Postgres) ReleaseLayerIngest(ctx context.Context, tenantID, layerID, claim, previous string) error {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return err
	}
	defer release()
	_, err = conn.ExecContext(ctx, `
		UPDATE layer_configs SET ingest_claim = $1
		WHERE tenant_id = $2 AND id = $3 AND deleted_at IS NULL AND ingest_claim = $4`,
		sql.NullString{String: previous, Valid: previous != ""}, tenantID, layerID, claim)
	return err
}

// RecordLayerIngest sets the ingest reference and time of the live layer that
// holds claim (§7.3.1) with one update of those two columns.
//
// Spec: §7.3.2 (Event records) — the cycle's events commit in the same
// transaction, and a superseded cycle records none.
func (p *Postgres) RecordLayerIngest(ctx context.Context, tenantID, layerID, claim, ref string, at *time.Time, events ...EventRecord) error {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return err
	}
	defer release()
	return inTx(ctx, conn.BeginTx, func(tx *sql.Tx) error {
		recorded, err := rowsChanged(tx.ExecContext(ctx, `
			UPDATE layer_configs SET last_ingested_ref = $1, last_ingested_at = $2
			WHERE tenant_id = $3 AND id = $4 AND deleted_at IS NULL AND ingest_claim = $5`,
			ref, nullTimePG(at), tenantID, layerID, claim))
		if err != nil {
			return err
		}
		if !recorded {
			return ErrIngestSuperseded
		}
		return pgWH.insertEvents(ctx, tx, events)
	})
}

// PutManifestWithVectorPending commits the manifest and the §4.7.2 vector
// outbox row in one transaction, so a crash never leaves a stored artifact
// without a queued embedding. The pending row is written only when the
// manifest is newly inserted; an idempotent re-ingest commits the no-op
// without re-queuing, and a differing hash rolls back with
// ErrImmutableViolation. The manifest lands in the org schema; the outbox row
// in the cross-org public.vector_pending, both within the one transaction.
func (p *Postgres) PutManifestWithVectorPending(ctx context.Context, rec ManifestRecord, pending VectorPending, claim string, events ...EventRecord) error {
	conn, release, err := p.org(ctx, rec.TenantID)
	if err != nil {
		return err
	}
	defer release()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if claim != "" {
		if err := postgresHoldsClaim(ctx, tx, rec.TenantID, rec.Layer, claim); err != nil {
			return err
		}
	}
	if err := postgresPlaceManifest(ctx, tx, rec, &pending, events); err != nil {
		return err
	}
	return tx.Commit()
}

// ListVectorPending returns up to limit eligible outbox rows, oldest first.
// The outbox is the cross-org public.vector_pending, scanned by the trusted
// drain worker, so it is not routed through a single org's schema.
func (p *Postgres) ListVectorPending(ctx context.Context, limit int, now time.Time) ([]VectorPending, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := p.db.QueryContext(ctx, `
		SELECT tenant_id, artifact_id, version, layer, text, enqueued_at, attempts, next_retry_at, last_error, enqueue_id
		FROM public.vector_pending
		WHERE next_retry_at <= $1
		ORDER BY enqueued_at ASC
		LIMIT $2`, now.UTC(), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []VectorPending
	for rows.Next() {
		var pend VectorPending
		var text []byte
		if err := rows.Scan(&pend.TenantID, &pend.ArtifactID, &pend.Version, &pend.Layer, &text,
			&pend.EnqueuedAt, &pend.Attempts, &pend.NextRetryAt, &pend.LastError, &pend.EnqueueID); err != nil {
			return nil, err
		}
		pend.Text = string(text)
		out = append(out, pend)
	}
	return out, rows.Err()
}

// ListVectorPendingKeys returns the key of every outbox row of tenantID.
// The outbox is the cross-org public.vector_pending, as ListVectorPending
// reads it.
func (p *Postgres) ListVectorPendingKeys(ctx context.Context, tenantID string) ([]VectorPendingKey, error) {
	rows, err := p.db.QueryContext(ctx, `
		SELECT layer, artifact_id, version FROM public.vector_pending WHERE tenant_id = $1`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanVectorPendingKeys(rows)
}

// MarkVectorPendingDone removes a drained outbox row.
func (p *Postgres) MarkVectorPendingDone(ctx context.Context, tenantID, layerID, artifactID, version, enqueueID string) error {
	_, err := p.db.ExecContext(ctx, `
		DELETE FROM public.vector_pending
		WHERE tenant_id = $1 AND layer = $2 AND artifact_id = $3 AND version = $4 AND enqueue_id = $5`,
		tenantID, layerID, artifactID, version, enqueueID)
	return err
}

// MarkVectorPendingRetry records a failed drain attempt with backoff.
func (p *Postgres) MarkVectorPendingRetry(ctx context.Context, tenantID, layerID, artifactID, version string, nextRetryAt time.Time, errMsg string) error {
	_, err := p.db.ExecContext(ctx, `
		UPDATE public.vector_pending
		SET attempts = attempts + 1, next_retry_at = $1, last_error = $2, held = FALSE
		WHERE tenant_id = $3 AND layer = $4 AND artifact_id = $5 AND version = $6`,
		nextRetryAt.UTC(), errMsg, tenantID, layerID, artifactID, version)
	return err
}

// MarkVectorPendingHeld records that the drain held the row for an
// unregistered layer.
//
// Spec: §4.7
func (p *Postgres) MarkVectorPendingHeld(ctx context.Context, tenantID, layerID, artifactID, version string, nextRetryAt time.Time, reason string) error {
	_, err := p.db.ExecContext(ctx, `
		UPDATE public.vector_pending
		SET attempts = attempts + 1, next_retry_at = $1, last_error = $2, held = TRUE
		WHERE tenant_id = $3 AND layer = $4 AND artifact_id = $5 AND version = $6`,
		nextRetryAt.UTC(), reason, tenantID, layerID, artifactID, version)
	return err
}

// VectorOutboxStats returns the outbox depth and oldest enqueue time.
func (p *Postgres) VectorOutboxStats(ctx context.Context) (int, time.Time, error) {
	var depth int
	var oldest sql.NullTime
	err := p.db.QueryRowContext(ctx, `
		SELECT COUNT(*), MIN(enqueued_at) FROM public.vector_pending WHERE NOT held`).Scan(&depth, &oldest)
	if err != nil {
		return 0, time.Time{}, err
	}
	var t time.Time
	if oldest.Valid {
		t = oldest.Time
	}
	return depth, t, nil
}

// GetManifest returns the manifest or ErrNotFound.
func (p *Postgres) GetManifest(ctx context.Context, tenantID, layerID, artifactID, version string) (ManifestRecord, error) {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return ManifestRecord{}, err
	}
	defer release()
	row := conn.QueryRowContext(ctx, `
		SELECT tenant_id, artifact_id, version, content_hash, type, description,
		       tags, sensitivity, layer, deprecated, ingested_at, frontmatter, body,
		       signature, search_visibility, resources, deprecated_at, deleted_at, skill_raw, package_digest,
		       attestation_outcome, attestation_failure, attestation_evaluated_at
		FROM manifests
		WHERE tenant_id = $1 AND layer = $2 AND artifact_id = $3 AND version = $4 AND deleted_at IS NULL AND `+manifestLayerLive,
		tenantID, layerID, artifactID, version)
	rec, err := scanManifestPG(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ManifestRecord{}, ErrNotFound
	}
	return rec, err
}

// RehashManifest rewrites one row's content hash and signature under the
// compare-and-swap the Store interface documents. It carries no deleted_at
// condition, because the §13.4 migration rewrites a soft-deleted row a
// restore would bring back.
func (p *Postgres) RehashManifest(ctx context.Context, tenantID, layerID, artifactID, version, oldHash, oldSignature, newHash, signature string) error {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return err
	}
	defer release()
	stmt := `
		UPDATE manifests SET content_hash = $1, signature = $2
		WHERE tenant_id = $3 AND layer = $4 AND artifact_id = $5 AND version = $6
		  AND content_hash = $7 AND signature = $8`
	res, err := conn.ExecContext(ctx, stmt,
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
	// Read the row back to tell an absent key from a stored value that no
	// longer matches what the caller read.
	var existing string
	err = conn.QueryRowContext(ctx, `
		SELECT content_hash FROM manifests
		WHERE tenant_id = $1 AND layer = $2 AND artifact_id = $3 AND version = $4`,
		tenantID, layerID, artifactID, version).Scan(&existing)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("store: rehash %s/%s@%s: %w", tenantID, artifactID, version, err)
	}
	return ErrImmutableViolation
}

// SetPackageDigest stores one row's package digest under the content-hash
// condition the Store interface documents. It carries no deleted_at
// condition, because the §13.4 fill covers a soft-deleted row a restore would
// bring back.
func (p *Postgres) SetPackageDigest(ctx context.Context, tenantID, layerID, artifactID, version, contentHash, digest string) error {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return err
	}
	defer release()
	res, err := conn.ExecContext(ctx, `
		UPDATE manifests SET package_digest = $1
		WHERE tenant_id = $2 AND layer = $3 AND artifact_id = $4 AND version = $5 AND content_hash = $6`,
		digest, tenantID, layerID, artifactID, version, contentHash)
	changed, err := rowsChanged(res, err)
	if err != nil {
		return fmt.Errorf("store: set package digest %s/%s@%s: %w", tenantID, artifactID, version, err)
	}
	if changed {
		return nil
	}
	var found int
	err = conn.QueryRowContext(ctx, `
		SELECT 1 FROM manifests WHERE tenant_id = $1 AND layer = $2 AND artifact_id = $3 AND version = $4`,
		tenantID, layerID, artifactID, version).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("store: set package digest %s/%s@%s: %w", tenantID, artifactID, version, err)
	}
	return ErrImmutableViolation
}

// DataMigrationApplied reports whether the named §13.4 stored-value rewrite
// has completed against this database. The marker is store-wide, so it lives
// in public beside the other cross-org tables.
func (p *Postgres) DataMigrationApplied(ctx context.Context, name string) (bool, error) {
	row := p.db.QueryRowContext(ctx, `SELECT 1 FROM public.data_migrations WHERE name = $1`, name)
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
func (p *Postgres) SetDataMigrationApplied(ctx context.Context, name string, applied bool) error {
	var err error
	if applied {
		_, err = p.db.ExecContext(ctx, `
			INSERT INTO public.data_migrations (name, applied_at) VALUES ($1, $2)
			ON CONFLICT (name) DO NOTHING`, name, time.Now().UTC())
	} else {
		_, err = p.db.ExecContext(ctx, `DELETE FROM public.data_migrations WHERE name = $1`, name)
	}
	if err != nil {
		return fmt.Errorf("store: data migration %s: %w", name, err)
	}
	return nil
}

// ListManifests returns every manifest for the tenant, ordered by
// artifact ID then version.
func (p *Postgres) ListManifests(ctx context.Context, tenantID string) ([]ManifestRecord, error) {
	return p.listManifests(ctx, tenantID, false)
}

// ListManifestsIncludingDeleted returns the tenant's manifests without the
// §8.4 tombstone filter, so the §13.4 stored-value migration reaches the rows
// a restored layer would serve.
func (p *Postgres) ListManifestsIncludingDeleted(ctx context.Context, tenantID string) ([]ManifestRecord, error) {
	return p.listManifests(ctx, tenantID, true)
}

func (p *Postgres) listManifests(ctx context.Context, tenantID string, includeDeleted bool) ([]ManifestRecord, error) {
	return p.selectManifests(ctx, tenantID, includeDeleted, "")
}

// selectManifests returns the tenant's rows that the predicate where admits,
// with args bound from $2 on, live rows only unless includeDeleted, ordered by
// artifact ID, version, and layer in byte order.
func (p *Postgres) selectManifests(ctx context.Context, tenantID string, includeDeleted bool, where string, args ...any) ([]ManifestRecord, error) {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer release()
	tombstone := "AND deleted_at IS NULL AND " + manifestLayerLive
	if includeDeleted {
		tombstone = ""
	}
	rows, err := conn.QueryContext(ctx, `
		SELECT tenant_id, artifact_id, version, content_hash, type, description,
		       tags, sensitivity, layer, deprecated, ingested_at, frontmatter, body,
		       signature, search_visibility, resources, deprecated_at, deleted_at, skill_raw, package_digest,
		       attestation_outcome, attestation_failure, attestation_evaluated_at
		FROM manifests
		WHERE tenant_id = $1 `+where+` `+tombstone+`
		ORDER BY artifact_id ASC, version ASC, layer COLLATE "C" ASC`, append([]any{tenantID}, args...)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []ManifestRecord{}
	for rows.Next() {
		rec, err := scanManifestPG(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// PutDomain upserts the DOMAIN.md record for a (tenant, layer, path).
func (p *Postgres) PutDomain(ctx context.Context, rec DomainRecord, claim string, events ...EventRecord) error {
	conn, release, err := p.org(ctx, rec.TenantID)
	if err != nil {
		return err
	}
	defer release()
	if claim == "" && len(events) == 0 {
		return pgPutDomain(ctx, conn, rec)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if claim != "" {
		if err := postgresHoldsClaim(ctx, tx, rec.TenantID, rec.Layer, claim); err != nil {
			return err
		}
	}
	if err := pgPutDomain(ctx, tx, rec); err != nil {
		return err
	}
	// Spec: §7.3.2 (Event records)
	if err := pgWH.insertEvents(ctx, tx, events); err != nil {
		return err
	}
	return tx.Commit()
}

// pgPutDomain upserts rec as a live record through ex.
func pgPutDomain(ctx context.Context, ex execContexter, rec DomainRecord) error {
	_, err := ex.ExecContext(ctx, `
		INSERT INTO domains (tenant_id, layer, path, raw, deleted_at)
		VALUES ($1, $2, $3, $4, NULL)
		ON CONFLICT (tenant_id, layer, path) DO UPDATE SET raw = EXCLUDED.raw, deleted_at = NULL`,
		rec.TenantID, rec.Layer, rec.Path, rec.Raw)
	return err
}

// SoftDeleteDomains tombstones the live DOMAIN.md records layerID holds at
// paths, in one transaction that first reads the layer row FOR UPDATE where
// it holds claim (§7.3.1 removed artifacts).
func (p *Postgres) SoftDeleteDomains(ctx context.Context, tenantID, layerID string, paths []string, at time.Time, claim string) error {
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
	if claim != "" {
		if err := postgresHoldsClaim(ctx, tx, tenantID, layerID, claim); err != nil {
			return err
		}
	}
	for _, batch := range idBatches(paths, softDeleteBatchSize) {
		args := []any{at.UTC(), tenantID, layerID}
		marks := make([]string, len(batch))
		for i, path := range batch {
			args = append(args, path)
			marks[i] = fmt.Sprintf("$%d", len(args))
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE domains SET deleted_at = $1
			WHERE tenant_id = $2 AND layer = $3 AND deleted_at IS NULL
				AND path IN (`+strings.Join(marks, ", ")+`)`, args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListDomains returns every domain record for the tenant, ordered by
// path then layer (matches Memory and SQLite).
func (p *Postgres) ListDomains(ctx context.Context, tenantID string) ([]DomainRecord, error) {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer release()
	rows, err := conn.QueryContext(ctx, `
		SELECT tenant_id, layer, path, raw
		FROM domains
		WHERE tenant_id = $1 AND deleted_at IS NULL AND `+domainLayerLive+`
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

// PutDependency records a dependency edge.
func (p *Postgres) PutDependency(ctx context.Context, tenantID string, edge DependencyEdge, claim string) error {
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
	if claim != "" {
		if err := postgresHoldsClaim(ctx, tx, tenantID, edge.Layer, claim); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO dependencies (tenant_id, from_artifact, to_artifact, kind, layer)
		VALUES ($1, $2, $3, $4, $5)`,
		tenantID, edge.From, edge.To, edge.Kind, edge.Layer); err != nil {
		return err
	}
	return tx.Commit()
}

// DependentsOf returns every §4.7.3 edge whose To matches artifactID.
func (p *Postgres) DependentsOf(ctx context.Context, tenantID, artifactID string) ([]DependencyEdge, error) {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer release()
	rows, err := conn.QueryContext(ctx, `
		SELECT from_artifact, to_artifact, kind, layer
		FROM dependencies
		WHERE tenant_id = $1 AND to_artifact = $2 AND `+indexedEdgeKindsSQL+` AND `+servedEdgeSQL+`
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
// tenant's served §4.7.3 edges that end at one of targets (§4.7.3). The
// targets travel as one array parameter.
func (p *Postgres) DependencySources(ctx context.Context, tenantID string, targets []string) ([]DependencySource, error) {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer release()
	return scanDependencySources(conn.QueryContext(ctx, `
		SELECT DISTINCT to_artifact, from_artifact, layer
		FROM dependencies
		WHERE tenant_id = $1 AND to_artifact = ANY($2) AND `+indexedEdgeKindsSQL+` AND `+servedEdgeSQL,
		tenantID, pq.Array(targets)))
}

// GrantAdmin records an admin grant.
func (p *Postgres) GrantAdmin(ctx context.Context, g AdminGrant) error {
	granted := g.Granted
	if granted.IsZero() {
		granted = time.Now().UTC()
	}
	conn, release, err := p.org(ctx, g.OrgID)
	if err != nil {
		return err
	}
	defer release()
	_, err = conn.ExecContext(ctx, `
		INSERT INTO admin_grants (user_id, org_id, granted_at)
		VALUES ($1, $2, $3)
		ON CONFLICT (user_id, org_id) DO UPDATE SET granted_at = EXCLUDED.granted_at`,
		g.UserID, g.OrgID, granted.UTC())
	return err
}

// IsAdmin checks the admin grant table.
func (p *Postgres) IsAdmin(ctx context.Context, userID, orgID string) (bool, error) {
	conn, release, err := p.org(ctx, orgID)
	if err != nil {
		return false, err
	}
	defer release()
	row := conn.QueryRowContext(ctx, `
		SELECT 1 FROM admin_grants WHERE user_id = $1 AND org_id = $2`,
		userID, orgID)
	var dummy int
	err = row.Scan(&dummy)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// ListAdminGrants returns every grant for orgID, ordered by user_id.
func (p *Postgres) ListAdminGrants(ctx context.Context, orgID string) ([]AdminGrant, error) {
	conn, release, err := p.org(ctx, orgID)
	if err != nil {
		return nil, err
	}
	defer release()
	rows, err := conn.QueryContext(ctx, `
		SELECT user_id, org_id, granted_at FROM admin_grants
		WHERE org_id = $1 ORDER BY user_id`, orgID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []AdminGrant
	for rows.Next() {
		var g AdminGrant
		if err := rows.Scan(&g.UserID, &g.OrgID, &g.Granted); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// RevokeAdmin removes the admin grant; missing rows are a no-op.
func (p *Postgres) RevokeAdmin(ctx context.Context, userID, orgID string) error {
	conn, release, err := p.org(ctx, orgID)
	if err != nil {
		return err
	}
	defer release()
	_, err = conn.ExecContext(ctx, `
		DELETE FROM admin_grants WHERE user_id = $1 AND org_id = $2`,
		userID, orgID)
	return err
}

// PutLayerConfig is the registration write: it inserts the row, or replaces
// the held row, live or soft-deleted, with cfg, its tombstone included. In the
// same transaction, a registration over a layer the store holds no live row
// for first tombstones every row still live under the ID, with the held
// layer's unregister time or, for an absent layer, the current time.
//
// Spec: §8.4
func (p *Postgres) PutLayerConfig(ctx context.Context, cfg LayerConfig) error {
	_, err := p.registerLayer(ctx, cfg, func(LayerConfig, bool) error { return nil })
	return err
}

// RegisterLayerConfig is the registration write of the row the operation
// read, under the tenant's layer lock.
//
// Spec: §7.3.1 (Concurrent writes of a layer), §8.4
func (p *Postgres) RegisterLayerConfig(ctx context.Context, cfg LayerConfig, read *LayerConfig, unlessLive bool) (bool, error) {
	return p.registerLayer(ctx, cfg, func(held LayerConfig, ok bool) error {
		return registrationRefusal(held, ok, read, unlessLive)
	})
}

// registerLayer is the registration write, after check accepts the row the
// store holds; it reports whether it wrote over a live row. The tenant's
// layer lock orders it after every other registration of the tenant, so two
// registrations that read no row cannot both find none.
func (p *Postgres) registerLayer(ctx context.Context, cfg LayerConfig, check func(LayerConfig, bool) error) (bool, error) {
	conn, release, err := p.org(ctx, cfg.TenantID)
	if err != nil {
		return false, err
	}
	defer release()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := pgLockTenantLayers(ctx, tx); err != nil {
		return false, err
	}
	var deleted sql.NullTime
	var held LayerConfig
	err = tx.QueryRowContext(ctx, `
		SELECT deleted_at, revision FROM layer_configs WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, cfg.TenantID, cfg.ID).Scan(&deleted, &held.Revision)
	found := err == nil
	switch {
	case errors.Is(err, sql.ErrNoRows):
		deleted = sql.NullTime{Time: time.Now().UTC(), Valid: true}
	case err != nil:
		return false, err
	}
	held.DeletedAt = ptrFromNullTime(deleted)
	if err := check(held, found); err != nil {
		return false, err
	}
	if deleted.Valid {
		if err := pgTombstoneLayerRows(ctx, tx, cfg.TenantID, cfg.ID, deleted.Time); err != nil {
			return false, err
		}
	}
	if err := pgPutLayer(ctx, tx, cfg); err != nil {
		return false, err
	}
	return found && !deleted.Valid, tx.Commit()
}

// PutLayerConfigKeepingVisibility writes cfg over the live row and keeps its
// visibility members.
func (p *Postgres) PutLayerConfigKeepingVisibility(ctx context.Context, cfg LayerConfig) error {
	return p.writeLiveLayer(ctx, cfg, layerKeepVisibilityAssignments, nil)
}

// PutDeclaredLayerConfig writes the start's declaration over the live row of
// a declared layer and keeps the row's registration time and ingest record,
// except that a declaration that changes the layer's source empties the
// reference and clears the claim.
func (p *Postgres) PutDeclaredLayerConfig(ctx context.Context, cfg LayerConfig) error {
	return p.writeLiveRow(ctx, cfg, layerDeclaredStartAssignments, sourceRuleStart, func(tx *sql.Tx, _ time.Time) error {
		return pgRevisionMatches(ctx, tx, cfg)
	})
}

// pgRevisionMatches returns ErrLayerChanged when the locked row of cfg's
// layer does not carry cfg's revision.
//
// Spec: §7.3.1 (Concurrent writes of a layer)
func pgRevisionMatches(ctx context.Context, tx *sql.Tx, cfg LayerConfig) error {
	var rev int64
	if err := tx.QueryRowContext(ctx, `
		SELECT revision FROM layer_configs WHERE tenant_id = $1 AND id = $2`, cfg.TenantID, cfg.ID).Scan(&rev); err != nil {
		return err
	}
	if rev != cfg.Revision {
		return ErrLayerChanged
	}
	return nil
}

// liveLayerRow is the registration time and revision of a locked live row.
type liveLayerRow struct {
	created  time.Time
	revision int64
}

// pgLockLiveLayers locks the live rows of the layers orders names, in ID
// order so two reorders cannot deadlock, and returns them by ID.
func pgLockLiveLayers(ctx context.Context, tx *sql.Tx, tenantID string, orders []LayerOrderWrite) (map[string]liveLayerRow, error) {
	ids := make([]string, 0, len(orders))
	for _, o := range orders {
		ids = append(ids, o.ID)
	}
	sort.Strings(ids)
	held := make(map[string]liveLayerRow, len(ids))
	for _, id := range ids {
		var row liveLayerRow
		err := tx.QueryRowContext(ctx, `
			SELECT created_at, revision FROM layer_configs
			WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL FOR UPDATE`, tenantID, id).Scan(&row.created, &row.revision)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			continue
		case err != nil:
			return nil, err
		}
		held[id] = row
	}
	return held, nil
}

// ReorderLayerConfigs writes the orders of a reorder in one transaction
// that locks every named row.
//
// Spec: §7.3.1 (Concurrent writes of a layer, Writes on an unregistered layer)
func (p *Postgres) ReorderLayerConfigs(ctx context.Context, tenantID string, orders []LayerOrderWrite) ([]string, error) {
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
	held, err := pgLockLiveLayers(ctx, tx, tenantID, orders)
	if err != nil {
		return nil, err
	}
	var skipped []string
	var write []LayerOrderWrite
	for _, o := range orders {
		h, ok := held[o.ID]
		if !ok {
			skipped = append(skipped, o.ID)
			continue
		}
		switch err := reorderCheck(o, h.created, h.revision); {
		case errors.Is(err, ErrNotFound):
			skipped = append(skipped, o.ID)
			continue
		case err != nil:
			return nil, err
		}
		write = append(write, o)
	}
	for _, o := range write {
		if _, err := tx.ExecContext(ctx, `
			UPDATE layer_configs SET ord = $1, revision = revision + 1
			WHERE tenant_id = $2 AND id = $3`, o.Order, tenantID, o.ID); err != nil {
			return nil, err
		}
	}
	return skipped, tx.Commit()
}

// writeLiveLayer writes cfg over the live row of its layer with assignments,
// in one transaction that locks the row, after check accepts it; a nil check
// accepts every live row of cfg's registration. A layer with no live row,
// absent or soft-deleted, and a live row of another registration, whose
// created_at differs from cfg's, return ErrNotFound and write nothing, so a
// write built from a row read earlier never registers an unregistered layer
// again and never writes over a later registration of the ID.
//
// Spec: §7.3.1 (Writes on an unregistered layer)
func (p *Postgres) writeLiveLayer(ctx context.Context, cfg LayerConfig, assignments string, check func(*sql.Tx) error) error {
	return p.writeLiveRow(ctx, cfg, assignments, sourceRuleUpdate, func(tx *sql.Tx, created time.Time) error {
		if !sameRegistration(created, cfg.CreatedAt) {
			return ErrNotFound
		}
		if err := pgRevisionMatches(ctx, tx, cfg); err != nil {
			return err
		}
		if check == nil {
			return nil
		}
		return check(tx)
	})
}

// writeLiveRow writes cfg over the live row of its layer with assignments,
// in one transaction that locks the row, after accept, when not nil, accepts
// the row's created_at. A layer with no live row, absent or soft-deleted,
// returns ErrNotFound and writes nothing. A write that changes the layer's
// source under rule also empties the last ingested reference and clears the
// claim.
//
// Spec: §7.3.1 (Writes on an unregistered layer, Patch semantics on the update body, Declared layers)
func (p *Postgres) writeLiveRow(ctx context.Context, cfg LayerConfig, assignments string, rule sourceRule, accept func(*sql.Tx, time.Time) error) error {
	conn, release, err := p.org(ctx, cfg.TenantID)
	if err != nil {
		return err
	}
	defer release()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var created time.Time
	var held LayerConfig
	var userinfo sql.NullString
	switch err := tx.QueryRowContext(ctx, `
		SELECT created_at, source_type, repo, repo_userinfo, ref FROM layer_configs
		WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL FOR UPDATE`, cfg.TenantID, cfg.ID).Scan(
		&created, &held.SourceType, &held.Repo, &userinfo, &held.Ref); {
	case errors.Is(err, sql.ErrNoRows):
		return ErrNotFound
	case err != nil:
		return err
	}
	if accept != nil {
		if err := accept(tx, created); err != nil {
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
	if err := pgUpsertLayer(ctx, tx, cfg, assignments+layerRevisionBump); err != nil {
		return err
	}
	return tx.Commit()
}

// pgPutLayer writes cfg through ex, an org connection or a transaction on
// one. The write rules run before any statement, so a config they refuse
// writes nothing.
//
// Spec: §7.3.1 (Repository credentials)
func pgPutLayer(ctx context.Context, ex execContexter, cfg LayerConfig) error {
	return pgUpsertLayer(ctx, ex, cfg, layerWriteAssignments+layerClaimClear+layerRevisionBump)
}

// pgUpsertLayer writes cfg through ex, updating a held row with assignments.
func pgUpsertLayer(ctx context.Context, ex execContexter, cfg LayerConfig, assignments string) error {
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
	_, err = ex.ExecContext(ctx, `
		INSERT INTO layer_configs
			(tenant_id, id, source_type, repo, ref, root, local_path, ord,
			 user_defined, owner, public, organization, groups, users,
			 webhook_secret, last_ingested_ref, force_push_policy, git_provider, created_at, deleted_at, last_ingested_at,
			 repo_userinfo, trust_mode, trust_requirements, trust_require_types, trust_layer_root, visibility_source, visibility_pending,
			 declared)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $29)
		ON CONFLICT (tenant_id, id) DO UPDATE SET `+assignments,
		cfg.TenantID, cfg.ID, cfg.SourceType, repo, cfg.Ref, cfg.Root, cfg.LocalPath,
		cfg.Order, cfg.UserDefined, cfg.Owner,
		cfg.Public, cfg.Organization,
		groups, users,
		cfg.WebhookSecret, cfg.LastIngestedRef, cfg.ForcePushPolicy, cfg.GitProvider,
		createdAt.UTC(), nullTimePG(cfg.DeletedAt), nullTimePG(cfg.LastIngestedAt),
		userinfo, cfg.TrustMode, trustReqs, requireTypesColumn(cfg.TrustRequireTypes), cfg.TrustLayerRoot, cfg.VisibilitySource, pending,
		cfg.Declared)
	return err
}

// GetLayerConfig returns one layer config or ErrNotFound.
func (p *Postgres) GetLayerConfig(ctx context.Context, tenantID, id string) (LayerConfig, error) {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return LayerConfig{}, err
	}
	defer release()
	row := conn.QueryRowContext(ctx, `
		SELECT tenant_id, id, source_type, repo, ref, root, local_path, ord,
		       user_defined, owner, public, organization, groups, users,
		       webhook_secret, last_ingested_ref, force_push_policy, git_provider, created_at, deleted_at, last_ingested_at,
		       repo_userinfo, trust_mode, trust_requirements, trust_require_types, trust_layer_root,
		       attestation_mark, attested_commit, attestation_status, attestation_details, attestation_dropped, attestation_checked_at,
		       visibility_source, visibility_pending, declared, revision
		FROM layer_configs
		WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL`, tenantID, id)
	cfg, err := scanLayerConfigPG(row)
	if errors.Is(err, sql.ErrNoRows) {
		return LayerConfig{}, ErrNotFound
	}
	return cfg, err
}

// ListLayerConfigs returns every layer for the tenant in Order ascending.
func (p *Postgres) ListLayerConfigs(ctx context.Context, tenantID string) ([]LayerConfig, error) {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer release()
	rows, err := conn.QueryContext(ctx, `
		SELECT tenant_id, id, source_type, repo, ref, root, local_path, ord,
		       user_defined, owner, public, organization, groups, users,
		       webhook_secret, last_ingested_ref, force_push_policy, git_provider, created_at, deleted_at, last_ingested_at,
		       repo_userinfo, trust_mode, trust_requirements, trust_require_types, trust_layer_root,
		       attestation_mark, attested_commit, attestation_status, attestation_details, attestation_dropped, attestation_checked_at,
		       visibility_source, visibility_pending, declared, revision
		FROM layer_configs WHERE tenant_id = $1 AND deleted_at IS NULL
		ORDER BY ord ASC, id ASC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []LayerConfig{}
	for rows.Next() {
		cfg, err := scanLayerConfigPG(rows)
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
func (p *Postgres) DeleteLayerConfig(ctx context.Context, tenantID, id string) error {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return err
	}
	defer release()
	now := time.Now().UTC()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := pgLockTenantLayers(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE layer_configs SET deleted_at = $1, ingest_claim = NULL
		WHERE tenant_id = $2 AND id = $3 AND deleted_at IS NULL`, now, tenantID, id); err != nil {
		return err
	}
	if err := pgTombstoneLayerRows(ctx, tx, tenantID, id, now); err != nil {
		return err
	}
	return tx.Commit()
}

// pgLockTenantLayers takes the per-tenant transaction lock that the
// unserved-row pass over a tenant schema, a registration, an unregister, and
// a restore of a layer in it take first, keyed on the schema the connection's
// search_path names. A pass statement then reads the layer state its writes
// apply to: a registration that starts while the pass runs waits for it, and
// a pass that starts while a registration runs reads the registration's
// result.
//
// Spec: §8.4
func pgLockTenantLayers(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('podium.layer-rows'), hashtext(current_schema()))`)
	return err
}

// pgSchemaHolds reports whether the schema ident names holds every table. A
// schema an earlier release is still creating can lack them.
//
// Spec: §8.4
func pgSchemaHolds(ctx context.Context, q queryRower, ident string, tables ...string) (bool, error) {
	for _, table := range tables {
		var ok bool
		if err := q.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, ident+"."+table).Scan(&ok); err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

// pgTombstoneLayerRows stamps every live row the layer contributed to the
// layerRowTables with stamp, in tx.
//
// Spec: §8.4
func pgTombstoneLayerRows(ctx context.Context, tx *sql.Tx, tenantID, layerID string, stamp time.Time) error {
	for _, table := range layerRowTables {
		if _, err := tx.ExecContext(ctx, `
			UPDATE `+table+` SET deleted_at = $1
			WHERE tenant_id = $2 AND layer = $3 AND deleted_at IS NULL`, stamp, tenantID, layerID); err != nil {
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
func (p *Postgres) RestoreLayerConfig(ctx context.Context, tenantID, id string) error {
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
	if err := pgLockTenantLayers(ctx, tx); err != nil {
		return err
	}
	for _, table := range layerRowTables {
		if _, err := tx.ExecContext(ctx, `
			UPDATE `+table+` SET deleted_at = NULL
			WHERE tenant_id = $1 AND layer = $2 AND deleted_at = (
				SELECT deleted_at FROM layer_configs WHERE tenant_id = $1 AND id = $2)`, tenantID, id); err != nil {
			return err
		}
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE layer_configs SET deleted_at = NULL
		WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NOT NULL`, tenantID, id)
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
func (p *Postgres) ListDeletedLayerConfigs(ctx context.Context, tenantID string) ([]LayerConfig, error) {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer release()
	rows, err := conn.QueryContext(ctx, `
		SELECT tenant_id, id, source_type, repo, ref, root, local_path, ord,
		       user_defined, owner, public, organization, groups, users,
		       webhook_secret, last_ingested_ref, force_push_policy, git_provider, created_at, deleted_at, last_ingested_at,
		       repo_userinfo, trust_mode, trust_requirements, trust_require_types, trust_layer_root,
		       attestation_mark, attested_commit, attestation_status, attestation_details, attestation_dropped, attestation_checked_at,
		       visibility_source, visibility_pending, declared, revision
		FROM layer_configs WHERE tenant_id = $1 AND deleted_at IS NOT NULL
		ORDER BY id ASC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []LayerConfig{}
	for rows.Next() {
		cfg, err := scanLayerConfigPG(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, cfg)
	}
	return out, rows.Err()
}

// scanManifestPG scans a manifest row from Postgres. Differs from
// the SQLite scanner in two ways: deprecated is BOOLEAN (scanned
// directly into bool) and ingested_at is TIMESTAMPTZ (scanned into
// time.Time). Frontmatter and Body come back as []byte directly.
func scanManifestPG(scanner rowScanner) (ManifestRecord, error) {
	var rec ManifestRecord
	var tags string
	var resources []byte
	var deprecatedAt, deletedAt, evaluatedAt sql.NullTime
	var failure string
	err := scanner.Scan(
		&rec.TenantID, &rec.ArtifactID, &rec.Version, &rec.ContentHash,
		&rec.Type, &rec.Description, &tags, &rec.Sensitivity, &rec.Layer,
		&rec.Deprecated, &rec.IngestedAt, &rec.Frontmatter, &rec.Body,
		&rec.Signature, &rec.SearchVisibility, &resources,
		&deprecatedAt, &deletedAt, &rec.SkillRaw, &rec.PackageDigest,
		&rec.AttestationOutcome, &failure, &evaluatedAt)
	if err != nil {
		return ManifestRecord{}, err
	}
	if rec.AttestationFailure, err = parseFailureColumn(failure); err != nil {
		return ManifestRecord{}, err
	}
	rec.AttestationEvaluatedAt = ptrFromNullTime(evaluatedAt)
	if tags != "" {
		rec.Tags = strings.Split(tags, "\n")
	}
	rec.DeprecatedAt = ptrFromNullTime(deprecatedAt)
	rec.DeletedAt = ptrFromNullTime(deletedAt)
	if rec.Resources, err = UnmarshalResources(resources); err != nil {
		return ManifestRecord{}, err
	}
	return rec, nil
}

// nullTimePG renders an optional timestamp for a Postgres TIMESTAMPTZ
// param: nil persists as NULL, a value as UTC.
func nullTimePG(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC()
}

// ptrFromNullTime converts a scanned NULL-able timestamp to a pointer.
func ptrFromNullTime(nt sql.NullTime) *time.Time {
	if !nt.Valid {
		return nil
	}
	v := nt.Time.UTC()
	return &v
}

// scanLayerConfigPG scans a layer config row from Postgres. Bool
// columns are scanned directly; timestamps come back as time.Time.
func scanLayerConfigPG(scanner rowScanner) (LayerConfig, error) {
	var cfg LayerConfig
	var repo, groups, users, trustReqs, requireTypes string
	var deletedAt, lastIngestedAt, mark, checkedAt sql.NullTime
	var repoUserinfo sql.NullString
	var details, pending string
	err := scanner.Scan(
		&cfg.TenantID, &cfg.ID, &cfg.SourceType,
		&repo, &cfg.Ref, &cfg.Root, &cfg.LocalPath,
		&cfg.Order, &cfg.UserDefined, &cfg.Owner,
		&cfg.Public, &cfg.Organization, &groups, &users,
		&cfg.WebhookSecret, &cfg.LastIngestedRef, &cfg.ForcePushPolicy, &cfg.GitProvider,
		&cfg.CreatedAt, &deletedAt, &lastIngestedAt, &repoUserinfo,
		&cfg.TrustMode, &trustReqs, &requireTypes, &cfg.TrustLayerRoot,
		&mark, &cfg.Commit, &cfg.Status, &details,
		&cfg.Dropped, &checkedAt, &cfg.VisibilitySource, &pending, &cfg.Declared, &cfg.Revision)
	if err != nil {
		return LayerConfig{}, err
	}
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
	cfg.Mark = ptrFromNullTime(mark)
	cfg.CheckedAt = ptrFromNullTime(checkedAt)
	cfg.Repo, cfg.RegisteredRepo = SplitLayerRepo(repo, repoUserinfo)
	if groups != "" {
		cfg.Groups = strings.Split(groups, layerListSeparator)
	}
	if users != "" {
		cfg.Users = strings.Split(users, layerListSeparator)
	}
	// lib/pq hands a timestamptz back in the connection's session time
	// zone, and nothing here pins that zone, so a non-UTC session would
	// otherwise emit created_at with an offset. §7.2.1 requires UTC, and
	// the nullable stamps beside it are already normalized by
	// ptrFromNullTime.
	cfg.CreatedAt = cfg.CreatedAt.UTC()
	cfg.DeletedAt = ptrFromNullTime(deletedAt)
	cfg.LastIngestedAt = ptrFromNullTime(lastIngestedAt)
	return cfg, nil
}

// ReplaceOverlapRecords removes the records the computed copy owns, stores
// recs, and upserts the copy's computation entry in one transaction in the
// org schema. It returns ErrOverlapSuperseded, changing nothing, when the
// copy's stored entry supersedes comp.
//
// At READ COMMITTED, two concurrent calls for one copy would each delete the
// rows committed before they started and insert their own, leaving the union
// of both peer sets. The transaction therefore first takes a
// transaction-scoped advisory lock on the (tenant, layer, artifact) triple,
// so the calls run one after the other, the later one deletes the earlier
// one's rows, and the entry it reads is the latest committed one.
func (p *Postgres) ReplaceOverlapRecords(ctx context.Context, tenantID string, comp OverlapComputation, recs []OverlapRecord) error {
	comp, norm, err := normalizeOverlapComputation(tenantID, comp, recs)
	if err != nil {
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
	if err := lockOverlapOwner(ctx, tx, tenantID, comp.Copy()); err != nil {
		return err
	}
	var prev OverlapComputation
	err = tx.QueryRowContext(ctx, `
		SELECT version, computed_at FROM semantic_overlap_computations
		WHERE tenant_id = $1 AND layer = $2 AND artifact_id = $3`, tenantID, comp.Layer, comp.ArtifactID).Scan(&prev.Version, &prev.ComputedAt)
	switch {
	case err == nil && supersededBy(prev, comp):
		return ErrOverlapSuperseded
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM semantic_overlap_records WHERE tenant_id = $1 AND owner_layer = $2 AND owner_id = $3`,
		tenantID, comp.Layer, comp.ArtifactID); err != nil {
		return err
	}
	for _, r := range norm {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO semantic_overlap_records
				(tenant_id, owner_layer, owner_id, owner_version, peer_layer, peer_id, peer_version, similarity, model_id, computed_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
			r.TenantID, r.OwnerLayer, r.Owner, r.OwnerVersion, r.PeerLayer, r.Peer, r.PeerVersion, r.Similarity, r.ModelID, r.ComputedAt); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM semantic_overlap_computations WHERE tenant_id = $1 AND layer = $2 AND artifact_id = $3`,
		comp.TenantID, comp.Layer, comp.ArtifactID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO semantic_overlap_computations (tenant_id, layer, artifact_id, version, model_id, computed_at)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		comp.TenantID, comp.Layer, comp.ArtifactID, comp.Version, comp.ModelID, comp.ComputedAt); err != nil {
		return err
	}
	return tx.Commit()
}

// lockOverlapOwner takes the transaction-scoped advisory lock that serializes
// the overlap writes of one copy of a tenant. The key is a 64-bit hash of a
// namespaced string (Postgres text holds no NUL, so the parts are joined by
// the unit separator), and a collision with another copy only serializes two
// unrelated writes.
func lockOverlapOwner(ctx context.Context, tx *sql.Tx, tenantID string, c OverlapCopy) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
		"podium.semantic_overlap\x1f"+tenantID+"\x1f"+c.Layer+"\x1f"+c.ArtifactID); err != nil {
		return fmt.Errorf("store: lock the overlap records of %s of layer %q: %w", c.ArtifactID, c.Layer, err)
	}
	return nil
}

// ListOverlapRecords returns the tenant's records ordered by owner, peer, and
// their layers.
func (p *Postgres) ListOverlapRecords(ctx context.Context, tenantID string) ([]OverlapRecord, error) {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer release()
	rows, err := conn.QueryContext(ctx, `
		SELECT tenant_id, owner_layer, owner_id, owner_version, peer_layer, peer_id, peer_version, similarity, model_id, computed_at
		FROM semantic_overlap_records
		WHERE tenant_id = $1
		ORDER BY owner_id, peer_id, owner_layer, peer_layer`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []OverlapRecord{}
	for rows.Next() {
		var r OverlapRecord
		if err := rows.Scan(&r.TenantID, &r.OwnerLayer, &r.Owner, &r.OwnerVersion, &r.PeerLayer, &r.Peer, &r.PeerVersion, &r.Similarity, &r.ModelID, &r.ComputedAt); err != nil {
			return nil, err
		}
		r.ComputedAt = r.ComputedAt.UTC()
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListOverlapComputations returns the tenant's computation entries ordered by
// artifact and layer.
func (p *Postgres) ListOverlapComputations(ctx context.Context, tenantID string) ([]OverlapComputation, error) {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer release()
	rows, err := conn.QueryContext(ctx, `
		SELECT tenant_id, layer, artifact_id, version, model_id, computed_at
		FROM semantic_overlap_computations
		WHERE tenant_id = $1
		ORDER BY artifact_id, layer`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []OverlapComputation{}
	for rows.Next() {
		var c OverlapComputation
		if err := rows.Scan(&c.TenantID, &c.Layer, &c.ArtifactID, &c.Version, &c.ModelID, &c.ComputedAt); err != nil {
			return nil, err
		}
		c.ComputedAt = c.ComputedAt.UTC()
		out = append(out, c)
	}
	return out, rows.Err()
}

// DeleteOverlapArtifacts removes the records owned by and the computation
// entries of each named copy in one transaction in the org schema.
func (p *Postgres) DeleteOverlapArtifacts(ctx context.Context, tenantID string, copies []OverlapCopy) error {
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
	for _, c := range copies {
		if err := lockOverlapOwner(ctx, tx, tenantID, c); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM semantic_overlap_records WHERE tenant_id = $1 AND owner_layer = $2 AND owner_id = $3`,
			tenantID, c.Layer, c.ArtifactID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM semantic_overlap_computations WHERE tenant_id = $1 AND layer = $2 AND artifact_id = $3`,
			tenantID, c.Layer, c.ArtifactID); err != nil {
			return err
		}
	}
	return tx.Commit()
}
