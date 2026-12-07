package integration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/lennylabs/podium/pkg/objectstore"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §13.9 — /readyz runs a request-time
// metadata-store reachability probe and reports not_ready (503) when the
// store is down. This drives the real /readyz handler over HTTP against a
// file-backed SQLite store, then closes the store mid-flight to simulate
// a Postgres/metadata outage and confirms the endpoint flips from
// ready (200) to not_ready (503). The check mirrors
// serverboot.storeReadinessCheck (GetTenant on the read path).
func TestReadyz_StoreOutageReportsNotReady(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "registry.db")
	st, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = st.Close()
		}
	})

	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "default", Name: "default"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}

	check := func(ctx context.Context) error {
		_, err := st.GetTenant(ctx, "default")
		return err
	}
	srv := server.New(core.New(st, "default", nil), server.WithStoreReadiness(check))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// Store reachable: ready / 200.
	if status, mode := getReadyz(t, ts.URL); status != http.StatusOK || mode != "ready" {
		t.Fatalf("healthy /readyz = (%d, %q), want (200, ready)", status, mode)
	}

	// Simulate a metadata-store outage.
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	closed = true

	// Store unreachable: not_ready / 503.
	if status, mode := getReadyz(t, ts.URL); status != http.StatusServiceUnavailable || mode != "not_ready" {
		t.Fatalf("outage /readyz = (%d, %q), want (503, not_ready)", status, mode)
	}
}

func getReadyz(t *testing.T, baseURL string) (int, string) {
	t.Helper()
	resp, err := http.Get(baseURL + "/readyz")
	if err != nil {
		t.Fatalf("GET /readyz: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var body server.ReadyResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode /readyz: %v", err)
	}
	return resp.StatusCode, body.Mode
}

// Spec: §13.9 — the object-store probe is a dependency the registry
// serves through: with a SQLite metadata store and a filesystem object
// store behind the real /readyz handler, an unreadable object-store root
// reports degraded with 200 and object_store in the degraded list, a
// metadata-store outage on top of it reports not_ready with 503 and keeps
// the list, and a readable root reports ready again with no restart. The
// probe mirrors serverboot.objectStoreReadinessCheck (a Get of an absent
// key, where ErrNotFound is reachable).
func TestReadyz_ObjectStoreOutageReportsDegraded(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-000 directory, so the outage cannot be simulated")
	}
	dir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dir, "registry.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.CreateTenant(context.Background(), store.Tenant{ID: "default", Name: "default"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	root := filepath.Join(dir, "objects")
	objs, err := objectstore.Open(root)
	if err != nil {
		t.Fatalf("objectstore.Open: %v", err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o755) })

	var storeDown atomic.Bool
	storeCheck := func(ctx context.Context) error {
		if storeDown.Load() {
			return errors.New("metadata store unreachable")
		}
		_, err := st.GetTenant(ctx, "default")
		return err
	}
	objectCheck := func(ctx context.Context) error {
		_, err := objs.Get(ctx, "_podium_readiness_probe")
		if err != nil && !errors.Is(err, objectstore.ErrNotFound) {
			return err
		}
		return nil
	}
	srv := server.New(core.New(st, "default", nil),
		server.WithStoreReadiness(storeCheck),
		server.WithDegradingReadiness(server.DependencyObjectStore, objectCheck))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	want := func(step string, status int, mode string, degraded []string) {
		t.Helper()
		resp, err := http.Get(ts.URL + "/readyz")
		if err != nil {
			t.Fatalf("%s: GET /readyz: %v", step, err)
		}
		defer func() { _ = resp.Body.Close() }()
		var body server.ReadyResponse
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatalf("%s: decode: %v", step, err)
		}
		if resp.StatusCode != status || body.Mode != mode || !reflect.DeepEqual(body.Degraded, degraded) {
			t.Fatalf("%s: /readyz = (%d, %q, %v), want (%d, %q, %v)",
				step, resp.StatusCode, body.Mode, body.Degraded, status, mode, degraded)
		}
	}

	want("healthy", http.StatusOK, "ready", nil)
	if err := os.Chmod(root, 0); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	want("object store down", http.StatusOK, "degraded", []string{"object_store"})
	storeDown.Store(true)
	want("both down", http.StatusServiceUnavailable, "not_ready", []string{"object_store"})
	storeDown.Store(false)
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	want("recovered", http.StatusOK, "ready", nil)
}
