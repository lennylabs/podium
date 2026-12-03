package e2e

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness/cmdharness"
)

// Spec: §13.4 (Key migrations), §6.10 — through the binaries: a start over a
// Postgres store whose key migrations are all recorded, layer-copies-1
// included, and on which an earlier release's schema setup created the
// transitional unique indexes again, exits before it serves with
// config.layer_keys_migration_required naming the layer-copies-1 parts and
// podium-server layer-keys migrate, and writes nothing. The command drops the
// indexes in a re-run of each part, a second run writes nothing, and a start
// then serves.
// Matrix: §6.10 (config.layer_keys_migration_required)
func TestLayerCopies_RecreatedTransitionalIndexIsDroppedBeforeServing(t *testing.T) {
	dsn := lkPostgres(t, "")
	env := lkEnv(t, dsn)
	first := startServerArgs(t, env, "serve")
	stopProc(first.cmd)
	records := lkRecords(t, dsn)
	if !strings.Contains(records, "layer-copies-1/public") {
		t.Fatalf("records after the first start = %s, want layer-copies-1 recorded", records)
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	schema := `"org_` + lcDefaultOrgID() + `"`
	for _, stmt := range []string{
		`CREATE UNIQUE INDEX IF NOT EXISTS uq_manifests_artifact_version ON ` + schema + `.manifests(tenant_id, artifact_id, version)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS uq_vector_pending_artifact_version ON public.vector_pending(tenant_id, artifact_id, version)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	refused := lkRefusedStart(t, env)
	out := refused.Stdout + refused.Stderr
	if refused.Exit == 0 || !strings.Contains(out, "config.layer_keys_migration_required") ||
		!strings.Contains(out, "layer-copies-1/public (public.uq_vector_pending_artifact_version)") ||
		!strings.Contains(out, "podium-server layer-keys migrate") || lkRecords(t, dsn) != records {
		t.Fatalf("start over the re-created indexes exit=%d records %s; want the refusal naming layer-copies-1 and the command\n%s",
			refused.Exit, lkRecords(t, dsn), out)
	}
	server := cmdharness.Bin(t, "podium-server")
	migrate := runBin(t, server, "", env, nil, 90*time.Second, "layer-keys", "migrate")
	again := runBin(t, server, "", env, nil, 90*time.Second, "layer-keys", "migrate")
	if migrate.Exit != 0 || !strings.Contains(migrate.Stdout, "layer-copies-1/public") ||
		!strings.Contains(migrate.Stdout, "uq_manifests_artifact_version") || again.Exit != 0 ||
		!strings.Contains(again.Stdout, "layer-keys: 0 part(s) committed") {
		t.Fatalf("migrate runs: first exit=%d\n%s%s\nsecond exit=%d\n%s%s", migrate.Exit, migrate.Stdout, migrate.Stderr,
			again.Exit, again.Stdout, again.Stderr)
	}
	var held int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pg_class WHERE relname IN ('uq_manifests_artifact_version', 'uq_vector_pending_artifact_version')`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if held != 0 || lkRecords(t, dsn) != records {
		t.Errorf("after the command: %d transitional indexes, records %s (want none and %s)", held, lkRecords(t, dsn), records)
	}
	srv := startServerArgs(t, env, "serve")
	stopProc(srv.cmd)
}
