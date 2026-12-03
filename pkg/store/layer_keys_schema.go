package store

// The statements of this file create the tables and indexes that the per-layer
// keys change, in their new form (§13.4 Key migrations). The schema setup
// creates an absent table from them, and the layer-keys-1 migration rebuilds a
// table that a release before the per-layer keys created from the same
// statements, so a new store and a migrated one hold one form.

// manifestsTransitionalIndex and vectorPendingTransitionalIndex name the
// transitional unique indexes over tenant, artifact, and version. layer-keys-1
// adds each with the per-layer key of a table in the old form, and
// layer-copies-1 drops them, after which two layers can hold one artifact
// version. The schema setup never creates them: a table it creates is in the
// form every key migration leaves, and once copies are stored the unique index
// could not be built, so an open that created it would fail.
//
// Spec: §13.4 (Key migrations)
const (
	manifestsTransitionalIndex     = "uq_manifests_artifact_version"
	vectorPendingTransitionalIndex = "uq_vector_pending_artifact_version"
	depsFromIndex                  = "idx_deps_from"
)

// manifestsTransitionalIndexStmt creates the transitional index of the
// manifest rows. SQLite and Postgres share its text.
const manifestsTransitionalIndexStmt = `CREATE UNIQUE INDEX IF NOT EXISTS ` + manifestsTransitionalIndex + `
	ON manifests(tenant_id, artifact_id, version)`

// pgVectorPendingTransitionalIndexStmt creates the transitional index of the
// Postgres outbox in public.
const pgVectorPendingTransitionalIndexStmt = `CREATE UNIQUE INDEX IF NOT EXISTS ` + vectorPendingTransitionalIndex + `
	ON public.vector_pending(tenant_id, artifact_id, version)`

// depsFromIndexStmt creates the index that reads the edges one layer recorded
// for one artifact. It is over columns the additive setup adds to an old
// table, so every open creates it.
const depsFromIndexStmt = `CREATE INDEX IF NOT EXISTS ` + depsFromIndex + `
	ON dependencies(tenant_id, layer, from_artifact)`

// sqliteManifestColumns lists the columns of a SQLite manifest row, in the
// order the rebuild copies them.
const sqliteManifestColumns = `tenant_id, artifact_id, version, content_hash, type, description,
	tags, sensitivity, layer, deprecated, ingested_at, frontmatter, body, skill_raw,
	signature, search_visibility, resources, deprecated_at, deleted_at, package_digest,
	attestation_outcome, attestation_failure, attestation_evaluated_at`

// sqliteManifestsTable creates the SQLite manifest table named name in the new
// form.
//
// Spec: §13.4 (Key migrations)
func sqliteManifestsTable(name string) string {
	return `CREATE TABLE IF NOT EXISTS ` + name + ` (
			tenant_id TEXT NOT NULL,
			artifact_id TEXT NOT NULL,
			version TEXT NOT NULL,
			content_hash TEXT NOT NULL,
			type TEXT NOT NULL,
			description TEXT,
			tags TEXT,
			sensitivity TEXT,
			layer TEXT NOT NULL DEFAULT '',
			deprecated INTEGER NOT NULL DEFAULT 0,
			ingested_at TEXT NOT NULL,
			frontmatter BLOB,
			body BLOB,
			skill_raw BLOB,
			signature TEXT NOT NULL DEFAULT '',
			search_visibility TEXT NOT NULL DEFAULT '',
			resources BLOB,
			deprecated_at TEXT,
			deleted_at TEXT,
			package_digest TEXT NOT NULL DEFAULT '',
			attestation_outcome TEXT NOT NULL DEFAULT 'not_evaluated',
			attestation_failure TEXT NOT NULL DEFAULT '',
			attestation_evaluated_at TEXT,
			PRIMARY KEY (tenant_id, layer, artifact_id, version)
		)`
}

// sqliteManifestIndexStmts index the SQLite manifest table. The setup runs
// them after the additive columns, and the rebuild runs them again, with the
// transitional index, after it renames the new table into place.
var sqliteManifestIndexStmts = []string{
	`CREATE INDEX IF NOT EXISTS idx_manifests_tenant_type
		ON manifests(tenant_id, type)`,
	`CREATE INDEX IF NOT EXISTS idx_manifests_tenant_layer
		ON manifests(tenant_id, layer)`,
}

// sqliteVectorPendingColumns lists the columns of a SQLite outbox row, in the
// order the rebuild copies them.
const sqliteVectorPendingColumns = `tenant_id, artifact_id, version, text, enqueued_at, attempts,
	next_retry_at, last_error, layer, held`

// sqliteVectorPendingTable creates the SQLite outbox table named name in the
// new form.
//
// Spec: §13.4 (Key migrations)
func sqliteVectorPendingTable(name string) string {
	return `CREATE TABLE IF NOT EXISTS ` + name + ` (
			tenant_id TEXT NOT NULL,
			artifact_id TEXT NOT NULL,
			version TEXT NOT NULL,
			text BLOB NOT NULL,
			enqueued_at TEXT NOT NULL,
			attempts INTEGER NOT NULL DEFAULT 0,
			next_retry_at TEXT NOT NULL,
			last_error TEXT NOT NULL DEFAULT '',
			layer TEXT NOT NULL DEFAULT '',
			held INTEGER NOT NULL DEFAULT 0,
			enqueue_id TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (tenant_id, layer, artifact_id, version)
		)`
}

// sqliteVectorPendingIndexStmts index the SQLite outbox. The drain reads due
// rows by the fixed-width form of next_retry_at (timeKey), which an index on
// the bare column cannot serve, so the index is on that expression.
var sqliteVectorPendingIndexStmts = []string{
	`CREATE INDEX IF NOT EXISTS idx_vector_pending_due
		ON vector_pending(` + timeKey(`?`, "next_retry_at") + `)`,
}

// sqliteVectorPendingTransitionalIndexStmt creates the transitional index of
// the SQLite outbox, which the layer-keys-1 rebuild adds.
const sqliteVectorPendingTransitionalIndexStmt = `CREATE UNIQUE INDEX IF NOT EXISTS ` + vectorPendingTransitionalIndex + `
		ON vector_pending(tenant_id, artifact_id, version)`

// sqliteOverlapRecordsTable creates the §7.3.1 overlap records, keyed by the
// owner's and the peer's layers with the owner and the peer.
//
// Spec: §7.3.1, §13.4 (Key migrations)
func sqliteOverlapRecordsTable(name string) string {
	return `CREATE TABLE IF NOT EXISTS ` + name + ` (
			tenant_id TEXT NOT NULL,
			owner_layer TEXT NOT NULL DEFAULT '',
			owner_id TEXT NOT NULL,
			owner_version TEXT NOT NULL,
			peer_layer TEXT NOT NULL DEFAULT '',
			peer_id TEXT NOT NULL,
			peer_version TEXT NOT NULL,
			similarity REAL NOT NULL,
			model_id TEXT NOT NULL DEFAULT '',
			computed_at TEXT NOT NULL,
			PRIMARY KEY (tenant_id, owner_layer, owner_id, peer_layer, peer_id)
		)`
}

// sqliteOverlapComputationsTable creates the §7.3.1 computation entries, keyed
// by layer and artifact.
//
// Spec: §7.3.1, §13.4 (Key migrations)
func sqliteOverlapComputationsTable(name string) string {
	return `CREATE TABLE IF NOT EXISTS ` + name + ` (
			tenant_id TEXT NOT NULL,
			layer TEXT NOT NULL DEFAULT '',
			artifact_id TEXT NOT NULL,
			version TEXT NOT NULL,
			model_id TEXT NOT NULL DEFAULT '',
			computed_at TEXT NOT NULL,
			PRIMARY KEY (tenant_id, layer, artifact_id)
		)`
}

// pgOverlapRecordsTable is sqliteOverlapRecordsTable with Postgres types.
//
// Spec: §7.3.1, §13.4 (Key migrations)
func pgOverlapRecordsTable(name string) string {
	return `CREATE TABLE IF NOT EXISTS ` + name + ` (
		tenant_id TEXT NOT NULL,
		owner_layer TEXT NOT NULL DEFAULT '',
		owner_id TEXT NOT NULL,
		owner_version TEXT NOT NULL,
		peer_layer TEXT NOT NULL DEFAULT '',
		peer_id TEXT NOT NULL,
		peer_version TEXT NOT NULL,
		similarity DOUBLE PRECISION NOT NULL,
		model_id TEXT NOT NULL DEFAULT '',
		computed_at TIMESTAMPTZ NOT NULL,
		PRIMARY KEY (tenant_id, owner_layer, owner_id, peer_layer, peer_id)
	)`
}

// pgOverlapComputationsTable is sqliteOverlapComputationsTable with Postgres
// types.
//
// Spec: §7.3.1, §13.4 (Key migrations)
func pgOverlapComputationsTable(name string) string {
	return `CREATE TABLE IF NOT EXISTS ` + name + ` (
		tenant_id TEXT NOT NULL,
		layer TEXT NOT NULL DEFAULT '',
		artifact_id TEXT NOT NULL,
		version TEXT NOT NULL,
		model_id TEXT NOT NULL DEFAULT '',
		computed_at TIMESTAMPTZ NOT NULL,
		PRIMARY KEY (tenant_id, layer, artifact_id)
	)`
}
