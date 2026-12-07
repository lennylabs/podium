package e2e

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sort"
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
			"PODIUM_REPLICA_NAME=replica-" + name,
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
		claims += strings.Count(p.log(), claimLine)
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
	// The claim row names, by its PODIUM_REPLICA_NAME, the process whose log
	// shows the last claim. Claims start at least one second apart, so the
	// second-resolution log times order them.
	holder := storedClaimHolder(t, db)
	var lines []string
	for _, p := range procs {
		for _, l := range strings.Split(p.log(), "\n") {
			if strings.Contains(l, claimLine) {
				lines = append(lines, l)
			}
		}
	}
	sort.Strings(lines)
	last := lines[len(lines)-1]
	last = strings.TrimSpace(last[strings.Index(last, claimLine)+len(claimLine):])
	if holder != last || (holder != "replica-a" && holder != "replica-b") {
		t.Fatalf("background_passes holder %q, last claim logged by %q; want the same configured replica name", holder, last)
	}
}

// claimLine starts the log line a replica writes when it wins a claim.
const claimLine = "store retention: sweep claimed by "

// storedClaimHolder reads the holder of the store retention sweep's claim
// row from the SQLite store at path.
func storedClaimHolder(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	defer func() { _ = db.Close() }()
	var holder string
	if err := db.QueryRow(`SELECT holder FROM background_passes WHERE pass = 'store_retention'`).Scan(&holder); err != nil {
		t.Fatalf("read the claim row: %v", err)
	}
	return holder
}

// Spec: §13.1.3, §13.12 — through the binary, `podium config show --server`
// reports PODIUM_REPLICA_NAME with its source, the default when it is unset,
// and a value longer than 128 bytes as invalid with the config.invalid
// refusal, which also refuses the start, as a value that is not UTF-8 and one
// that holds a format character do.
func TestReplicaName_ConfigShowAndRefusal(t *testing.T) {
	t.Parallel()
	out := runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_REPLICA_NAME= replica-a "}, "config", "show", "--server")
	cliWantExit(t, out, 0, "config show --server with PODIUM_REPLICA_NAME set")
	cliContains(t, out.Stdout, "replica_name", "config show settings")
	cliContains(t, out.Stdout, "replica-a", "config show settings")
	cliContains(t, out.Stdout, "PODIUM_REPLICA_NAME", "config show source")

	out = runPodium(t, "", []string{"HOME=" + t.TempDir()}, "config", "show", "--server")
	cliWantExit(t, out, 0, "config show --server with PODIUM_REPLICA_NAME unset")
	cliContains(t, out.Stdout, "(host name and a generated identifier)", "config show default")

	long := "PODIUM_REPLICA_NAME=" + strings.Repeat("r", 129)
	out = runPodium(t, "", []string{"HOME=" + t.TempDir(), long}, "config", "show", "--server")
	cliWantExit(t, out, 0, "config show --server with a long PODIUM_REPLICA_NAME")
	cliContains(t, out.Stderr, "warning: config.invalid: PODIUM_REPLICA_NAME", "config show warning")
	cliContains(t, out.Stdout, "(invalid)", "config show settings")

	for _, bad := range []string{long, "PODIUM_REPLICA_NAME=replica-\xff", "PODIUM_REPLICA_NAME=replica-\u202Ea"} {
		out = runPodium(t, "", []string{"HOME=" + t.TempDir(), bad}, "serve", "--standalone")
		if combined := out.Stderr + out.Stdout; out.Exit == 0 || !strings.Contains(combined, "config.invalid: PODIUM_REPLICA_NAME") {
			t.Errorf("serve with %q: exit=%d\n%s", bad, out.Exit, combined)
		}
	}
}
