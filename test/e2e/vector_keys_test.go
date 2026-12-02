package e2e

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness/cmdharness"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// vkPR4Store returns the DSN of a Postgres store that a build carrying
// layer-keys-1 and not vector-keys-1 migrated: the fixture with links and
// outbox rows, with every layer-keys-1 record and no vector-keys-1 record.
func vkPR4Store(t *testing.T) string {
	t.Helper()
	dsn := lkPostgres(t, "postgres-main.sql")
	pg, err := store.OpenPostgres(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pg.Close() }()
	if _, err := pg.MigrateKeys(context.Background(), true, store.VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.DB().Exec(`DELETE FROM public.data_migrations WHERE name LIKE 'vector-keys-%'`); err != nil {
		t.Fatal(err)
	}
	return dsn
}

// vkExec runs stmts on the database at dsn.
func vkExec(t *testing.T, dsn string, stmts ...string) {
	t.Helper()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// vkQuery returns the rows of a one-column query at dsn, sorted and joined.
func vkQuery(t *testing.T, dsn, q string) string {
	t.Helper()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Query(q)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	sort.Strings(out)
	return "[" + strings.Join(out, " ") + "]"
}

// Spec: §13.4 (Key migrations), §6.10 — a start over a Postgres store that a
// build without vector-keys-1 migrated, whose pgvector table holds the key of
// that build, exits before it serves with config.layer_keys_migration_required
// naming the vector-keys-1 parts and podium-server layer-keys migrate, and
// writes nothing; the command then backfills the vectors, rebuilds the key,
// and records the parts, and a start serves.
// Matrix: §6.10 (config.layer_keys_migration_required)
func TestVectorKeys_PgvectorStoreIsRefusedUntilMigrated(t *testing.T) {
	dsn := vkPR4Store(t)
	vec := func(v int) string {
		parts := make([]string, semanticDim)
		for i := range parts {
			parts[i] = "0"
		}
		parts[v] = "1"
		return "'[" + strings.Join(parts, ",") + "]'"
	}
	vkExec(t, dsn,
		`CREATE EXTENSION IF NOT EXISTS vector`,
		fmt.Sprintf(`CREATE TABLE vec_artifacts (tenant_id TEXT NOT NULL, artifact_id TEXT NOT NULL, version TEXT NOT NULL,
			embedding vector(%d) NOT NULL, model_id TEXT NOT NULL DEFAULT '', layer TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (tenant_id, artifact_id, version))`, semanticDim),
		`INSERT INTO vec_artifacts (tenant_id, artifact_id, version, embedding, layer) VALUES
			('acme', 'finance/close', '2.0.0', `+vec(0)+`, ''),
			('acme', 'finance/ap/pay-invoice', '1.0.0', `+vec(1)+`, 'org-defaults'),
			('acme', 'ghost', '1.0.0', `+vec(2)+`, ''),
			('acme', 'finance', '@domain', `+vec(3)+`, '')`)
	emb := newControllableEmbedder(t)
	env := append(lkEnv(t, dsn),
		"PODIUM_NO_EMBEDDINGS=false",
		"PODIUM_VECTOR_BACKEND=pgvector",
		"PODIUM_PGVECTOR_DSN="+dsn,
		"PODIUM_EMBEDDING_PROVIDER=openai",
		"OPENAI_API_KEY=sk-test",
		"PODIUM_OPENAI_BASE_URL="+emb.url())
	rows := `SELECT tenant_id || ' ' || layer || '/' || artifact_id || '@' || version FROM vec_artifacts`
	before, beforeRows := lkRecords(t, dsn), vkQuery(t, dsn, rows)
	refused := lkRefusedStart(t, env)
	out := refused.Stdout + refused.Stderr
	if refused.Exit == 0 || !strings.Contains(out, "config.layer_keys_migration_required") ||
		!strings.Contains(out, "vector-keys-1/acme") || !strings.Contains(out, "vec_artifacts key") ||
		!strings.Contains(out, "podium-server layer-keys migrate") ||
		lkRecords(t, dsn) != before || vkQuery(t, dsn, rows) != beforeRows {
		t.Fatalf("start exit=%d records %s (before %s), want the refusal naming the vector parts and nothing written\n%s",
			refused.Exit, lkRecords(t, dsn), before, out)
	}
	server := cmdharness.Bin(t, "podium-server")
	migrate := runBin(t, server, "", env, nil, 90*time.Second, "layer-keys", "migrate")
	if migrate.Exit != 0 || !strings.Contains(migrate.Stdout, "vector-keys-1/acme: vector layers (1 assigned, 2 deleted)") ||
		!strings.Contains(migrate.Stdout, "vector-keys-1/key: vec_artifacts key") {
		t.Fatalf("migrate exit=%d\n%s%s", migrate.Exit, migrate.Stdout, migrate.Stderr)
	}
	got := vkQuery(t, dsn, rows) + " " + lkRecords(t, dsn)
	want := "[acme org-defaults/finance/ap/pay-invoice@1.0.0 acme team-finance/finance/close@2.0.0] " +
		"[layer-keys-1/acme layer-keys-1/globex layer-keys-1/public vector-keys-1/acme vector-keys-1/globex vector-keys-1/key]"
	if got != want {
		t.Errorf("after the migration: %s, want %s", got, want)
	}
	srv := startServerArgs(t, env, "serve")
	stopProc(srv.cmd)
}

// Spec: §13.4 (Key migrations), §4.7 — on the default single-node layout,
// the SQLite store in the directory of the signing key file with sqlite-vec
// in the same file, a start over a store that the v0.7.0 registry wrote runs
// vector-keys-1 with layer-keys-1: it gives each held vector its layer,
// deletes the vector no manifest row holds, rebuilds the key, and serves.
func TestVectorKeys_SQLiteStartMigratesSqliteVecInTheKeyDirectory(t *testing.T) {
	keyDir := t.TempDir()
	db := filepath.Join(keyDir, "podium.db")
	loadSQLiteDumpFile(t, lkFixture("sqlite-0.7.0.sql"), db)
	v, err := vector.OpenSQLiteVec(vector.SQLiteVecConfig{Path: db, Dimensions: semanticDim})
	if err != nil {
		t.Fatal(err)
	}
	embedding := "[" + strings.Repeat("0,", semanticDim-1) + "1]"
	for _, stmt := range []string{
		`DROP TABLE vec_index`,
		`CREATE TABLE vec_index (tenant_id TEXT NOT NULL, artifact_id TEXT NOT NULL, version TEXT NOT NULL,
			rowid INTEGER NOT NULL, model_id TEXT NOT NULL DEFAULT '', PRIMARY KEY (tenant_id, artifact_id, version))`,
		`INSERT INTO vec_artifacts (rowid, embedding) VALUES (1, '` + embedding + `'), (2, '` + embedding + `')`,
		`INSERT INTO vec_index (tenant_id, artifact_id, version, rowid) VALUES
			('` + lcDefaultOrgID() + `', 'onboarding/welcome', '1.0.0', 1),
			('` + lcDefaultOrgID() + `', 'ghost', '1.0.0', 2)`,
	} {
		if _, err := v.DB().Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	_ = v.Close()
	emb := newControllableEmbedder(t)
	env := []string{"HOME=" + t.TempDir(), "PODIUM_REGISTRY_STORE=sqlite", "PODIUM_SQLITE_PATH=" + db,
		"PODIUM_SIGN=none", "PODIUM_SIGN_KEY_PATH=" + filepath.Join(keyDir, "sign.key"), "PODIUM_IDENTITY_PROVIDER=",
		"PODIUM_VECTOR_BACKEND=sqlite-vec", "PODIUM_EMBEDDING_PROVIDER=openai", "OPENAI_API_KEY=sk-test",
		"PODIUM_OPENAI_BASE_URL=" + emb.url()}
	srv := startServerArgs(t, env, "serve", "--standalone")
	stopProc(srv.cmd)
	conn, err := sql.Open("sqlite3", db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	rows, err := conn.Query(`SELECT layer || '/' || artifact_id FROM vec_index WHERE artifact_id IN ('onboarding/welcome', 'ghost')`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		got = append(got, s)
	}
	_ = rows.Close()
	if len(got) != 1 || strings.HasPrefix(got[0], "/") || !strings.HasSuffix(got[0], "/onboarding/welcome") ||
		!strings.Contains(srv.log(), "key migration part vector-keys-1 migrated") {
		t.Errorf("vectors after the start = %v, want onboarding/welcome under its layer and no ghost\n%s", got, srv.log())
	}
}

// Spec: §13.4 (Key migrations), §6.10 — on a managed backend a start over a
// store with manifest rows and no vector-keys-1 record is refused, because
// the capture writes rows; podium admin layer-keys migrate writes one re-key
// entry per manifest row without reaching the backend, and a start then
// serves while the drain retries the unreachable backend.
// Matrix: §6.10 (config.layer_keys_migration_required)
func TestVectorKeys_ManagedStoreCapturesTheWorkListThroughTheCommand(t *testing.T) {
	dsn := vkPR4Store(t)
	env := append(lkEnv(t, dsn),
		"PODIUM_NO_EMBEDDINGS=false",
		"PODIUM_VECTOR_BACKEND=qdrant-cloud",
		"PODIUM_QDRANT_URL=http://127.0.0.1:1",
		"PODIUM_QDRANT_API_KEY=k",
		"PODIUM_QDRANT_COLLECTION=c",
		"PODIUM_QDRANT_INFERENCE_MODEL=m")
	refused := lkRefusedStart(t, env)
	out := refused.Stdout + refused.Stderr
	if refused.Exit == 0 || !strings.Contains(out, "config.layer_keys_migration_required") ||
		!strings.Contains(out, "vector-keys-1/acme (vector_rekey entries)") {
		t.Fatalf("start exit=%d, want the refusal naming the capture\n%s", refused.Exit, out)
	}
	migrate := runPodium(t, "", env, "admin", "layer-keys", "migrate")
	entries := vkQuery(t, dsn, `SELECT tenant_id || ' ' || layer || '/' || artifact_id || '@' || version FROM public.vector_rekey`)
	manifests := vkQuery(t, dsn, `SELECT tenant_id || ' ' || layer || '/' || artifact_id || '@' || version FROM org_acme.manifests`)
	if migrate.Exit != 0 || !strings.Contains(migrate.Stdout, "vector-keys-1/acme: vector_rekey entries") ||
		entries != manifests || entries == "[]" {
		t.Fatalf("migrate exit=%d entries %s, want one per manifest row %s\n%s%s", migrate.Exit, entries, manifests, migrate.Stdout, migrate.Stderr)
	}
	srv := startServerArgs(t, env, "serve")
	stopProc(srv.cmd)
}
