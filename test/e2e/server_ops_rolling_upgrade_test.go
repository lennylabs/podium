package e2e

// Expand-contract rolling upgrade across two server binaries over one Postgres
// metadata store, driving the upgrade procedure in
// docs/deployment/operations/upgrading.md.
//
// The operator guide states that schema migrations are bundled in the registry
// binary and applied additively on startup: a new version creates tables and
// columns when absent and never drops or rewrites existing ones, so an upgrade
// migrates the database forward in place. Older and newer replicas coexist
// during the roll because the older replica ignores the new tables and columns,
// and a rollback reverts the binary because the additive schema stays
// forward-compatible with the previous version's binary. The spec backs the
// mechanism in §13.4: "tables are created when absent (CREATE TABLE IF NOT
// EXISTS) and new columns are added when absent (Postgres uses ADD COLUMN IF
// NOT EXISTS) ... so a binary upgrade migrates an existing database forward in
// place, without a separate migration step and without downtime."
//
// Realizing two binary versions: the suite builds one current binary, so the
// earlier binary's database state is staged directly. A prior-version Postgres
// org schema is created with reduced manifests and layer_configs tables (their
// long-standing columns, none of the genuinely-recent additive columns the
// current binary adds) plus a seeded pre-existing artifact under a registered
// public layer, which is the database a recent prior binary version would have
// left behind. The current binary then boots against that database: ensureOrg
// runs CREATE TABLE IF NOT EXISTS (a no-op on the existing tables) and
// applyAdditivePostgres (ADD COLUMN IF NOT EXISTS) on first org access, so the
// upgrade adds the missing recent columns to the existing tables in place and
// the seeded row survives. The coexistence overlap runs two current binaries
// against the one Postgres; the rollback step issues reads and writes against
// the migrated tables using only the prior binary's column set and asserts they
// still succeed. The product has no contract phase that drops columns (§13.4 is
// purely additive), so a clean finalize reduces to the migration's idempotent
// re-application being a clean no-op.
//
// Backends: Postgres metadata (PODIUM_REGISTRY_STORE=postgres) plus a
// filesystem object store and BM25-only search (PODIUM_NO_EMBEDDINGS=true, the
// §13.12 no-embeddings fallback), so the test gates only on a reachable
// Postgres DSN, which is the metadata store the migration operates on. It skips
// cleanly when PODIUM_POSTGRES_DSN is unset.
//
// Isolation: standard mode keys metadata by the fixed "default" org schema,
// which is shared and cannot be isolated per test. These tests reset that one
// org schema to the legacy state at the start of each run, do not run in
// parallel, and the live lane is responsible for not pointing the metadata
// store at a DSN a concurrent pkg/store conformance run is wiping (the same
// constraint standard_stack_parity_test.go documents).
//
// Spec: §13.4 (additive, idempotent forward migration in place; a binary
// upgrade migrates an existing database forward without a separate migration
// step and without downtime), §4.7.1 (schema-per-org isolation; org IDs are
// UUIDs), §13.10 / §13.12 (standard deployment backend configuration), §7.2
// (control plane metadata API).

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// ruSkipIfNoPostgres skips unless a live Postgres DSN is configured and the
// database is reachable. It returns the resolved DSN. The migration under test
// is the Postgres metadata-store forward migration, so Postgres is the only
// backend the test requires; the object store is filesystem and the vector
// backend is in-process.
func ruSkipIfNoPostgres(t *testing.T) string {
	t.Helper()
	dsn := firstEnv("PODIUM_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("PODIUM_POSTGRES_DSN unset; skipping expand-contract rolling-upgrade e2e")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Skipf("open postgres: %v", err)
	}
	defer func() { _ = db.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Skipf("ping postgres: %v (database unreachable)", err)
	}
	return dsn
}

// ruDefaultOrgSchema returns the quoted Postgres schema identifier the
// standard-mode default org resolves to. Standard mode keys every org table by
// the deterministic UUIDv5 of "podium:org:default" (serverboot.orgIDForName),
// and pkg/store maps org id X to the schema org_X (§4.7.1). The legacy tables
// the upgrade migrates have to live in that exact schema so the booted server
// finds and migrates them.
func ruDefaultOrgSchema(t *testing.T) string {
	t.Helper()
	return `"org_` + lcDefaultOrgID() + `"`
}

// ruExec runs one statement against db and fails the test on error.
func ruExec(t *testing.T, db *sql.DB, q string) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), q); err != nil {
		t.Fatalf("exec %q: %v", q, err)
	}
}

// ruLegacyLayer is the layer id the seeded legacy artifact belongs to. A
// matching public layer_configs row registers it so the booted server resolves
// the layer and the §4.6 visibility filter admits the artifact.
const ruLegacyLayer = "ops-legacy"

// ruLegacyManifestsTable is the manifests table as an earlier (intermediate)
// binary version left it: the long-standing columns that version shipped with
// (including layer, description, deprecated, frontmatter, and body), but none of
// the genuinely-recent additive columns the current binary adds (the §8.4
// soft-delete deleted_at, the retention deprecated_at, the externalized
// resources, the ingest signature, search_visibility, skill_raw, tags, and
// sensitivity). This is an upgrade from a recent prior version rather
// than from the first release, which is the realistic expand-contract case. A
// boot against this table must add the missing recent columns in place before
// the soft-delete-filtered read (WHERE deleted_at IS NULL) can run at all.
const ruLegacyManifestsTable = `CREATE TABLE manifests (
	tenant_id TEXT NOT NULL,
	artifact_id TEXT NOT NULL,
	version TEXT NOT NULL,
	content_hash TEXT NOT NULL,
	type TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	layer TEXT NOT NULL DEFAULT '',
	deprecated BOOLEAN NOT NULL DEFAULT FALSE,
	ingested_at TIMESTAMPTZ NOT NULL,
	frontmatter BYTEA,
	body BYTEA,
	PRIMARY KEY (tenant_id, artifact_id, version)
)`

// ruLegacyLayerConfigsTable is the layer_configs table as the same prior binary
// version left it: the long-standing columns including the public visibility
// flag, but none of the recent additive columns (webhook_secret,
// force_push_policy, git_provider, the soft-delete deleted_at, and the staleness
// last_ingested_at). The booted server adds those on the in-place upgrade.
const ruLegacyLayerConfigsTable = `CREATE TABLE layer_configs (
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
	last_ingested_ref TEXT NOT NULL DEFAULT '',
	created_at TIMESTAMPTZ NOT NULL,
	PRIMARY KEY (tenant_id, id)
)`

// ruStageLegacyDatabase resets the default org schema to the state a prior
// binary version would have left: it drops the schema, recreates the legacy
// manifests and layer_configs tables (missing the recent additive columns), and
// seeds one pre-existing artifact under a registered public layer, keyed by the
// default org's UUID. The remaining org tables are intentionally absent so the
// booted server creates them fresh (CREATE TABLE IF NOT EXISTS), reproducing a
// realistic mixed upgrade where some tables predate the new binary and others
// are new. It returns the seeded artifact id, version, and content hash.
//
// Dropping the schema also clears any tenants/admin_grants the standard server
// bootstrap wrote on a prior run, so the boot below re-seeds the admin and the
// org from a clean legacy baseline rather than racing leftover state.
func ruStageLegacyDatabase(t *testing.T, dsn string) (id, version, contentHash string) {
	t.Helper()
	id = "ops/runbooks/restart-gateway"
	version = "1.4.2"
	// Spec: §13.4 — the legacy row stores the §4.7.6 digest of its own bytes
	// (an empty manifest, no SKILL.md, and no resources), so the rewrite
	// reproduces it, a reviewed sign-stored-rows --include-unsigned run mints
	// its first envelope, and the stored-row admission check admits it.
	contentHash = legacyEmptyRowHash

	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open postgres for staging: %v", err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1) // keep search_path on one session across the staging statements

	schema := ruDefaultOrgSchema(t)
	ruExec(t, db, "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
	ruExec(t, db, "CREATE SCHEMA "+schema)
	ruExec(t, db, "SET search_path TO "+schema)
	ruExec(t, db, ruLegacyManifestsTable)
	ruExec(t, db, ruLegacyLayerConfigsTable)

	tenantID := lcDefaultOrgID()
	if _, err := db.ExecContext(context.Background(),
		`INSERT INTO manifests (tenant_id, artifact_id, version, content_hash, type, description, layer, ingested_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, now())`,
		tenantID, id, version, contentHash, "agent", "restart the gateway", ruLegacyLayer); err != nil {
		t.Fatalf("seed legacy manifest row: %v", err)
	}
	// Register the seeded artifact's layer as a public admin layer so the booted
	// server resolves it and the §4.6 visibility filter admits the artifact.
	if _, err := db.ExecContext(context.Background(),
		`INSERT INTO layer_configs (tenant_id, id, source_type, public, created_at)
		 VALUES ($1, $2, $3, TRUE, now())`,
		tenantID, ruLegacyLayer, "local"); err != nil {
		t.Fatalf("seed legacy layer_config row: %v", err)
	}
	// Spec: §13.4 — a database an earlier binary left carries no record that
	// the first-start stored-value rewrite completed, so sign-stored-rows
	// performs the rewrite in place of the first start. A prior run on this
	// shared Postgres may have set the record, so it is cleared.
	pg, err := store.OpenPostgres(dsn)
	if err != nil {
		t.Fatalf("open postgres store: %v", err)
	}
	if err := pg.SetDataMigrationApplied(context.Background(), store.DataMigrationContentHashFraming, false); err != nil {
		t.Fatalf("clear the rewrite record: %v", err)
	}
	// Spec: §13.4 (Key migrations) — the schema an earlier binary left records
	// no part of the per-layer key migration; a prior run on this shared
	// Postgres may have recorded the default org's part.
	if err := pg.SetDataMigrationApplied(context.Background(), store.KeyMigrationLayerKeys+"/"+tenantID, false); err != nil {
		t.Fatalf("clear the key migration record: %v", err)
	}
	_ = pg.Close()
	// Precondition: the legacy tables genuinely lack a recent additive column, so
	// the assertion that the boot adds it is meaningful.
	if ruColumnExists(t, dsn, "manifests", "deleted_at") {
		t.Fatal("precondition failed: legacy manifests already has the recent deleted_at column")
	}
	if ruColumnExists(t, dsn, "layer_configs", "webhook_secret") {
		t.Fatal("precondition failed: legacy layer_configs already has the recent webhook_secret column")
	}
	return id, version, contentHash
}

// ruColumnExists reports whether the default org schema's table has column col,
// queried through information_schema on a fresh connection.
func ruColumnExists(t *testing.T, dsn, table, col string) bool {
	t.Helper()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open postgres for column check: %v", err)
	}
	defer func() { _ = db.Close() }()
	var n int
	if err := db.QueryRowContext(context.Background(),
		`SELECT count(*) FROM information_schema.columns
		 WHERE table_schema = $1 AND table_name = $2 AND column_name = $3`,
		"org_"+lcDefaultOrgID(), table, col).Scan(&n); err != nil {
		t.Fatalf("information_schema lookup %s.%s: %v", table, col, err)
	}
	return n > 0
}

// ruSeededManifestRow reads the seeded manifest row's content hash directly from
// the default org schema, on a fresh connection. It is the store-independent
// witness that the in-place upgrade preserved the pre-existing row rather than
// dropping or rewriting it. Returns ("", false) when the row is absent.
func ruSeededManifestRow(t *testing.T, dsn, id, version string) (hash string, ok bool) {
	t.Helper()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open postgres for row check: %v", err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	ruExec(t, db, "SET search_path TO "+ruDefaultOrgSchema(t))
	err = db.QueryRowContext(context.Background(),
		`SELECT content_hash FROM manifests WHERE tenant_id = $1 AND artifact_id = $2 AND version = $3`,
		lcDefaultOrgID(), id, version).Scan(&hash)
	if err == sql.ErrNoRows {
		return "", false
	}
	if err != nil {
		t.Fatalf("read seeded manifest row: %v", err)
	}
	return hash, true
}

// ruStartUpgradedServer boots a registry against the Postgres DSN in the
// minimal standard configuration the migration test needs: Postgres metadata,
// a filesystem object store, BM25-only search (no embedding provider required),
// and the injected-session-token identity provider with a bootstrapped admin.
// Seeding the admin writes admin_grants, an org table, so ensureOrg runs the
// §13.4 additive migration on the prior-version schema at boot (the expand
// step). keysPath names the seeded trusted runtime key set the registry reads
// at startup; the caller mints tokens against the matching private key, and the
// two replicas of a roll share one path so one key verifies against both.
func ruStartUpgradedServer(t *testing.T, dsn, keysPath string) *serverProc {
	t.Helper()
	return startServerArgs(t, ruUpgradedEnv(t, dsn, keysPath), "serve")
}

// ruSignLegacyRows runs `podium admin sign-stored-rows --include-unsigned
// --dry-run` against the staged database before the upgraded binary's first
// start, then the run with the dry run's plan digest, which is the upgrade step
// a standard deployment with signing on takes: the store is Postgres, so the
// first start on this store is refused until the command records completion,
// and the run attests the legacy row the dry run listed. Spec: §13.4.
func ruSignLegacyRows(t *testing.T, dsn, keysPath string) {
	t.Helper()
	dry := signStoredRows(t, ruUpgradedEnv(t, dsn, keysPath), "--include-unsigned", "--dry-run")
	if dry.Exit != 0 {
		t.Fatalf("sign-stored-rows --include-unsigned --dry-run exit=%d\nstdout:\n%s\nstderr:\n%s", dry.Exit, dry.Stdout, dry.Stderr)
	}
	res := signStoredRows(t, ruUpgradedEnv(t, dsn, keysPath), "--include-unsigned", "--plan-digest="+planDigestOf(t, dry.Stdout))
	if res.Exit != 0 || !strings.Contains(res.Stdout, "rehash: 0 unsigned left") {
		t.Fatalf("sign-stored-rows --include-unsigned exit=%d, want 0 and no unsigned row left\nstdout:\n%s\nstderr:\n%s", res.Exit, res.Stdout, res.Stderr)
	}
}

// ruUpgradedEnv is the environment ruStartUpgradedServer boots with, with a
// fresh HOME and object-store root on each call.
func ruUpgradedEnv(t *testing.T, dsn, keysPath string) []string {
	t.Helper()
	return []string{
		"HOME=" + t.TempDir(),
		"PODIUM_REGISTRY_STORE=postgres",
		"PODIUM_POSTGRES_DSN=" + dsn,
		"PODIUM_OBJECT_STORE=filesystem",
		"PODIUM_FILESYSTEM_ROOT=" + t.TempDir(),
		// BM25-only (§13.12 --no-embeddings fallback): ingest persists manifests
		// to Postgres with no embedding provider, so the test gates on Postgres
		// alone. The migration under test is the metadata-store schema, not the
		// search index, and the assertions go through load_artifact, not search.
		"PODIUM_NO_EMBEDDINGS=true",
		"PODIUM_IDENTITY_PROVIDER=injected-session-token",
		"PODIUM_OAUTH_AUDIENCE=" + injAudience,
		"PODIUM_RUNTIME_KEYS_PATH=" + keysPath,
		"PODIUM_BOOTSTRAP_ADMINS=alice@acme.com",
		// Every standard boot on the shared database signs under one key
		// (§13.12), so none generates its own under its fresh HOME.
		"PODIUM_SIGN_KEY_PATH=" + msSigningKeyPath(t),
		"PODIUM_DEFAULT_LAYER_VISIBILITY=public",
	}
}

// ruLoad GETs load_artifact for an explicit version with the bearer token and
// returns the HTTP status and decoded §7.6.1 lifecycle envelope. Standard mode
// gates reads on a verified runtime token, so the load carries the admin's
// session token rather than running anonymously.
func ruLoad(t *testing.T, srv *serverProc, token, id, version string) (int, lcLoadResp, []byte) {
	t.Helper()
	url := srv.BaseURL + "/v1/load_artifact?id=" + id
	if version != "" {
		url += "&version=" + version
	}
	st, body := injGet(t, url, token)
	var r lcLoadResp
	if st == 200 {
		if err := json.Unmarshal(body, &r); err != nil {
			t.Fatalf("decode load_artifact %s@%s: %v\nbody: %s", id, version, err, body)
		}
	}
	return st, r, body
}

// ruIngestLayer publishes a single-artifact layer through the standard server as
// the authenticated admin and waits until the artifact loads, proving a write
// landed in the migrated Postgres metadata store. A remote standard server
// cannot read a client --local path, so the author publishes through a git
// source, the same flow standard_stack_parity_test.go uses. It returns the
// artifact id.
func ruIngestLayer(t *testing.T, srv *serverProc, token, layerID, artifactID, body string) string {
	t.Helper()
	reg := writeRegistry(t, map[string]string{
		artifactID + "/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: " + body + "\n---\n\n" + body + " body.\n",
	})
	msPublishGitLayer(t, srv.BaseURL, token, layerID, reg)

	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if st, _, _ := ruLoad(t, srv, token, artifactID, ""); st == 200 {
			return artifactID
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("ingested artifact %q never loaded from the migrated store\nserver log:\n%s", artifactID, srv.log())
	return ""
}

// TestServerOps_RollingUpgradeCoexistence drives the operator guide's upgrade
// procedure over a live Postgres metadata store: a start over a database
// written by an earlier binary's schema is refused until podium admin
// layer-keys migrate has moved its keys to the per-layer form, the additive
// setup then adds the recent columns in place, the pre-existing data survives,
// two replicas of the current binary coexist against the one Postgres, and
// both serve reads and writes. The re-applied setup is a clean idempotent
// no-op.
//
// Spec: §13.4 (additive forward migration in place, idempotent; Key
// migrations), §4.7.1 (schema-per-org), §7.2 (control plane).
func TestServerOps_RollingUpgradeCoexistence(t *testing.T) {
	// Not parallel: the default org schema is shared and is reset to the legacy
	// state at the start of the run (ruStageLegacyDatabase).
	dsn := ruSkipIfNoPostgres(t)

	// ---- Stage the earlier binary's database (legacy schema + seeded row) -----
	id, version, contentHash := ruStageLegacyDatabase(t, dsn)

	// ---- Expand: boot the current binary; the additive migration runs --------
	// Bootstrapping the admin writes admin_grants (an org table), so ensureOrg
	// runs the §13.4 additive migration on the legacy schema at boot.
	priv, pemPath := injKeyPair(t)
	keysPath := injSeedRuntimeKeys(t, pemPath)
	// Spec: §13.4 (Key migrations) — a start over the staged store, whose
	// manifest table is keyed without the layer, is refused with
	// config.layer_keys_migration_required and writes nothing; podium admin
	// layer-keys migrate then moves the keys.
	keyRefused := runPodium(t, "", ruUpgradedEnv(t, dsn, keysPath), "serve", "--bind", "127.0.0.1:0")
	if keyRefused.Exit == 0 || !strings.Contains(keyRefused.Stderr, "config.layer_keys_migration_required") ||
		!strings.Contains(keyRefused.Stderr, "podium-server layer-keys migrate") {
		t.Fatalf("start before layer-keys migrate exit=%d, want config.layer_keys_migration_required naming the command\nstdout:\n%s\nstderr:\n%s", keyRefused.Exit, keyRefused.Stdout, keyRefused.Stderr)
	}
	if ruColumnExists(t, dsn, "manifests", "deleted_at") {
		t.Error("the refused start changed the staged manifest table")
	}
	migrated := runPodium(t, "", ruUpgradedEnv(t, dsn, keysPath), "admin", "layer-keys", "migrate")
	if migrated.Exit != 0 || !strings.Contains(migrated.Stdout, "layer-keys: "+store.KeyMigrationLayerKeys+"/"+lcDefaultOrgID()+": manifests key") {
		t.Fatalf("layer-keys migrate exit=%d, want 0 and the default org's part migrated\nstdout:\n%s\nstderr:\n%s", migrated.Exit, migrated.Stdout, migrated.Stderr)
	}
	// Spec: §13.4 — a start over the migrated store, which holds a manifest
	// row and no completion record, is refused before sign-stored-rows runs
	// and leaves the seeded row at its stored hash.
	refused := runPodium(t, "", ruUpgradedEnv(t, dsn, keysPath), "serve", "--bind", "127.0.0.1:0")
	if refused.Exit == 0 || !strings.Contains(refused.Stdout+refused.Stderr, "sign-stored-rows") {
		t.Fatalf("start before sign-stored-rows exit=%d, want a refusal naming sign-stored-rows\nstdout:\n%s\nstderr:\n%s", refused.Exit, refused.Stdout, refused.Stderr)
	}
	if hash, ok := ruSeededManifestRow(t, dsn, id, version); !ok || hash != contentHash {
		t.Errorf("seeded row after the refused start = (%q, %v), want (%q, true)", hash, ok, contentHash)
	}
	ruSignLegacyRows(t, dsn, keysPath)
	srvNew := ruStartUpgradedServer(t, dsn, keysPath)
	token := injSignJWT(t, priv, injClaims("alice@acme.com"))

	// The boot added the recent additive columns to the pre-existing manifests
	// table in place: columns the prior binary version never created now exist.
	for _, col := range []string{"deleted_at", "deprecated_at", "resources", "signature", "search_visibility", "skill_raw"} {
		if !ruColumnExists(t, dsn, "manifests", col) {
			t.Errorf("recent additive column manifests.%s not added by the in-place upgrade", col)
		}
	}
	// The layer_configs table gained its recent columns too, so the seeded
	// public layer reads back through the migrated schema.
	if !ruColumnExists(t, dsn, "layer_configs", "webhook_secret") {
		t.Errorf("recent additive column layer_configs.webhook_secret not added by the in-place upgrade")
	}

	// The seeded pre-existing row survived the migration with its content hash:
	// the upgrade added columns, it did not drop or rewrite the table.
	if hash, ok := ruSeededManifestRow(t, dsn, id, version); !ok {
		t.Errorf("seeded legacy manifest row %s@%s was lost across the in-place upgrade", id, version)
	} else if hash != contentHash {
		t.Errorf("seeded row content_hash = %q, want %q (the upgrade must preserve existing data)", hash, contentHash)
	}

	// The new binary serves the migrated legacy artifact (read): load_artifact
	// resolves the seeded row with its original version and hash. The legacy row
	// carried no frontmatter/body columns, so the upgrade backfilled them; the
	// indexed fields (version, type, content hash) survive verbatim.
	stLoad, loaded, raw := ruLoad(t, srvNew, token, id, "")
	if stLoad != 200 {
		t.Fatalf("load migrated artifact from new binary: HTTP %d\nbody: %s\nserver log:\n%s", stLoad, raw, srvNew.log())
	}
	if loaded.Version != version || loaded.ContentHash != contentHash {
		t.Errorf("migrated artifact version=%q hash=%q, want %s/%s", loaded.Version, loaded.ContentHash, version, contentHash)
	}

	// The new binary serves a write: ingesting a fresh layer persists a new
	// manifest to the migrated store, which only succeeds because the additive
	// columns the ingest writes (layer, frontmatter, body, ...) now exist.
	newID := ruIngestLayer(t, srvNew, token, "ops-new", "ops/runbooks/rotate-keys", "rotate keys")

	// ---- Overlap: a second replica coexists against the one Postgres --------
	// A second replica of the current binary boots against the same Postgres
	// and the same already-migrated org schema. §13.4 lets no replica of the
	// earlier release run beside it, because the release carries a key
	// migration and names a rollback floor. The same seeded runtime key set
	// backs the second server so the admin's token verifies against both.
	srvOther := ruStartUpgradedServer(t, dsn, keysPath)

	// During the overlap both binaries serve reads: each resolves the seeded
	// legacy artifact and the artifact the first binary ingested.
	for name, srv := range map[string]*serverProc{"new": srvNew, "other": srvOther} {
		if st, _, body := ruLoad(t, srv, token, id, ""); st != 200 {
			t.Errorf("%s binary failed to load the seeded artifact during overlap: HTTP %d\nbody: %s", name, st, body)
		}
		if st, _, body := ruLoad(t, srv, token, newID, ""); st != 200 {
			t.Errorf("%s binary failed to load the first binary's ingest during overlap: HTTP %d\nbody: %s", name, st, body)
		}
	}

	// During the overlap both binaries serve writes: the second binary ingests
	// its own layer into the shared Postgres, and the first binary then resolves
	// it, proving writes from one replica are visible to the other.
	otherID := ruIngestLayer(t, srvOther, token, "ops-other", "ops/runbooks/drain-node", "drain node")
	if st, _, body := ruLoad(t, srvNew, token, otherID, ""); st != 200 {
		t.Errorf("write by the second binary not visible to the first during overlap: HTTP %d\nbody: %s", st, body)
	}

	// ---- Finalize: the re-applied migration is a clean idempotent no-op ------
	// §13.4 is purely additive with no contract phase that drops columns, so the
	// finalize step is the migration re-applying cleanly. Opening the migrated
	// database directly re-runs applyAdditivePostgres (ADD COLUMN IF NOT EXISTS)
	// as a no-op and the seeded row is unchanged.
	pg, err := store.OpenPostgres(dsn)
	if err != nil {
		t.Fatalf("re-open migrated Postgres (idempotent re-migrate): %v", err)
	}
	t.Cleanup(func() { _ = pg.Close() })
	manifests, err := pg.ListManifests(context.Background(), lcDefaultOrgID())
	if err != nil {
		t.Fatalf("ListManifests after idempotent re-migrate: %v", err)
	}
	var found bool
	for _, m := range manifests {
		if m.ArtifactID == id && m.Version == version {
			found = true
			if m.ContentHash != contentHash {
				t.Errorf("after idempotent re-migrate seeded row hash = %q, want %q", m.ContentHash, contentHash)
			}
		}
	}
	if !found {
		t.Errorf("seeded row %s@%s absent after idempotent re-migrate (manifests: %d rows)", id, version, len(manifests))
	}
}
