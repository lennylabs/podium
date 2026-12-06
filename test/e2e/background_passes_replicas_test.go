package e2e

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// seedExpiredLayer writes into the SQLite store at path a tenant with one
// layer unregistered 40 days ago, past the default 30-day recovery window, so
// every store retention sweep reaches its purge. It runs before any server
// process opens the store.
func seedExpiredLayer(t *testing.T, path string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := st.CreateTenant(ctx, store.Tenant{ID: "acme"}); err != nil {
		t.Fatalf("create tenant: %v", err)
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "acme", ID: "gone", SourceType: "local", LocalPath: t.TempDir()}); err != nil {
		t.Fatalf("register layer: %v", err)
	}
	if err := st.DeleteLayerConfig(ctx, "acme", "gone"); err != nil {
		t.Fatalf("unregister layer: %v", err)
	}
	_ = st.Close()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	defer func() { _ = db.Close() }()
	past := time.Now().UTC().Add(-40 * 24 * time.Hour).Format(time.RFC3339Nano)
	if _, err := db.Exec(`UPDATE layer_configs SET deleted_at = ? WHERE tenant_id = 'acme' AND id = 'gone'`, past); err != nil {
		t.Fatalf("move the unregister time back: %v", err)
	}
}

// Spec: §13.1.3, §8.4 — two registry processes on one store run one store
// retention sweep per interval between them, and an expired layer whose
// vectors cannot be deleted records one layer.purge_deferred per claimed run
// across both processes' audit files. The vector backend points at a closed
// port, so it does not open and every sweep defers the purge. Before the
// claim each process swept at its start and at each of its ticks, and each
// recorded its own deferral.
func TestBackgroundPasses_TwoServersShareOneSweepPerInterval(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "podium.db")
	seedExpiredLayer(t, db)
	var procs []*serverProc
	var audits []string
	for _, name := range []string{"a", "b"} {
		audit := filepath.Join(dir, "audit-"+name+".log")
		audits = append(audits, audit)
		procs = append(procs, spawnServer(t, []string{
			"HOME=" + t.TempDir(),
			"PODIUM_SQLITE_PATH=" + db,
			"PODIUM_SIGN=none",
			"PODIUM_AUDIT_LOG_PATH=" + audit,
			"PODIUM_STORE_RETENTION_INTERVAL_SECONDS=1",
			"PODIUM_VECTOR_BACKEND=pgvector",
			"PODIUM_PGVECTOR_DSN=postgres://podium:podium@127.0.0.1:1/podium?sslmode=disable",
		}, "serve", "--standalone", "--bind", "127.0.0.1:0"))
	}
	for _, p := range procs {
		p.awaitReady(t)
	}
	time.Sleep(3500 * time.Millisecond)
	for _, p := range procs {
		stopProc(p.cmd)
	}
	claims, deferrals := 0, 0
	for i, p := range procs {
		claims += strings.Count(p.log(), "store retention: sweep claimed by")
		body, err := os.ReadFile(audits[i])
		if err != nil {
			t.Fatalf("read audit file: %v", err)
		}
		deferrals += strings.Count(string(body), `"type":"layer.purge_deferred"`)
	}
	// The claims of one deployment start at least one interval apart, so the
	// two processes' lifetime of about four intervals holds at most five runs.
	if claims < 1 || claims > 5 || deferrals != claims {
		t.Fatalf("claimed sweeps %d, layer.purge_deferred events %d; want 1 to 5 claims and one deferral per claim\nlog a:\n%s\nlog b:\n%s",
			claims, deferrals, procs[0].log(), procs[1].log())
	}
}
