package e2e

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness/cmdharness"
	"github.com/lennylabs/podium/pkg/vector"
)

// vkOldPgvectorTable creates at dsn the vec_artifacts table of a build before
// the per-layer keys: in tenant acme one vector of a manifest row, one with
// its layer, one no manifest row holds, and one DOMAIN.md vector of the
// layerless form.
func vkOldPgvectorTable(t *testing.T, dsn string) {
	vkOldPgvectorRows(t, dsn, "acme", "finance/close@2.0.0", "org-defaults|finance/ap/pay-invoice@1.0.0", "ghost@1.0.0", "finance@@domain")
}

// vkOldPgvectorRows creates at dsn the vec_artifacts table of a build before
// the per-layer keys, holding one vector in tenant for each key, written
// [layer|]artifact@version.
func vkOldPgvectorRows(t *testing.T, dsn, tenant string, keys ...string) {
	t.Helper()
	vec := func(v int) string {
		parts := make([]string, semanticDim)
		for i := range parts {
			parts[i] = "0"
		}
		parts[v] = "1"
		return "'[" + strings.Join(parts, ",") + "]'"
	}
	var values []string
	for i, k := range keys {
		layer, rest := "", k
		if bar := strings.Index(k, "|"); bar >= 0 {
			layer, rest = k[:bar], k[bar+1:]
		}
		at := strings.LastIndex(rest, "@")
		values = append(values, fmt.Sprintf("('%s', '%s', '%s', %s, '%s')", tenant, rest[:at], rest[at+1:], vec(i%semanticDim), layer))
	}
	vkExec(t, dsn,
		`CREATE EXTENSION IF NOT EXISTS vector`,
		fmt.Sprintf(`CREATE TABLE vec_artifacts (tenant_id TEXT NOT NULL, artifact_id TEXT NOT NULL, version TEXT NOT NULL,
			embedding vector(%d) NOT NULL, model_id TEXT NOT NULL DEFAULT '', layer TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (tenant_id, artifact_id, version))`, semanticDim),
		`INSERT INTO vec_artifacts (tenant_id, artifact_id, version, embedding, layer) VALUES `+strings.Join(values, ", "))
}

// vkDownDSN names a pgvector database that does not answer.
const vkDownDSN = "postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"

// Spec: §13.4 (Key migrations), §6.10, §8.4 — while a vector-keys-1 part
// lacks its record, layer-keys migrate and a start whose PODIUM_PGVECTOR_DSN
// database does not open refuse with config.vector_store_unavailable, name
// the database and the table, and write no record; once the parts are
// recorded, a start whose pgvector database is down serves with BM25 search.
// Matrix: §6.10 (config.vector_store_unavailable)
func TestVectorKeys_UnreachableVectorDatabaseRefusesOnlyBeforeTheRecords(t *testing.T) {
	dsn := vkPR4Store(t)
	env := lkEnv(t, dsn)
	down := vkPgvectorEnv(t, env, vkDownDSN)
	before := lkRecords(t, dsn)
	server := cmdharness.Bin(t, "podium-server")
	migrate := runBin(t, server, "", down, nil, 90*time.Second, "layer-keys", "migrate")
	refused := lkRefusedStart(t, down)
	for name, res := range map[string]cliResult{"migrate": migrate, "start": refused} {
		out := res.Stdout + res.Stderr
		if res.Exit == 0 || !strings.Contains(out, "config.vector_store_unavailable") || !strings.Contains(out, "PODIUM_PGVECTOR_DSN") ||
			!strings.Contains(out, "vec_artifacts") || lkRecords(t, dsn) != before {
			t.Fatalf("%s exit=%d records %s (before %s), want the refusal and no record\n%s", name, res.Exit, lkRecords(t, dsn), before, out)
		}
	}
	if done := runBin(t, server, "", env, nil, 90*time.Second, "layer-keys", "migrate"); done.Exit != 0 {
		t.Fatalf("migrate exit=%d\n%s%s", done.Exit, done.Stdout, done.Stderr)
	}
	srv := startServerArgs(t, down, "serve")
	stopProc(srv.cmd)
}

// vkMigratedRows is what vkOldPgvectorTable holds after vector-keys-1.
const vkMigratedRows = "[acme org-defaults/finance/ap/pay-invoice@1.0.0 acme team-finance/finance/close@2.0.0]"

// vkRowsQuery lists the vectors of vec_artifacts by tenant, layer, and key.
const vkRowsQuery = `SELECT tenant_id || ' ' || layer || '/' || artifact_id || '@' || version FROM vec_artifacts`

// vkPgvectorEnv turns a standard start's environment into one that runs
// pgvector at vecDSN with an embedder.
func vkPgvectorEnv(t *testing.T, env []string, vecDSN string) []string {
	t.Helper()
	emb := newControllableEmbedder(t)
	return append(env,
		"PODIUM_NO_EMBEDDINGS=false",
		"PODIUM_VECTOR_BACKEND=pgvector",
		"PODIUM_PGVECTOR_DSN="+vecDSN,
		"PODIUM_EMBEDDING_PROVIDER=openai",
		"OPENAI_API_KEY=sk-test",
		"PODIUM_OPENAI_BASE_URL="+emb.url())
}

// vkReembed posts a full re-embed with token and returns the status and the
// decoded result.
func vkReembed(t *testing.T, base, token string) (int, struct {
	Succeeded int               `json:"succeeded"`
	Failed    []json.RawMessage `json:"failed"`
}) {
	t.Helper()
	var out struct {
		Succeeded int               `json:"succeeded"`
		Failed    []json.RawMessage `json:"failed"`
	}
	req, err := http.NewRequest(http.MethodPost, base+"/v1/admin/reembed", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(body, &out)
	return resp.StatusCode, out
}

// Spec: §13.4 (Key migrations), §4.7 — podium-server layer-keys migrate run
// with PODIUM_NO_EMBEDDINGS=true over a v0.7.0 Postgres store whose pgvector table
// is in the metadata database migrates that table, because the migration
// finds the table from the store's database whatever the vector settings
// say; a start with pgvector enabled then serves and a full re-embed writes
// every vector without a failure.
func TestVectorKeys_MigrateWithoutEmbeddingsMigratesThePgvectorTable(t *testing.T) {
	dsn := lkPostgres(t, "postgres-0.7.0.sql")
	org := lcDefaultOrgID()
	vkOldPgvectorRows(t, dsn, org, "onboarding/welcome@1.0.0", "ghost@1.0.0")
	priv, pemPath := injKeyPair(t)
	env := ruUpgradedEnv(t, dsn, injSeedRuntimeKeys(t, pemPath))
	server := cmdharness.Bin(t, "podium-server")
	migrate := runBin(t, server, "", env, nil, 90*time.Second, "layer-keys", "migrate")
	rows, records := vkQuery(t, dsn, vkRowsQuery), lkRecords(t, dsn)
	want := "[" + org + " org-defaults/onboarding/welcome@1.0.0]"
	if migrate.Exit != 0 || rows != want || !strings.Contains(records, "vector-keys-1/key") {
		t.Fatalf("migrate with no embeddings exit=%d rows %s records %s, want the table migrated\n%s%s",
			migrate.Exit, rows, records, migrate.Stdout, migrate.Stderr)
	}
	srv := startServerArgs(t, vkPgvectorEnv(t, env, dsn), "serve")
	defer stopProc(srv.cmd)
	status, res := vkReembed(t, srv.BaseURL, injSignJWT(t, priv, injClaims("alice@acme.com")))
	if status != http.StatusOK || res.Succeeded == 0 || len(res.Failed) != 0 {
		t.Errorf("re-embed status %d succeeded %d failed %s, want every vector written\n%s", status, res.Succeeded, res.Failed, srv.log())
	}
}

// Spec: §13.4 (Key migrations), §6.10 — a migrate run without
// PODIUM_PGVECTOR_DSN against a store whose pgvector table is in a separate
// database reaches only the metadata database and records the parts; a start
// that reaches the pgvector database finds its key in the old form although
// the parts are recorded and refuses with config.layer_keys_migration_required;
// a migrate run with the DSN runs the parts again and migrates the table, and
// a start then serves.
// Matrix: §6.10 (config.layer_keys_migration_required)
func TestVectorKeys_RecordWithoutTheVectorDatabaseIsCaughtAtTheNextStart(t *testing.T) {
	dsn := vkPR4Store(t)
	vecDSN := lkPostgres(t, "")
	vkOldPgvectorTable(t, vecDSN)
	env := lkEnv(t, dsn)
	server := cmdharness.Bin(t, "podium-server")
	first := runBin(t, server, "", env, nil, 90*time.Second, "layer-keys", "migrate")
	if first.Exit != 0 || !strings.Contains(lkRecords(t, dsn), "vector-keys-1/key") {
		t.Fatalf("migrate without the vector DSN exit=%d records %s\n%s%s", first.Exit, lkRecords(t, dsn), first.Stdout, first.Stderr)
	}
	withVectors := vkPgvectorEnv(t, env, vecDSN)
	refused := lkRefusedStart(t, withVectors)
	out := refused.Stdout + refused.Stderr
	if refused.Exit == 0 || !strings.Contains(out, "config.layer_keys_migration_required") ||
		!strings.Contains(out, "vec_artifacts key") || vkQuery(t, vecDSN, vkRowsQuery) == vkMigratedRows {
		t.Fatalf("start with the vector DSN exit=%d, want the refusal naming the key\n%s", refused.Exit, out)
	}
	again := runBin(t, server, "", withVectors, nil, 90*time.Second, "layer-keys", "migrate")
	if rows := vkQuery(t, vecDSN, vkRowsQuery); again.Exit != 0 || rows != vkMigratedRows ||
		!strings.Contains(again.Stdout, "vector-keys-1/key: vec_artifacts key") {
		t.Fatalf("migrate with the vector DSN exit=%d rows %s\n%s%s", again.Exit, rows, again.Stdout, again.Stderr)
	}
	srv := startServerArgs(t, withVectors, "serve")
	stopProc(srv.cmd)
}

// Spec: §13.4 (Key migrations), §4.7 — on the default single-node layout a
// start with --no-embeddings over a v0.7.0 store whose sqlite-vec table is in
// the store's file migrates that table: each held vector gets its layer and
// the vector no manifest row holds is deleted, and a start with sqlite-vec
// enabled then serves.
func TestVectorKeys_NoEmbeddingsStartMigratesSqliteVec(t *testing.T) {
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
	env := []string{"HOME=" + t.TempDir(), "PODIUM_REGISTRY_STORE=sqlite", "PODIUM_SQLITE_PATH=" + db,
		"PODIUM_SIGN=none", "PODIUM_SIGN_KEY_PATH=" + filepath.Join(keyDir, "sign.key"), "PODIUM_IDENTITY_PROVIDER="}
	srv := startServerArgs(t, env, "serve", "--standalone", "--no-embeddings")
	stopProc(srv.cmd)
	conn, err := sql.Open("sqlite3", db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	var layered, all int
	if err := conn.QueryRow(`SELECT count(*) FILTER (WHERE layer <> ''), count(*) FROM vec_index`).Scan(&layered, &all); err != nil {
		t.Fatalf("read vec_index: %v\n%s", err, srv.log())
	}
	if layered != 1 || all != 1 {
		t.Errorf("vec_index after a start with no embeddings: %d of %d rows with a layer, want 1 of 1\n%s", layered, all, srv.log())
	}
	emb := newControllableEmbedder(t)
	enabled := startServerArgs(t, append(env, "PODIUM_VECTOR_BACKEND=sqlite-vec", "PODIUM_EMBEDDING_PROVIDER=openai", "OPENAI_API_KEY=sk-test",
		"PODIUM_OPENAI_BASE_URL="+emb.url()), "serve", "--standalone")
	stopProc(enabled.cmd)
}
